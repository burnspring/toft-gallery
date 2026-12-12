package main

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- The queue --------------------------------------------------------------

// QueueRow is one line of the home page, with everything it needs already
// resolved: a template that had to look a target up would be a template making
// database calls.
type QueueRow struct {
	Request
	TargetLabel string
	Mine        bool
	AwaitingMe  bool
	// ToScan is a request awaiting its scan, shown to the scanning team.
	ToScan bool
}

type QueueData struct {
	Tab      string
	Rows     []QueueRow
	Counts   map[string]int
	CanRaise bool
	// ScanOn words the page for a console where every request is scanned.
	ScanOn bool
}

// The home page is a queue, not a dashboard.
//
// People arrive with one of three questions — what needs my decision, what did
// I ask for, what is moving right now — and a dashboard answers none of them.
// So the primary axis is a tab strip with counts, because "To review (3)" has
// to be one click during a release window. No charts: nobody opens a
// change-management tool to learn a rate.
func (c *Console) handleQueue(w http.ResponseWriter, r *http.Request) {
	caller := c.resolveCaller(r)
	if c.refuseUnidentified(w, r, caller) {
		return
	}
	if !caller.Submitter {
		c.refuse(w, r, caller, http.StatusForbidden, "You’re not signed in to this app",
			"Sign in to Toft and open the app again.")
		return
	}

	ctx := r.Context()
	all, err := c.store.ListRequests(ctx)
	if err != nil {
		c.refuse(w, r, caller, http.StatusInternalServerError, "Couldn’t load requests", err.Error())
		return
	}
	targets, _ := c.store.ListTargets(ctx)
	labels := map[string]string{}
	for _, t := range targets {
		labels[t.ID] = t.Label
	}
	watching, _ := c.store.AppsSomeoneWasAddedTo(ctx, caller.ID())
	viewerOf := map[string]bool{}
	for _, rq := range all {
		vs, _ := c.store.ListRequestViewers(ctx, rq.ID)
		for _, v := range vs {
			if v.UserID == caller.ID() {
				viewerOf[rq.ID] = true
			}
		}
	}

	counts := map[string]int{}
	var rows []QueueRow
	for _, rq := range all {
		row := QueueRow{
			Request:     rq,
			TargetLabel: labels[rq.TargetID],
			// "Mine" is the ones I raised *and* the ones somebody added me to.
			// A person named on a request is watching it, which is the whole
			// reason they were named.
			Mine:       rq.RequesterID == caller.ID() || viewerOf[rq.ID],
			AwaitingMe: caller.Reviewer && rq.Status == StatusSubmitted && rq.RequesterID != caller.ID(),
			ToScan:     caller.Scanner && rq.Status == StatusScanning,
		}
		// The queue shows a person what the request page would let them open
		// (requestAudience): the roster and the console's editors see every
		// request, everybody else the ones they raised or were named on.
		if !(caller.Editor || caller.Reviewer || caller.Scanner) && !row.Mine {
			continue
		}
		if row.Mine {
			counts["mine"]++
		}
		if row.AwaitingMe {
			counts["review"]++
		}
		if row.ToScan {
			counts["scan"]++
		}
		counts["all"]++
		rows = append(rows, row)
	}

	// A reviewer with something waiting lands on it; everybody else on their own.
	tab := r.URL.Query().Get("tab")
	if tab != "mine" && tab != "review" && tab != "scan" && tab != "all" {
		tab = "mine"
		if counts["scan"] > 0 {
			tab = "scan"
		}
		if counts["review"] > 0 {
			tab = "review"
		}
	}

	var shown []QueueRow
	for _, row := range rows {
		switch tab {
		case "mine":
			if row.Mine {
				shown = append(shown, row)
			}
		case "review":
			if row.AwaitingMe {
				shown = append(shown, row)
			}
		case "scan":
			if row.ToScan {
				shown = append(shown, row)
			}
		default:
			shown = append(shown, row)
		}
	}

	data := QueueData{Tab: tab, Rows: shown, Counts: counts, CanRaise: caller.Viewer != nil, ScanOn: c.scanRequired(ctx)}
	_ = watching

	v := c.view(r, "Requests", "queue", caller, data)
	v.Setup = c.setupSteps(ctx, caller, v.Caps)
	if n, err := strconv.ParseInt(r.URL.Query().Get("deleted"), 10, 64); err == nil && n > 0 {
		v.Notice = &Notice{Tone: "info", Title: fmt.Sprintf("Request #%d was deleted", n),
			Body: "The history keeps a record that it existed and who deleted it."}
	}
	c.render.page(w, http.StatusOK, "queue", v)
}

// --- Raising one ------------------------------------------------------------

