package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every page parses and renders with nothing in it.
//
// The empty case is the one a template gets wrong: a nil map indexed, a nil
// pointer dereferenced, a range over a nil slice that was actually a nil
// pointer. A freshly-installed console renders exactly this data, so a failure
// here is a failure on the first page anybody sees.
func TestEveryPageRendersEmpty(t *testing.T) {
	r := newRenderer(newURLs("/apps/migration-console"))

	empty := func(name string, data any) {
		t.Helper()
		w := httptest.NewRecorder()
		r.page(w, 200, name, View{Title: "t", Nav: "queue", Caps: map[string]bool{}, Data: data})
		body := w.Body.String()
		if body == "" {
			t.Errorf("%s rendered nothing", name)
		}
		if strings.Contains(body, "<no value>") {
			t.Errorf("%s rendered a <no value>, which means a field name is wrong", name)
		}
	}

	empty("queue", QueueData{Tab: "mine", Counts: map[string]int{}})
	empty("new", NewRequestData{})
	empty("new", NewRequestData{PromoteWhy: "Nothing requires Stage."})
	empty("new", NewRequestData{Promote: &Request{ID: "r1", Seq: 1}, PromoteTargets: []Target{{ID: "t", Label: "Prod", RequiresLabel: "Stage"}}})
	empty("request", RequestData{Request: Request{ID: "r1", Status: StatusSubmitted}})
	empty("app", AppData{AppID: "a1", TargetLabel: map[string]string{}})
	empty("targets", TargetsData{})
	empty("reviewers", map[string]any{"Roster": nil, "Groups": nil})
	empty("links", map[string]any{"Links": nil, "Reviewer": false})
	empty("settings", SettingsData{Settings: map[string]string{}})
	empty("health", nil)
	empty("refused", nil)
}

// The pages that carry real rows render them, and every fragment an htmx swap
// targets exists — a swap into a template that does not exist is a silent empty
// region rather than an error.
func TestPagesAndFragmentsRenderWithData(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	now := time.Now()
	req := Request{ID: "r1", Seq: 7, Status: StatusDeploying, SourceAppName: "Orders",
		SourceAppSlug: "orders", SourceReleaseLabel: "main@abc123", DestinationSlug: "orders",
		RequesterName: "Ada", CreatedAt: now, BundleSHA256: strings.Repeat("a", 64), BundleBytes: 2048}

	data := RequestData{
		Request: req, MayEdit: true, MayAddPeople: true, MayDecide: true,
		Target:      &Target{ID: "t1", Label: "Production"},
		Viewers:     []RequestViewer{{UserID: "u2", UserName: "Grace", AddedByName: "Ada", AddedAt: now}},
		Attachments: []Attachment{{ID: "at1", Filename: "change.pdf", ContentType: "application/pdf", SizeBytes: 10, SHA256: strings.Repeat("b", 64), UploadedByName: "Ada", UploadedAt: now}},
		Events:      []Event{{At: now, Action: "request.submitted", ActorName: "Ada"}},
		Checks:      []Check{{Kind: "dependencies", Tool: "Toft", Verdict: "ok", Summary: "nothing known"}},
		Destination: "the existing app orders",
	}
	w := httptest.NewRecorder()
	r.page(w, 200, "request", View{Title: "r", Caps: map[string]bool{}, Data: data})
	for _, want := range []string{"Orders", "Production", "Grace", "change.pdf", "main@abc123"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the request page does not mention %q", want)
		}
	}

	// Every fragment an htmx swap targets is **executed**, not merely looked
	// up. Existing and rendering are different questions, and the difference is
	// what a wrong field name costs: `$r.IsCurrent` where the field is
	// `Current` aborts execution mid-attribute, and the region the swap lands
	// in becomes a truncated table with no control in it. A test that only
	// asked whether the block existed passed all the way through that.
	newData := map[string]any{"AppID": "a1", "WantedAny": true, "Gone": false,
		"Locked": true, "Refused": map[string]string{"SHA": "def56789", "Reason": "1 package flagged as malware."},
		"Rows": []ReleaseRow{{
			Deployment: Deployment{ID: "d1", Status: "success", Branch: "main",
				CommitSHA: "abc1234", StartedAt: now, Current: true},
			Verdict: "ok", Why: "nothing known", Wanted: true}}}
	for _, f := range []struct {
		page, block string
		data        any
	}{
		{"request", "note", data}, {"request", "destination", data},
		{"request", "attachments", data}, {"request", "people", data},
		{"request", "progress", data},
		// A swap is always rendered for somebody who may edit (handleAppNote,
		// handleAddAppAttachment); read-only and empty, both blocks are absent.
		{"app", "appnote", AppData{AppID: "a1", MayEdit: true, TargetLabel: map[string]string{}}},
		{"app", "appattachments", AppData{AppID: "a1", MayEdit: true, TargetLabel: map[string]string{}}},
		{"new", "releases", newData},
		{"targets", "targetrow", &Target{ID: "t1", Label: "Production", Kind: TargetKindTarget}},
	} {
		if _, ok := r.pages[f.page]; !ok {
			t.Fatalf("no page %q", f.page)
		}
		if tmpl := r.pages[f.page].Lookup(f.block); tmpl == nil {
			t.Errorf("%s has no %q block, so an htmx swap into it would silently blank the region",
				f.page, f.block)
			continue
		}
		var buf bytes.Buffer
		if err := r.pages[f.page].ExecuteTemplate(&buf, f.block, f.data); err != nil {
			t.Errorf("%s/%s does not render: %v", f.page, f.block, err)
			continue
		}
		if strings.TrimSpace(buf.String()) == "" {
			t.Errorf("%s/%s rendered nothing, which a swap turns into a blank region", f.page, f.block)
		}
		if strings.Contains(buf.String(), "<no value>") {
			t.Errorf("%s/%s rendered a <no value>, which means a field name is wrong", f.page, f.block)
		}
	}
}