type NewRequestData struct {
	Apps     []App
	Targets  []Target
	Selected string
	Refusal  string
	// Watching names the apps this person can raise for because somebody added
	// them to a request, rather than because they own the app.
	Watching map[string]bool
	// NoteRequired is this install's house rule, carried onto the form so the
	// field is marked before it is refused rather than after.
	NoteRequired bool

	// The fields below carry a *previous* request onto a blank form — "raise
	// the same one again", offered on a request that failed, was rejected,
	// withdrawn or cancelled.
	//
	// It is a prefill and never a reopening. The new request is new: its own
	// row, its own reviewer, its own approval, and it re-checks that the person
	// may still raise for that app. What it saves is the retyping, which is the
	// whole of what was wrong before — a failed migration left the requester to
	// rebuild the app, the release, the target, the destination and the reason
	// from scratch, with the old request open in another tab to copy from.
	//
	// The release is carried by id and the picker still preselects it *only if
	// it is still there*: an approval is for particular bytes, and a release
	// pruned since is one this form must not silently substitute for.
	SelectedDeployment string
	SelectedTarget     string
	Reason             string
	Note               string
	DestSlug           string
	DestName           string
	DestVisibility     string
	// Again names the request this one was prefilled from, so the page can say
	// so rather than appearing to have remembered something.
	Again string
	// Next names the deployed request a "migrate a newer release" link came
	// from, and Sent the release that request sent. The form carries the app
	// and the target and leaves the release to choose; the picker marks Sent
	// so nobody sends the same bytes twice thinking they were newer.
	Next string
	Sent string
	// NextFailed says that earlier request failed its scan — the new one is a
	// fix rather than a next version — and NextSeq is its number.
	NextFailed bool
	NextSeq    int64
	// ReviewOff is the Settings switch: a request is approved as it is raised.
	ReviewOff bool
	// ScanOn is the other one: a request waits for the scanning team first.
	ScanOn bool

	// Gated is every target a request cannot name directly, each with the
	// label of the target it takes releases from. Listed, never offered.
	Gated []Target
	// Promote is the upstream request a ?promote= link named, and
	// PromoteTargets the targets it may go to now. PromoteWhy is why it
	// cannot, shown instead of the form.
	Promote        *Request
	PromoteTargets []Target
	PromoteWhy     string
}

// raisableApps is the apps the console will offer, and it is deliberately
// narrower than what this person can *read*.
//
// Toft has one definition of "readable apps" and it lives in auth.CanRead.
// An app that filtered the list by re-deriving the grant ladder would be a
// second definition, in a second language, drifting from the first. Ownership
// is the one predicate this console can compute from data it already holds —
// the app row's two owner columns and the viewer's group list — and it is
// strictly narrower than readability, so it can never offer somebody an app
// they may not see.
//
// The second half is this console's own: an app somebody was **named on** in a
// past request. That is not a re-derivation of anything on the platform — it is
// a fact this app recorded when a requester added them — and it is what makes
// "they can request future migrations" true rather than a sentence in a README.
func (c *Console) raisableApps(ctx context.Context, caller Caller) ([]App, map[string]bool, error) {
	source, err := c.store.SourceTarget(ctx)
	if err != nil || source == nil {
		return nil, nil, fmt.Errorf("this install hasn’t been added as the source yet; an editor adds it under Setup → Source and targets")
	}
	p, err := c.platformFor(source)
	if err != nil {
		return nil, nil, err
	}
	apps, err := p.Apps(ctx)
	if err != nil {
		return nil, nil, err
	}
	watching, err := c.store.AppsSomeoneWasAddedTo(ctx, caller.ID())
	if err != nil {
		return nil, nil, err
	}
	groups := caller.GroupIDs()

	var out []App
	for _, a := range apps {
		owned := (a.OwnerID != "" && a.OwnerID == caller.ID()) ||
			(a.OwnerGroupID != "" && groups[a.OwnerGroupID])
		if owned || watching[a.ID] {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, watching, nil
}

func (c *Console) handleNewRequestForm(w http.ResponseWriter, r *http.Request) {
	caller := c.resolveCaller(r)
	if c.refuseUnidentified(w, r, caller) {
		return
	}
	if caller.Viewer == nil {
		c.refuse(w, r, caller, http.StatusForbidden, "The console can’t tell who you are",
			"Raising a request needs viewer identity, which is off for this app. A Toft administrator can turn it on.")
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	data := NewRequestData{
		Selected:           q.Get("app"),
		SelectedDeployment: q.Get("deployment"),
		SelectedTarget:     q.Get("target"),
		Reason:             q.Get("reason"),
		Note:               q.Get("note"),
		DestSlug:           q.Get("slug"),
		DestName:           q.Get("name"),
		DestVisibility:     q.Get("visibility"),
		Again:              q.Get("again"),
		Next:               q.Get("next"),
		Sent:               q.Get("sent"),
		ReviewOff:          c.reviewOff(r.Context()),
		ScanOn:             c.scanRequired(r.Context()),
	}
	// Every one of those is a *suggestion in a form field*, and none of them is
	// trusted: the app is re-checked against what this person may raise for,
	// the release is re-read from the source, and the target is re-read from
	// the console's own rows — all in handleCreateRequest, exactly as they are
	// for a form nobody prefilled. A query string is not an authorization
	// decision, and a link somebody was sent must not become one.
	if data.Next != "" {
		if nx, _ := c.store.GetRequest(ctx, data.Next); nx != nil {
			if _, ok := c.requestAudience(ctx, caller, nx); ok {
				data.NextFailed, data.NextSeq = nx.Status == StatusScanFailed, nx.Seq
			}
		}
	}
	if data.DestVisibility != "" && data.DestVisibility != "private" &&
		data.DestVisibility != "authenticated" && data.DestVisibility != "public" {
		data.DestVisibility = ""
	}
	apps, watching, err := c.raisableApps(ctx, caller)
	if err != nil {
		data.Refusal = err.Error()
	}
	data.Apps, data.Watching = apps, watching
	if settings, err := c.store.Settings(ctx); err == nil {
		data.NoteRequired = settings[SettingRequireNoteOnNew] == "true"
	}
	targets, _ := c.store.ListTargets(ctx)
	labels := map[string]string{}
	for _, t := range targets {
		labels[t.ID] = t.Label
	}
	for _, t := range targets {
		switch {
		case t.Kind != TargetKindTarget:
		case t.Gated():
			t.RequiresLabel = labels[t.RequiresTargetID]
			data.Gated = append(data.Gated, t)
		default:
			data.Targets = append(data.Targets, t)
		}
	}
	if id := q.Get("promote"); id != "" {
		data.Promote, data.PromoteTargets, data.PromoteWhy = c.promotionFor(ctx, caller, id)
	}
	v := c.view(r, "New request", "queue", caller, data)
	v.Setup = c.setupSteps(ctx, caller, v.Caps)
	c.render.page(w, http.StatusOK, "new", v)
}

// handleReleasePicker is the dialog's body, fetched when it opens rather than
// with the page: the difference between a form that appears and one that waits.
//
// Each row carries when it was deployed and by whom, the branch and short
// commit, whether it is **the release serving right now** — badged and
// preselected — and Toft's own dependency verdict for it. Ids alone would
// teach the submitter that they chose an app and the release was incidental,
// which is the exact misunderstanding this design exists to prevent.
func (c *Console) handleReleasePicker(w http.ResponseWriter, r *http.Request) {
	caller := c.resolveCaller(r)
	if c.refuseUnidentified(w, r, caller) {
		return
	}
	if caller.Viewer == nil {
		http.Error(w, "You don’t have permission to do that.", http.StatusForbidden)
		return
	}
	// The name the form actually sends. The select is `name="app_id"` and the
	// fragment is fetched with hx-include, so reading anything else here is a
	// picker that never fills in.
	appID := r.URL.Query().Get("app_id")
	if appID == "" {
		c.render.fragment(w, "new", "releases", nil)
		return
	}
	// The release a "raise it again" link carried. It preselects a row and
	// nothing more: if that deployment has since been pruned it is simply not
	// in the list, and the picker falls back to badging what is serving now —
	// which is the honest outcome, because the bytes somebody approved are gone
	// and no other release is a substitute for them.
	want := r.URL.Query().Get("want")
	// A release is named either by "raise it again" (again set) or by the
	// assistant's prepared form (not), and the picker says which.
	again := r.URL.Query().Get("again") != ""
	// The release a "migrate a newer release" link says is already there. It
	// is marked and never preselected: the point of that link is a different one.
	sent := r.URL.Query().Get("sent")
	// failed: that release failed its scan, so it is shown and not offered.
	failed := r.URL.Query().Get("failed") != ""
	source, err := c.store.SourceTarget(r.Context())
	if err != nil || source == nil {
		c.render.fragment(w, "new", "releases", map[string]any{
			"Error": "This install hasn’t been added as the source yet."})
		return
	}
	p, err := c.platformFor(source)
	if err != nil {
		c.render.fragment(w, "new", "releases", map[string]any{"Error": err.Error()})
		return
	}
	deploys, err := p.Deployments(r.Context(), appID)
	if err != nil {
		c.render.fragment(w, "new", "releases", map[string]any{"Error": err.Error()})
		return
	}
	// The platform's own verdict is per app rather than per deployment, so it
	// is read once and shown against the release it names — the one that was
	// serving when it was scanned, which is not always the row marked current.
	// Attaching it to every row would claim a scan of releases nobody scanned.
	// A read that fails is nil, which every use below reads as not recorded.
	rep, _ := p.Dependencies(r.Context(), appID)

	// Releases an open request already carries, for this app.
	open := map[string]Request{}
	if reqs, err := c.store.RequestsForApp(r.Context(), appID); err == nil {
		for _, rq := range reqs {
			if _, seen := open[rq.SourceDeploymentID]; !seen && !Terminal(rq.Status) {
				open[rq.SourceDeploymentID] = rq
			}
		}
	}
	var rows []ReleaseRow
	found, noNewer := false, false
	for _, d := range deploys {
		if d.Status != "success" {
			continue
		}
		item := ReleaseRow{Deployment: d, Label: d.Label()}
		// With no release named, the reason there is none (off, never
		// scanned, no advisory data) belongs on the serving row, as before.
		if rep.Describes(d.ID) || (d.Current && (rep == nil || rep.Serving == nil)) {
			item.Verdict, item.Why = rep.VerdictFor(d.ID)
		}
		if want != "" && d.ID == want {
			item.Wanted, found = true, true
		}
		if rq, ok := open[d.ID]; ok {
			item.OpenSeq, item.OpenStatus = rq.Seq, rq.Status
		}
		if sent != "" && d.ID == sent {
			item.Sent = true
			// Nothing newer has been deployed here than what is already there.
			noNewer = noNewer || d.Current
		}
		rows = append(rows, item)
		if len(rows) >= 25 {
			break
		}
	}
	c.render.fragment(w, "new", "releases", map[string]any{
		"Rows": rows, "AppID": appID,
		// WantedAny is what decides whether "serving now" still gets the
		// default. A copied release that is still on the list wins it, because
		// the person following that link asked for those bytes; with nothing
		// copied, or nothing found, the current release keeps it as before.
		"WantedAny": found,
		"Again":     again,
		// Sent says the picker came from "migrate a newer release", and
		// NoNewer that the release serving here is the one already sent.
		"Sent":    sent != "",
		"Failed":  failed,
		"NoNewer": noNewer,
		// Said out loud rather than passed over: somebody followed a link
		// offering to send the same release again and it is not on the list.
		"Gone": want != "" && !found,
		// Both said before the request is raised rather than discovered after:
		// a source app the policy has locked, and a newer build the policy
		// turned away, which is why it is not a row here.
		"Locked":  rep != nil && rep.LockedByPolicy,
		"Refused": refusedRelease(rep)})
}

// refusedRelease is the picker's sentence about a deploy the source's policy
// turned away, or nil when there is none.
func refusedRelease(rep *DependencyReport) map[string]string {
	if rep == nil || rep.Refused == nil {
		return nil
	}
	sha := rep.Refused.CommitSHA
	if len(sha) > 8 {
		sha = sha[:8]
	}
	return map[string]string{"SHA": sha, "Reason": rep.Refused.Reason}
}

func (c *Console) handleCreateRequest(w http.ResponseWriter, r *http.Request) {
	caller := c.resolveCaller(r)
	if c.refuseUnidentified(w, r, caller) {
		return
	}
	if caller.Viewer == nil {
		http.Error(w, "You don’t have permission to do that.", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn’t be read. Reload the page and try again.", http.StatusBadRequest)
		return
	}
	if from := trimForm(r, "promoted_from"); from != "" {
		c.createPromotion(w, r, caller, from)
		return
	}

	appID := trimForm(r, "app_id")
	deployID := trimForm(r, "deployment_id")
	targetID := trimForm(r, "target_id")
	if appID == "" || deployID == "" || targetID == "" {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "The request is incomplete",
			"Choose an app, a release and a target.")
		return
	}

	// The offer is the gate. Re-derived here rather than trusted from the form,
	// because a form field is not an authorization decision.
	apps, _, err := c.raisableApps(ctx, caller)
	if err != nil {
		c.refuse(w, r, caller, http.StatusBadGateway, "Couldn’t read the source install", err.Error())
		return
	}
	var app *App
	for i := range apps {
		if apps[i].ID == appID {
			app = &apps[i]
		}
	}
	if app == nil {
		// The refusal names the remedy, which is what the platform's own rule
		// asks of every refusal. An editor on somebody else's app cannot raise
		// a migration for it, and the copy says so rather than rendering an
		// empty list.
		c.refuse(w, r, caller, http.StatusForbidden, "You can’t migrate that app",
			"You can migrate apps you own, directly or through a group, and apps you’ve been added to on a request. Ask the app’s owner to raise this one or add you to a request.")
		return
	}

	target, err := c.store.GetTarget(ctx, targetID)
	if err != nil || target == nil || target.Kind != TargetKindTarget {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "That target doesn’t exist", "Choose one from the list.")
		return
	}
	// A gated target takes nothing from the source directly. The form never
	// offers one, so this is a form built by hand.
	if target.Gated() {
		up, _ := c.store.GetTarget(ctx, target.RequiresTargetID)
		upLabel := "the target it requires"
		if up != nil {
			upLabel = up.Label
		}
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, target.Label+" takes releases from "+upLabel,
			fmt.Sprintf("%s takes releases from %s. Promote a deployed %s request.", target.Label, upLabel, upLabel))
		return
	}

	// The install's own house rule, if it has set one. Checked here rather than
	// left to the reviewer, because the alternative is a request that comes
	// back a day later for a sentence its author has by then forgotten.
	settings, _ := c.store.Settings(ctx)
	if settings[SettingRequireNoteOnNew] == "true" && trimForm(r, "note") == "" {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "A note is required",
			"Add a note for the reviewer saying what’s in this release and what to watch after it ships.")
		return
	}

	source, _ := c.store.SourceTarget(ctx)
	sp, err := c.platformFor(source)
	if err != nil {
		c.refuse(w, r, caller, http.StatusBadGateway, "Couldn’t read the source install", err.Error())
		return
	}
	deploy, err := sp.Deployment(ctx, appID, deployID)
	if err != nil {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "Couldn’t read that release", err.Error())
		return
	}
	// The picker offers only successful releases; a form built by hand is
	// held to the same rule here, rather than failing minutes after approval.
	if deploy.Status != "success" {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "That release didn’t build",
			"Only a release that built successfully can be migrated. Choose one from the list.")
		return
	}
	if vis := trimForm(r, "destination_visibility"); !validVisibility(vis) {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "Choose a valid visibility",
			"Choose private, signed-in viewers or public.")
		return
	}

	// What it will be called on the far side. Defaulted from the link if one
	// exists — so a rename carries to the next request — and from the source
	// app's own slug if none does.
	link, _ := c.store.FindLink(ctx, targetID, appID)
	destSlug := sanitizeSlug(trimForm(r, "destination_slug"))
	if destSlug == "" {
		destSlug = defaultSlug(link, target, source, app.Slug, "")
	}
	destName := appName(trimForm(r, "destination_name"))
	if destName == "" {
		destName = defaultName(link, app.Name, "")
	}

	req := &Request{
		ID:                    newID(),
		Status:                c.firstStatus(ctx),
		TargetID:              targetID,
		SourceAppID:           app.ID,
		SourceAppSlug:         app.Slug,
		SourceAppName:         app.Name,
		SourceDeploymentID:    deploy.ID,
		SourceReleaseLabel:    deploy.Label(),
		RequesterID:           caller.ID(),
		RequesterName:         caller.Name(),
		RequesterEmail:        caller.Email(),
		Reason:                trimForm(r, "reason"),
		Note:                  trimForm(r, "note"),
		DestinationSlug:       destSlug,
		DestinationName:       destName,
		DestinationVisibility: trimForm(r, "destination_visibility"),
		OwnerGroupID:          target.DefaultOwnerGroupID,
		OwnerGroupName:        target.DefaultOwnerGroupName,
		NotifyRequester:       r.FormValue("notify") == "on",
	}
	if link != nil {
		req.TargetAppID = link.TargetAppID
	}
	c.holdOwnerGroup(ctx, req, target, trimForm(r, "owner_group_id"))
	if err := c.store.InsertRequest(ctx, req); err != nil {
		c.refuse(w, r, caller, http.StatusInternalServerError, "Couldn’t save the request", err.Error())
		return
	}
	_ = c.store.WriteEvent(ctx, Event{
		Action: "request.submitted", ActorID: caller.ID(), ActorName: caller.Name(),
		RequestID: req.ID, SourceAppID: app.ID, TargetID: targetID,
		Detail: fmt.Sprintf("%s → %s, release %s, as %s",
			app.Name, target.Label, deploy.Label(), destSlug)})

	// The dependency verdict for the exact release being promoted, recorded on
	// the request at the moment it is raised. It is the one check kind with a
	// producer today, and it is worth more than a panel of placeholders.
	c.recordDependencyCheck(ctx, sp, req)

	c.afterRaise(r, req, target, trimForm(r, "owner_group_id"))
	c.redirect(w, r, "/requests/"+req.ID)
}