// The live region says something for every state a request can be in.
//
// It is polled while a push runs and swapped over the top of itself, so a
// status with no branch is not a missing sentence — it is the moment the push
// finished replacing the card with nothing at all, on exactly the two outcomes
// somebody is watching for.
func TestTheProgressRegionCoversEveryStatus(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	for _, status := range []string{
		StatusSubmitted, StatusApproved, StatusDeploying, StatusDeployed,
		StatusRejected, StatusWithdrawn, StatusCancelled, StatusFailed,
	} {
		var buf bytes.Buffer
		data := RequestData{Request: Request{ID: "r1", Status: status,
			RequesterName: "Ada", DestinationSlug: "orders",
			Failure: "the target refused it", DecidedByName: "Grace"}}
		if err := r.pages["request"].ExecuteTemplate(&buf, "progress", data); err != nil {
			t.Fatalf("progress for %q: %v", status, err)
		}
		// The wrapper div is always emitted; what matters is whether anything
		// is inside it.
		if !strings.Contains(buf.String(), "chip") {
			t.Errorf("a %q request shows nothing in the live region", status)
		}
	}
}

// The base path rule, both halves. Getting these the same way round is the
// mistake the helper exists to prevent.
func TestURLsCarryThePrefixExactlyWhereTheyShould(t *testing.T) {
	u := newURLs("/apps/migration-console")
	if got := u.Path("/requests/12"); got != "/apps/migration-console/requests/12" {
		t.Errorf("a link is %q; every href, form action and htmx URL must carry the prefix", got)
	}
	if got := u.Bare("/requests/12"); got != "/requests/12" {
		t.Errorf("a Location is %q; the proxy re-adds the prefix, so it must not be there already", got)
	}
	root := newURLs("")
	if got := root.Path("/x"); got != "/x" {
		t.Errorf("with no base path a link is %q", got)
	}
}