func (c *Console) recordDependencyCheck(ctx context.Context, sp *Platform, req *Request) {
	c.recordVerdict(ctx, sp, req.SourceAppID, req.SourceDeploymentID, req, "")
}

// recordVerdict records the platform's dependency verdict for one deployment
// of one app on whichever install p reaches. `where` prefixes the summary when
// that install is not the source.
func (c *Console) recordVerdict(ctx context.Context, p *Platform, appID, deployID string, req *Request, where string) {
	rep, err := p.Dependencies(ctx, appID)
	if err != nil {
		// Absent, not failed, and never rendered as a pass: *not recorded* is
		// not *clean*.
		return
	}
	verdict, summary := rep.VerdictFor(deployID)
	if where != "" {
		summary = where + ": " + summary
	}
	if rep.LockedByPolicy {
		summary += "; Toft’s dependency policy has locked this app on the source"
	}
	now := time.Now().UTC()
	_ = c.store.SaveCheck(ctx, Check{
		ID: newID(), RequestID: req.ID, Kind: "dependencies", Tool: "Toft",
		Status: "recorded", Verdict: verdict, Summary: summary, RanAt: &now})
}

// --- Promoting one ------------------------------------------------------------

// promotionFor resolves a promotion of one upstream request for this person:
// the request, the targets that take releases from its target and may take
// this one now, and — when there are none — the sentence saying why, which the
// form shows in place of itself.
func (c *Console) promotionFor(ctx context.Context, caller Caller, upstreamID string) (*Request, []Target, string) {
	upstream, err := c.store.GetRequest(ctx, upstreamID)
	if err != nil || upstream == nil {
		return nil, nil, "That request doesn’t exist on this console."
	}
	apps, _, err := c.raisableApps(ctx, caller)
	if err != nil {
		return upstream, nil, err.Error()
	}
	mine := false
	for _, a := range apps {
		mine = mine || a.ID == upstream.SourceAppID
	}
	if !mine {
		return upstream, nil, "You can promote apps you can raise requests for: apps you own, directly or through a group, and apps you’ve been added to on a request."
	}
	upLabel := "its target"
	if t, _ := c.store.GetTarget(ctx, upstream.TargetID); t != nil {
		upLabel = t.Label
	}
	gated, err := c.store.TargetsRequiring(ctx, upstream.TargetID)
	if err != nil {
		return upstream, nil, "Couldn’t read the console’s targets: " + err.Error()
	}
	if len(gated) == 0 {
		return upstream, nil, "No target takes releases from " + upLabel + ", so there’s nowhere to promote this to. Raise an ordinary request instead."
	}
	var ok []Target
	why := ""
	for _, t := range gated {
		t.RequiresLabel = upLabel
		if yes, w := promotable(ctx, c.reads(), upstream, upLabel, &t); yes {
			ok = append(ok, t)
		} else if why == "" {
			why = w
		}
	}
	if len(ok) == 0 {
		return upstream, nil, why
	}
	// Asked last, so a request that could not be promoted anyway is refused
	// for that reason rather than for the bundle a prune already removed.
	if b, _ := c.store.BundleInfo(ctx, upstream.ID); b == nil {
		return upstream, nil, fmt.Sprintf("The console kept no copy of what was sent to %s. Send it to %s again and promote that.", upLabel, upLabel)
	}
	return upstream, ok, ""
}