// The controls this app grew after an end-to-end pass are **executed**, not
// merely present in the file.
//
// Every one of them replaces something that could not be reached or could not
// be typed, and each is one field name away from rendering nothing at all —
// which is the failure this suite exists for: a blank where a control should be
// is invisible, and the release picker reached production that way once
// already.
func TestTheControlsAnEndToEndPassAddedActuallyRender(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	now := time.Now()

	// Cancel. Offered on an approved request and on no other, because it is the
	// one state where a decision exists and nothing has been sent.
	approved := RequestData{
		Request: Request{ID: "r1", Seq: 3, Status: StatusApproved, SourceAppName: "Orders",
			SourceAppSlug: "orders", DestinationSlug: "orders", RequesterName: "Ada",
			SourceReleaseLabel: "main@abc123", CreatedAt: now},
		Target: &Target{ID: "t1", Label: "Production"}, MayCancel: true,
	}
	var buf bytes.Buffer
	if err := r.pages["request"].ExecuteTemplate(&buf, "content",
		View{Title: "r", Caps: map[string]bool{}, Data: approved}); err != nil {
		t.Fatalf("the request page with a cancel control does not render: %v", err)
	}
	for _, want := range []string{"/requests/r1/cancel", "Cancel this migration"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("an approved request offers no %q — the one lever that stops a push", want)
		}
	}

	// The owning-group picker, and the sentence that stands in for it. The
	// second is the one that matters: a target whose license locks groups has
	// nothing to offer, and an empty select with no explanation is how that
	// arrives as a push failure minutes later on the other install.
	first := RequestData{
		Request:   Request{ID: "r2", Status: StatusSubmitted, SourceAppSlug: "orders", DestinationSlug: "orders"},
		Target:    &Target{ID: "t1", Label: "Production"},
		MayDecide: true,
		TargetGroups: []Group{
			{ID: "g1", Name: "Service Owners", Members: 3},
			{ID: "g2", Name: "Empty Team", Members: 0},
		},
	}
	buf.Reset()
	if err := r.pages["request"].ExecuteTemplate(&buf, "content",
		View{Title: "r", Caps: map[string]bool{}, Data: first}); err != nil {
		t.Fatalf("the approval form with a group picker does not render: %v", err)
	}
	for _, want := range []string{`name="owner_group_id"`, "Service Owners", "Members: 3",
		"Empty Team", "no members, can’t own an app", "disabled"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the group picker does not mention %q", want)
		}
	}

	first.TargetGroups = nil
	first.GroupsRefusal = "Production has no groups at all."
	buf.Reset()
	if err := r.pages["request"].ExecuteTemplate(&buf, "content",
		View{Title: "r", Caps: map[string]bool{}, Data: first}); err != nil {
		t.Fatalf("the approval form with no groups does not render: %v", err)
	}
	if !strings.Contains(buf.String(), "Production has no groups at all.") {
		t.Error("a target with no groups says nothing about why — which is the failure arriving " +
			"at the push instead, on the other install, several minutes later")
	}

	// "Raise the same request again" — a prefilled link, on every ending
	// somebody would want it from, carrying the release by id.
	for _, status := range []string{StatusFailed, StatusRejected, StatusWithdrawn, StatusCancelled} {
		buf.Reset()
		data := RequestData{Request: Request{ID: "r3", Status: status, SourceAppID: "a9",
			SourceDeploymentID: "d9", TargetID: "t1", DestinationSlug: "orders",
			RequesterName: "Ada", DecidedByName: "Grace", Reason: "quarterly release"}}
		if err := r.pages["request"].ExecuteTemplate(&buf, "progress", data); err != nil {
			t.Fatalf("progress for %q: %v", status, err)
		}
		for _, want := range []string{"again=r3", "app=a9", "deployment=d9", "target=t1"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("a %s request offers no way to raise it again (%q missing) — which "+
					"leaves the requester retyping five fields from a dead request", status, want)
			}
		}
	}
	// ...and never on one that is still moving, or that already landed. Those
	// are not endings, and a "raise it again" beside a running push is an
	// invitation to send the same bytes twice.
	for _, status := range []string{StatusSubmitted, StatusApproved, StatusDeploying, StatusDeployed} {
		buf.Reset()
		data := RequestData{Request: Request{ID: "r4", Status: status, SourceAppID: "a9",
			DestinationSlug: "orders", RequesterName: "Ada"}}
		if err := r.pages["request"].ExecuteTemplate(&buf, "progress", data); err != nil {
			t.Fatalf("progress for %q: %v", status, err)
		}
		if strings.Contains(buf.String(), "again=") {
			t.Errorf("a %s request offers to raise itself again", status)
		}
	}
}

// The Links page is readable by a reviewer and writable by an editor, and the
// split is the whole reason the page admits two roles at all.
//
// Fast-track needs the roster; the roster is deliberately not the
// administrators; so a page gated on `Editor` hid the button from everyone
// entitled to press it and left the feature reachable only by breaking the rule
// it sits beside. Deleting a link is still configuration.
func TestTheLinksPageSplitsReadingFromConfiguring(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	rows := []LinkState{{
		Link:  Link{ID: "l1", SourceAppID: "a1", SourceAppName: "Orders", SourceAppSlug: "orders", TargetAppSlug: "orders"},
		State: LinkBehind, TargetLabel: "Production", CheckedAt: time.Now(),
		CanSendNewest: true,
	}}

	reviewer := new(bytes.Buffer)
	if err := r.pages["links"].ExecuteTemplate(reviewer, "content", View{Title: "l",
		Caps: map[string]bool{}, Data: map[string]any{
			"Links": rows, "Reviewer": true, "Editor": false}}); err != nil {
		t.Fatalf("the links page does not render for a reviewer: %v", err)
	}
	if !strings.Contains(reviewer.String(), "/links/l1/send") {
		t.Error("a reviewer cannot see the fast-track button on the page that carries it, " +
			"which is the only place it exists")
	}
	if strings.Contains(reviewer.String(), "/links/l1/delete") {
		t.Error("a reviewer is offered Delete link, which is configuration and belongs to an editor")
	}

	editor := new(bytes.Buffer)
	if err := r.pages["links"].ExecuteTemplate(editor, "content", View{Title: "l",
		Caps: map[string]bool{}, Data: map[string]any{
			"Links": rows, "Reviewer": false, "Editor": true}}); err != nil {
		t.Fatalf("the links page does not render for an editor: %v", err)
	}
	if !strings.Contains(editor.String(), "/links/l1/delete") {
		t.Error("an editor cannot delete a link")
	}
}