// createPromotion raises a request to a gated target from a deployed upstream
// request.
//
// **The app, the release and the bytes are copied from the upstream row on the
// server**, never read from the form: what is being promoted is exactly what
// went to Stage, and a deployment_id in the posted form is ignored. The
// requester writes what is theirs to write — the reason, the note, where it
// lands — and the approval is its own, by a reviewer who is not them.
func (c *Console) createPromotion(w http.ResponseWriter, r *http.Request, caller Caller, upstreamID string) {
	ctx := r.Context()
	upstream, targets, why := c.promotionFor(ctx, caller, upstreamID)
	if why != "" {
		status := http.StatusUnprocessableEntity
		if upstream == nil {
			status = http.StatusNotFound
		}
		c.refuse(w, r, caller, status, "This can’t be promoted", why)
		return
	}
	var target *Target
	for i := range targets {
		if targets[i].ID == trimForm(r, "target_id") {
			target = &targets[i]
		}
	}
	if target == nil {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "Choose where to promote it",
			"Choose one of the targets that take releases from "+targets[0].RequiresLabel+".")
		return
	}
	settings, _ := c.store.Settings(ctx)
	if settings[SettingRequireNoteOnNew] == "true" && trimForm(r, "note") == "" {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "A note is required",
			"Add a note for the reviewer saying what’s in this release and what to watch after it ships.")
		return
	}
	vis := trimForm(r, "destination_visibility")
	if !validVisibility(vis) {
		c.refuse(w, r, caller, http.StatusUnprocessableEntity, "Choose a valid visibility",
			"Choose private, signed-in viewers or public.")
		return
	}
	link, _ := c.store.FindLink(ctx, target.ID, upstream.SourceAppID)
	source, _ := c.store.SourceTarget(ctx)
	destSlug := sanitizeSlug(trimForm(r, "destination_slug"))
	if destSlug == "" {
		destSlug = defaultSlug(link, target, source, upstream.SourceAppSlug, upstream.DestinationSlug)
	}
	destName := appName(trimForm(r, "destination_name"))
	if destName == "" {
		destName = defaultName(link, upstream.SourceAppName, upstream.DestinationName)
	}

	req := &Request{
		ID:                    newID(),
		Status:                c.firstStatus(ctx),
		TargetID:              target.ID,
		SourceAppID:           upstream.SourceAppID,
		SourceAppSlug:         upstream.SourceAppSlug,
		SourceAppName:         upstream.SourceAppName,
		SourceDeploymentID:    upstream.SourceDeploymentID,
		SourceReleaseLabel:    upstream.SourceReleaseLabel,
		RequesterID:           caller.ID(),
		RequesterName:         caller.Name(),
		RequesterEmail:        caller.Email(),
		Reason:                trimForm(r, "reason"),
		Note:                  trimForm(r, "note"),
		DestinationSlug:       destSlug,
		DestinationName:       destName,
		DestinationVisibility: vis,
		OwnerGroupID:          target.DefaultOwnerGroupID,
		OwnerGroupName:        target.DefaultOwnerGroupName,
		NotifyRequester:       r.FormValue("notify") == "on",
		PromotedFrom:          upstream.ID,
	}
	if link != nil {
		req.TargetAppID = link.TargetAppID
	}
	c.holdOwnerGroup(ctx, req, target, trimForm(r, "owner_group_id"))
	if err := c.store.InsertRequest(ctx, req); err != nil {
		c.refuse(w, r, caller, http.StatusInternalServerError, "Couldn’t save the request", err.Error())
		return
	}
	_ = c.store.WriteEvent(ctx, Event{
		Action: "request.submitted", ActorID: caller.ID(), ActorName: caller.Name(),
		RequestID: req.ID, SourceAppID: req.SourceAppID, TargetID: target.ID,
		Detail: fmt.Sprintf("%s, promoted from request #%d on %s → %s, release %s, as %s",
			req.SourceAppName, upstream.Seq, target.RequiresLabel, target.Label, req.SourceReleaseLabel, destSlug)})
	c.recordPromotionChecks(ctx, req, upstream, target)
	c.afterRaise(r, req, target, trimForm(r, "owner_group_id"))
	c.redirect(w, r, "/requests/"+req.ID)
}

// firstStatus is where a new request starts: awaiting its scan when Settings
// asks for one, else awaiting review.
func (c *Console) firstStatus(ctx context.Context) string {
	if c.scanRequired(ctx) {
		return StatusScanning
	}
	return StatusSubmitted
}

func (c *Console) scanRequired(ctx context.Context) bool {
	settings, _ := c.store.Settings(ctx)
	return settings[SettingScanRequired] == "true"
}

// holdOwnerGroup keeps the owning group the form asked for when nobody will
// be there to choose one later: review off and a scan to wait for, so the
// approval that follows the scan is nobody's. It is re-checked against the
// target's directory then, as it would have been now.
func (c *Console) holdOwnerGroup(ctx context.Context, req *Request, target *Target, group string) {
	if req.Status == StatusScanning && group != "" && target.DefaultOwnerGroupID == "" && c.reviewOff(ctx) {
		req.OwnerGroupID = group
	}
}

// afterRaise is what follows a request being saved: the scanning team is told
// it has something to scan, or — with no scan to wait for — it is approved
// without review if Settings says so, and otherwise the reviewers are told.
func (c *Console) afterRaise(r *http.Request, req *Request, target *Target, group string) {
	ctx := r.Context()
	if req.Status == StatusScanning {
		c.notifyRoster(ctx, req, rosterScanners, "scanning team", "A migration needs a security scan",
			fmt.Sprintf("%s raised a request to move %s to %s.\n\nAttach the scan reports to request #%d in the Migration console, then mark it ready for review — or fail the scan, with the reason.",
				req.RequesterName, req.SourceAppName, target.Label, c.seqOf(ctx, req)))
		return
	}
	c.readyForReview(r, req, target, group)
}