// An owner is chosen from the people the console knows — never typed in as a
// Toft id (the user's call, 2026-12-12) — with the app's own owners first.
// The reviewer roster keeps its typed-id fallback below; that is a setup page.
func TestTheIdentityFieldsSuggestWithoutConstraining(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	people := []Person{{ID: "u1", Name: "Ada Lovelace"}, {ID: "u2", Name: "Grace Hopper"}}

	var buf bytes.Buffer
	if err := r.pages["request"].ExecuteTemplate(&buf, "people", RequestData{
		Request: Request{ID: "r1", SourceAppName: "Orders", RequesterName: "Linus"}, MayAddPeople: true,
		Candidates: []Candidate{{Person: people[1]}, {Person: people[0], OwnsApp: true}}}); err != nil {
		t.Fatalf("the owners fragment does not render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{`<select id="owner-pick" name="user_id"`, `label="Owners of Orders"`, `value="u1"`, `value="u2"`, "Linus"} {
		if !strings.Contains(got, want) {
			t.Errorf("the add-an-owner form does not offer %q", want)
		}
	}
	if strings.Contains(got, "<datalist") || strings.Contains(got, `<input id="uid"`) {
		t.Error("an owner can still be typed in as an id")
	}
	if strings.Index(got, `value="u1"`) > strings.Index(got, `value="u2"`) {
		t.Error("the app's owner isn't offered first")
	}

	// The reviewer form is a real picker — groups from this install's
	// directory, people who have opened the console — with a typed id still
	// accepted behind it, so the picker never stops anybody being named.
	buf.Reset()
	if err := r.pages["reviewers"].ExecuteTemplate(&buf, "content", View{Title: "rv",
		Caps: map[string]bool{}, Data: map[string]any{
			"Roster": nil, "Groups": []Group{{ID: "g1", Name: "Change board", Members: 3}},
			"People": people, "On": map[string]bool{"user:u1": true}, "Kind": reviewerRoster}}); err != nil {
		t.Fatalf("the reviewers page does not render: %v", err)
	}
	got = buf.String()
	for _, want := range []string{`<select id="who"`, `value="group:g1"`, "Change board", `value="user:u2"`,
		"Grace Hopper", `name="subject_id"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the reviewer form does not offer %q", want)
		}
	}
	if !strings.Contains(got, "already added") {
		t.Error("somebody already on the roster is offered again")
	}
}

// The two things the source's policy can say about an app reach the picker
// before a request is raised, and a picker with neither says nothing about them.
func TestThePickerSaysWhatTheSourcePolicyDid(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	rows := []ReleaseRow{{Deployment: Deployment{ID: "d1", Status: "success", Current: true}}}
	render := func(data map[string]any) string {
		var buf bytes.Buffer
		if err := r.pages["new"].ExecuteTemplate(&buf, "releases", data); err != nil {
			t.Fatalf("the releases fragment does not render: %v", err)
		}
		return buf.String()
	}
	got := render(map[string]any{"AppID": "a1", "Rows": rows, "Locked": true,
		"Refused": refusedRelease(&DependencyReport{Refused: &struct {
			DeploymentID string `json:"deployment_id"`
			CommitSHA    string `json:"commit_sha"`
			Reason       string `json:"reason"`
		}{DeploymentID: "d2", CommitSHA: "def5678901234", Reason: "1 package flagged as malware."}})})
	for _, want := range []string{"Locked by dependency policy", "def56789", "was refused", "flagged as malware"} {
		if !strings.Contains(got, want) {
			t.Errorf("the picker does not say %q", want)
		}
	}
	quiet := render(map[string]any{"AppID": "a1", "Rows": rows, "Locked": false, "Refused": refusedRelease(nil)})
	if strings.Contains(quiet, "dependency policy on the source") || strings.Contains(quiet, "was refused") {
		t.Error("a picker for an app the policy left alone still talks about the policy")
	}
}

// The destination form is offered only while the request awaits review; once a
// reviewer decides, the name and the audience are what they approved.
func TestTheDestinationIsFixedOnceDecided(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	for _, tc := range []struct {
		may  bool
		want bool
	}{{true, true}, {false, false}} {
		w := httptest.NewRecorder()
		r.fragment(w, "request", "destination", RequestData{
			Request: Request{ID: "r1", Status: StatusApproved, DestinationSlug: "orders"},
			MayEdit: true, MayEditDestination: tc.may, Destination: "the existing app orders"})
		if got := strings.Contains(w.Body.String(), "/requests/r1/destination"); got != tc.want {
			t.Errorf("MayEditDestination=%v: form offered = %v", tc.may, got)
		}
	}
}

// A schedule is read in the zone the browser said it was typed in.
func TestAScheduleIsReadInTheBrowsersZone(t *testing.T) {
	form := func(off string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("tz_offset="+off))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_ = r.ParseForm()
		return r
	}
	at, err := time.ParseInLocation("2006-01-02T15:04", "2026-11-02T22:00", scheduleZone(form("-300")))
	if err != nil {
		t.Fatal(err)
	}
	if got := at.UTC().Format("15:04"); got != "03:00" {
		t.Errorf("22:00 at UTC-5 is %s UTC, want 03:00", got)
	}
	if scheduleZone(form("nonsense")) != time.Local || scheduleZone(form("99999")) != time.Local {
		t.Error("an unusable offset was not ignored")
	}
}

// A deployed request links to the app where it now runs.
func TestADeployedRequestLinksToTheApp(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	w := httptest.NewRecorder()
	r.fragment(w, "request", "progress", RequestData{
		Request: Request{ID: "r1", Status: StatusDeployed, DestinationSlug: "mc-hello"},
		Target:  &Target{Label: "trytoft", AppsURL: "https://apps.trytoft.dev/apps/"}})
	if !strings.Contains(w.Body.String(), `href="https://apps.trytoft.dev/apps/mc-hello/"`) {
		t.Errorf("no link to the app:\n%s", w.Body.String())
	}
}

// A promoted request renders with every check status a promotion can carry,
// the Promote action in both of its forms, and its provenance — so a wrong
// field cannot abort the page mid-tag, which is this console's known failure.
func TestAPromotedRequestRendersInEveryCheckState(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	now := time.Now()
	statuses := []string{CheckPass, CheckFail, CheckWaived, CheckDiffers, CheckAcknowledged, CheckNotRecorded}
	for _, st := range statuses {
		for _, kind := range []string{CheckLockfile, CheckParity} {
			req := Request{ID: "r2", Seq: 14, Status: StatusDeployed, SourceAppName: "Orders", TargetID: "t-prod",
				SourceReleaseLabel: "main@abc123", DestinationSlug: "orders", PromotedFrom: "r1",
				BundleSHA256: strings.Repeat("c", 64), CreatedAt: now}
			data := RequestData{
				Request: req, MayResolveChecks: true,
				Target:   &Target{ID: "t-prod", Label: "Prod", RequiresTargetID: "t-stage"},
				Upstream: &Request{ID: "r1", Seq: 12, BundleSHA256: strings.Repeat("c", 64)}, UpstreamLabel: "Stage",
				Kept: &Bundle{RequestID: "r2", Size: 4096},
				Checks: []Check{
					{ID: "c1", Kind: CheckDependencies, Tool: "Toft", Verdict: "clean", Summary: "On Stage: 3 direct dependencies"},
					{ID: "c2", Kind: kind, Tool: "Toft SBOM", Status: st, Summary: "summary", Report: "changed npm:a 1 → 2"},
				},
				Promotions: []PromotionOffer{
					{Target: Target{ID: "t-x", Label: "Prod EU"}, OK: true},
					{Target: Target{ID: "t-y", Label: "Prod US"}, Why: "A newer release has deployed to Stage since."},
				},
			}
			w := httptest.NewRecorder()
			r.page(w, 200, "request", View{Title: "r", Caps: map[string]bool{}, Data: data})
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(body, "<no value>") {
				t.Errorf("%s/%s: %d", kind, st, w.Code)
				continue
			}
			for _, want := range []string{"Promoted from", "#12", "Promote to Prod EU", "A newer release", "Kept for promotion"} {
				if !strings.Contains(body, want) {
					t.Errorf("%s/%s: the page lacks %q", kind, st, want)
				}
			}
			action := map[string]string{CheckLockfile + CheckFail: "/waive", CheckParity + CheckDiffers: "/acknowledge"}[kind+st]
			if action != "" && !strings.Contains(body, "/checks/c2"+action) {
				t.Errorf("%s/%s offers no %s", kind, st, action)
			}
			if action == "" && (strings.Contains(body, "/checks/c2/waive") || strings.Contains(body, "/checks/c2/acknowledge")) {
				t.Errorf("%s/%s offers an action it would refuse", kind, st)
			}
		}
	}
	// "Raise again" on a failed promotion is a promotion of the same upstream.
	var buf bytes.Buffer
	if err := r.pages["request"].ExecuteTemplate(&buf, "again",
		RequestData{Request: Request{ID: "r2", PromotedFrom: "r1", TargetID: "t-prod"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "promote=r1") {
		t.Errorf("raising a promotion again does not promote the same upstream: %s", buf.String())
	}
}

// The preselected release says where it came from — an earlier request or the
// assistant — and says nothing extra when it is the one serving anyway.
func TestThePreselectedReleaseSaysWhereItCameFrom(t *testing.T) {
	r := newRenderer(newURLs("/apps/mc"))
	render := func(current, again bool) string {
		var buf bytes.Buffer
		rows := []ReleaseRow{{Deployment: Deployment{ID: "d1", Status: "success", Current: current}, Wanted: true}}
		if err := r.pages["new"].ExecuteTemplate(&buf, "releases",
			map[string]any{"AppID": "a1", "Rows": rows, "WantedAny": true, "Again": again}); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if got := render(true, true); strings.Contains(got, "From the earlier request") || !strings.Contains(got, "Serving now") {
		t.Error("a preselected release that is serving gets a second label")
	}
	if got := render(false, true); !strings.Contains(got, "From the earlier request") {
		t.Error("a release copied from an earlier request isn't labelled so")
	}
	if got := render(false, false); !strings.Contains(got, "Suggested") || strings.Contains(got, "earlier request") {
		t.Error("the assistant's release is labelled as coming from an earlier request")
	}
}