// readyForReview is a request arriving at review, from its raise or from its
// scan: approved straight away when review is off, else the reviewers are told.
func (c *Console) readyForReview(r *http.Request, req *Request, target *Target, group string) {
	if c.approveUnreviewed(r, req, target, group) {
		return
	}
	ctx := r.Context()
	text := fmt.Sprintf("%s raised a request to move %s to %s, and it is waiting for review.", req.RequesterName, req.SourceAppName, target.Label)
	if req.ScannedByName != "" {
		text += fmt.Sprintf(" %s attached the scan reports and marked it ready.", req.ScannedByName)
	}
	text += fmt.Sprintf("\n\nOpen request #%d in the Migration console to approve or reject it.", c.seqOf(ctx, req))
	c.notifyRoster(ctx, req, rosterReviewers, "reviewers", "A migration is waiting for review", text)
}

// seqOf is the request's number, which InsertRequest leaves to the database.
func (c *Console) seqOf(ctx context.Context, req *Request) int64 {
	if req.Seq == 0 {
		if got, _ := c.store.GetRequest(ctx, req.ID); got != nil {
			req.Seq = got.Seq
		}
	}
	return req.Seq
}

// recordPromotionChecks records what a promotion is judged on when it is
// raised: the dependency verdict **from the upstream target**, which is the one
// install guaranteed to be serving exactly this release, and — where the
// target asks for it — the lockfile reading of the SBOM kept from it.
func (c *Console) recordPromotionChecks(ctx context.Context, req, upstream *Request, target *Target) {
	if up, _ := c.store.GetTarget(ctx, upstream.TargetID); up != nil {
		if p, err := c.platformFor(up); err == nil {
			c.recordVerdict(ctx, p, upstream.TargetAppID, upstream.TargetDeploymentID, req, "On "+up.Label)
		}
	}
	if !target.RequiresLockfile {
		return
	}
	sbom := ""
	if b, _ := c.store.BundleInfo(ctx, upstream.ID); b != nil {
		sbom = b.SBOM
	}
	status, summary := lockfileCheck(sbom, target.RequiresLabel)
	now := time.Now().UTC()
	_ = c.store.SaveCheck(ctx, Check{ID: newID(), RequestID: req.ID, Kind: CheckLockfile,
		Tool: "Toft SBOM", Status: status, Summary: summary, RanAt: &now})
}

// defaultSlug is what an app is called on a target when nobody typed a name:
// the name it has there already (so a rename carries to the next request);
// on this same install, its own name with the target's label, because its own
// is taken; the name a promotion's upstream request used; or its own name.
func defaultSlug(link *Link, target, source *Target, appSlug, upstreamSlug string) string {
	switch {
	case link != nil && link.TargetAppSlug != "":
		return link.TargetAppSlug
	case sameInstall(target, source):
		return sameInstallSlug(appSlug, target.Label)
	case upstreamSlug != "":
		return upstreamSlug
	}
	return appSlug
}

// appName is a display name as Toft takes one: trimmed, at most 100
// characters, no control characters. "" when nothing usable is left.
func appName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 100 {
		s = strings.TrimSpace(string(r[:100]))
	}
	return s
}

// defaultName is what an app is called on a target when nobody typed a name:
// what it is called there already, the upstream request's choice for a
// promotion, or its name here.
func defaultName(link *Link, appName, upstreamName string) string {
	switch {
	case link != nil && link.TargetAppName != "":
		return link.TargetAppName
	case upstreamName != "":
		return upstreamName
	}
	return appName
}

// TargetInfo is what the request form shows once an app and a target are
// chosen: the name the app will have there, and with review off, what a
// reviewer would otherwise have decided.
type TargetInfo struct {
	Target    *Target
	Name      string
	Slug      string
	Existing  bool
	ReviewOff bool
	NeedGroup bool
	Groups    []Group
	Why       string
}

// handleTargetInfo is the fragment under the target on the request form: the
// name the app will have there, shown and editable rather than left to a
// default nobody can see. With review off there is nobody to choose the owning
// group either, so a first migration to a target that fixes none asks here.
// Empty until both an app and a target are chosen.
func (c *Console) handleTargetInfo(w http.ResponseWriter, r *http.Request) {
	caller := c.resolveCaller(r)
	ctx := r.Context()
	q := r.URL.Query()
	if caller.Viewer == nil {
		return
	}
	target, _ := c.store.GetTarget(ctx, q.Get("target_id"))
	if target == nil || target.Kind != TargetKindTarget {
		return
	}
	var appID, appSlug, appTitle, upstreamSlug, upstreamName string
	if id := q.Get("promoted_from"); id != "" {
		up, _ := c.store.GetRequest(ctx, id)
		if up == nil {
			return
		}
		appID, appSlug, appTitle = up.SourceAppID, up.SourceAppSlug, up.SourceAppName
		upstreamSlug, upstreamName = up.DestinationSlug, up.DestinationName
	} else if appID = q.Get("app_id"); appID != "" {
		apps, _, _ := c.raisableApps(ctx, caller)
		for _, a := range apps {
			if a.ID == appID {
				appSlug, appTitle = a.Slug, a.Name
			}
		}
	}
	if appSlug == "" {
		return
	}
	link, _ := c.store.FindLink(ctx, target.ID, appID)
	source, _ := c.store.SourceTarget(ctx)
	info := TargetInfo{Target: target, Existing: link != nil, ReviewOff: c.reviewOff(ctx),
		Slug: sanitizeSlug(q.Get("slug"))}
	if info.Slug == "" {
		info.Slug = defaultSlug(link, target, source, appSlug, upstreamSlug)
	}
	if info.Name = appName(q.Get("name")); info.Name == "" {
		info.Name = defaultName(link, appTitle, upstreamName)
	}
	if info.ReviewOff && link == nil && target.DefaultOwnerGroupID == "" {
		info.NeedGroup = true
		info.Groups, info.Why = c.targetGroups(ctx, target)
	}
	c.render.fragment(w, "new", "targetinfo", info)
}
