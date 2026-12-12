package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The platform's wire contract, pinned against a real response.
//
// A mistyped `json:` tag does not fail — it renders a zero value, and a release
// picker showing "1 Jan 0001 · by manual" is a picker nobody trusts. This body
// is what GET /apps/{id}/deployments actually answered, trimmed.
func TestADeploymentIsReadTheWayThePlatformWritesIt(t *testing.T) {
	const body = `{
	  "id": "62c4e516",
	  "app_id": "68e2e801",
	  "commit_sha": "011187fe0118de6c69d977b0dc8245814bf6ebfc",
	  "branch": "main",
	  "status": "success",
	  "triggered_by": "manual",
	  "execution_mode": "shared",
	  "runtime_language": "go",
	  "runtime_version": "1.27.0",
	  "started_at": "2026-08-26T20:53:08.442143Z",
	  "finished_at": "2026-08-26T20:53:10.764962Z",
	  "current": true,
	  "serving": true
	}`
	var d Deployment
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	if d.StartedAt.IsZero() || d.FinishedAt == nil {
		t.Fatalf("the timestamps did not land: started=%v finished=%v", d.StartedAt, d.FinishedAt)
	}
	if !d.Current {
		t.Error("the serving release did not read as current, so the picker would preselect nothing")
	}
	label := d.Label()
	for _, want := range []string{"main@011187fe", "26 Aug 2026", "by manual", "go 1.27.0"} {
		if !contains(label, want) {
			t.Errorf("the release label %q does not carry %q — a picker showing ids teaches the "+
				"submitter that they chose an app and the release was incidental", label, want)
		}
	}
	if contains(label, "0001") {
		t.Errorf("the label carries a zero time: %q", label)
	}
}

// Four states that are not the same thing, and only one of them is "clean".
// *Not recorded* is not *clean*, and a chip that said otherwise would be the
// worst possible thing on an approval screen.
func TestADependencyVerdictNeverInventsAPass(t *testing.T) {
	off := `{"mode":"off","enforcing":false,"available":false,
	  "reason":"Dependency policy is off on this install.","has_data":false,"scanned":false}`
	var r DependencyReport
	if err := json.Unmarshal([]byte(off), &r); err != nil {
		t.Fatal(err)
	}
	word, why := r.Verdict()
	if word != "" {
		t.Errorf("policy off rendered as %q; it must render as absent", word)
	}
	if !contains(why, "off on this install") {
		t.Errorf("the sentence does not carry the platform's own words: %q", why)
	}

	var nilRep *DependencyReport
	if w, _ := nilRep.Verdict(); w != "" {
		t.Errorf("an absent report rendered as %q", w)
	}

	noData := DependencyReport{Available: true, HasData: false}
	if w, why := noData.Verdict(); w != "" || !contains(why, "isn’t a clean result") {
		t.Errorf("a feed that never loaded rendered as %q / %q", w, why)
	}

	notScanned := DependencyReport{Available: true, HasData: true, Scanned: false}
	if w, _ := notScanned.Verdict(); w != "" {
		t.Errorf("an unscanned release rendered as %q", w)
	}

	clean := DependencyReport{Available: true, HasData: true, Scanned: true}
	clean.Serving = &struct {
		DeploymentID string `json:"deployment_id"`
		Counts       struct {
			Total    int `json:"total"`
			Malware  int `json:"malware"`
			Blocking int `json:"blocking"`
			Counted  int `json:"counted"`
			Unknown  int `json:"unknown"`
		} `json:"counts"`
		Direct int `json:"direct"`
	}{Direct: 6}
	if w, _ := clean.Verdict(); w != "clean" {
		t.Errorf("a completed scan with nothing counted rendered as %q", w)
	}
	clean.Serving.Counts.Malware = 1
	if w, _ := clean.Verdict(); w != "vulnerable" {
		t.Errorf("malware rendered as %q; there is no mode in which somebody should have to go "+
			"looking for it", w)
	}
	if tone("vulnerable") != "danger" || tone("warn") != "attention" || tone("clean") != "ok" {
		t.Error("a verdict word does not map to the tone it means")
	}
}

// The single-app read is an envelope and the list is bare rows, and reading one
// as the other yields a zero-valued app rather than an error — which is why
// they are two functions and this test exists.
func TestTheSingleAppReadIsAnEnvelope(t *testing.T) {
	const body = `{"app":{"id":"a1","slug":"orders","name":"Orders","owner_id":"u1",
	  "visibility":"private","framework":"go"},
	  "env_vars":[{"key":"DATABASE_URL","sensitive":true},{"key":"REGION","sensitive":false}]}`
	var env appEnvelope
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatal(err)
	}
	if env.App.Slug != "orders" || env.App.OwnerID != "u1" {
		t.Fatalf("the app did not land: %+v", env.App)
	}
	if len(env.EnvVars) != 2 {
		t.Fatalf("env names did not land: %+v", env.EnvVars)
	}
}

// A plain variable goes with its value; a sensitive one, whose value nobody
// can read, goes as a name the target's people fill in.
func TestEnvSeedCarriesPlainValuesAndSensitiveNames(t *testing.T) {
	if vars, sens := EnvSeedJSON(nil); vars != "" || sens != "" {
		t.Errorf("an app with no variables sent %q and %q; it should send nothing", vars, sens)
	}
	vars, sens := EnvSeedJSON([]EnvVar{
		{Key: "REGION", Value: ptr("eu-west-1")},
		{Key: "API_TOKEN", Sensitive: true},
	})
	var seed map[string]string
	var flags map[string]bool
	if err := json.Unmarshal([]byte(vars), &seed); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(sens), &flags)
	if seed["REGION"] != "eu-west-1" || seed["API_TOKEN"] != "" || len(seed) != 2 {
		t.Errorf("seed = %v", seed)
	}
	if !flags["API_TOKEN"] || flags["REGION"] {
		t.Errorf("sensitive flags = %v", flags)
	}
}

// The sync: added names come over, names the source dropped go, and a value
// set on the target is never overwritten — an empty one is filled in.
func TestEnvPlanSyncsNamesAndNeverOverwrites(t *testing.T) {
	src := []EnvVar{
		{Key: "KEPT", Value: ptr("source")},
		{Key: "EMPTY_THERE", Value: ptr("2048")},
		{Key: "NEW", Value: ptr("n")},
		{Key: "NEW_SECRET", Sensitive: true},
	}
	tgt := []EnvVar{
		{Key: "KEPT", Value: ptr("target's own")},
		{Key: "EMPTY_THERE", Value: ptr("")},
		{Key: "DROPPED", Value: ptr("x")},
		{Key: "TARGET_ONLY", Value: ptr("y")},
	}
	set, unset, added, filled := envPlan(src, tgt, []string{"KEPT", "EMPTY_THERE", "DROPPED"})
	if _, ok := set["KEPT"]; ok {
		t.Error("a value set on the target was overwritten")
	}
	if v := set["EMPTY_THERE"]; v.Value == nil || *v.Value != "2048" {
		t.Errorf("an empty value wasn't filled in: %+v", v)
	}
	if v := set["NEW"]; v.Value == nil || *v.Value != "n" {
		t.Errorf("a new plain variable didn't come with its value: %+v", v)
	}
	if v := set["NEW_SECRET"]; v.Sensitive == nil || !*v.Sensitive || v.Value == nil || *v.Value != "" {
		t.Errorf("a new sensitive variable wasn't added empty and sensitive: %+v", v)
	}
	if strings.Join(unset, ",") != "DROPPED" {
		t.Errorf("removed %v; only the name the source dropped should go, never one added on the target", unset)
	}
	if strings.Join(added, ",") != "NEW,NEW_SECRET" || strings.Join(filled, ",") != "EMPTY_THERE" {
		t.Errorf("added %v, filled %v", added, filled)
	}
}

// A target that tested red says so.
//
// The chip is driven by a *bool, and a template asking `{{if .LastTestOK}}`
// gets "is the pointer set", which is true for a failure as much as for a
// success. The row that exists to tell an administrator which of the two it
// was showed green for both.
func TestATargetThatFailedItsTestDoesNotReadAsReached(t *testing.T) {
	yes, no := true, false
	if (Target{}).Reached() {
		t.Error("a target that has never been tested reads as reached")
	}
	if (Target{LastTestOK: &no}).Reached() {
		t.Error("a target whose last test failed reads as reached")
	}
	if !(Target{LastTestOK: &yes}).Reached() {
		t.Error("a target whose last test passed does not read as reached")
	}
}

// A request may pin any successful release, and the platform scans only the one
// serving. Recording the serving release's verdict on a request for a different
// one would put another release's scan on the record as this one's.
func TestAVerdictIsOnlyEverAboutTheReleaseItNames(t *testing.T) {
	body := `{"mode":"warn","available":true,"has_data":true,"scanned":true,
	  "locked_by_policy":true,
	  "serving":{"deployment_id":"d46","counts":{"total":3,"malware":1},"direct":3},
	  "refused":{"deployment_id":"d47","commit_sha":"abc","reason":"malware"}}`
	var r DependencyReport
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	if !r.LockedByPolicy || r.Refused == nil || r.Refused.DeploymentID != "d47" {
		t.Fatalf("the policy's lock and refusal did not decode: %+v", r)
	}
	if !r.Describes("d46") || r.Describes("d45") {
		t.Error("Describes does not name exactly the serving release")
	}
	if w, _ := r.VerdictFor("d46"); w != "vulnerable" {
		t.Errorf("the serving release's own verdict is %q", w)
	}
	if w, why := r.VerdictFor("d45"); w != "" || !contains(why, "and this isn’t it") {
		t.Errorf("an older release borrowed the serving one's verdict: %q / %q", w, why)
	}
	var nilRep *DependencyReport
	if w, _ := nilRep.VerdictFor("d1"); w != "" || nilRep.Describes("d1") {
		t.Error("an absent report described a release")
	}
}

// The first push names its slug exactly. Without slug_exact the platform lands
// a taken slug on `<slug>-2`, and the approver's chosen name would quietly
// become a different app's while the ledger kept the one they chose.
func TestTheFirstPushStatesItsSlugExactly(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		got = r.MultipartForm.Value
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"app":{"id":"a1","slug":"orders"},"deployment":{"id":"d1"}}`))
	}))
	defer srv.Close()

	seedVars, seedSecret := EnvSeedJSON([]EnvVar{{Key: "GREETING", Value: ptr("")}, {Key: "API_TOKEN", Sensitive: true}})
	res, err := newPlatform(srv.URL, "toftd_x").CreateFromArchive(context.Background(),
		[]byte("PK"), "Orders", "orders", "g1", "authenticated",
		seedVars, seedSecret)
	if err != nil {
		t.Fatal(err)
	}
	if v := got["slug_exact"]; len(v) != 1 || v[0] != "true" {
		t.Errorf("slug_exact = %v, want true", v)
	}
	// A name marked sensitive on the source arrives sensitive, so the value the
	// target's administrator fills in is masked there too.
	if v := got["env_sensitive"]; len(v) != 1 || v[0] != `{"API_TOKEN":true}` {
		t.Errorf("env_sensitive = %v", v)
	}
	if res.AppSlug != "orders" || res.AppID != "a1" || res.DeploymentID != "d1" {
		t.Errorf("result = %+v", res)
	}
}

// What a push records is the app the target reports, so the link the next
// request follows names the app that exists.
func TestAnAcceptedPushRecordsTheSlugTheTargetReports(t *testing.T) {
	req := &Request{DestinationSlug: "orders"}
	same := acceptedFields(req, &UploadResult{AppID: "a1", AppSlug: "orders", DeploymentID: "d1"})
	if _, ok := same["destination_slug"]; ok {
		t.Error("an unchanged slug was rewritten")
	}
	moved := acceptedFields(req, &UploadResult{AppID: "a1", AppSlug: "orders-2", DeploymentID: "d1"})
	if moved["destination_slug"] != "orders-2" || req.DestinationSlug != "orders-2" {
		t.Errorf("the slug the target reported was not recorded: %v", moved)
	}
	if _, ok := acceptedFields(&Request{DestinationSlug: "x"}, &UploadResult{AppID: "a1"})["destination_slug"]; ok {
		t.Error("a version push, which reports no slug, cleared the destination")
	}
}

// Where a target serves its apps, from its own /api/v1/config: a separate apps
// origin when it has one (trytoft), its own address when it does not.
func TestAMigratedAppIsLinkedWhereTheTargetServesIt(t *testing.T) {
	for _, tc := range []struct{ base, appsBase, prefix, want string }{
		{"https://trytoft.dev", "https://apps.trytoft.dev", "/apps/", "https://apps.trytoft.dev/apps/"},
		{"http://127.0.0.1:8080", "", "/apps/", "http://127.0.0.1:8080/apps/"},
		{"https://toft.example.com", "https://apps.example.com/", "", "https://apps.example.com/apps/"},
		{"https://toft.example.com", "javascript:alert(1)", "/apps/", ""},
	} {
		if got := appsURLFrom(tc.base, tc.appsBase, tc.prefix); got != tc.want {
			t.Errorf("appsURLFrom(%q, %q, %q) = %q, want %q", tc.base, tc.appsBase, tc.prefix, got, tc.want)
		}
	}
	tg := &Target{AppsURL: "https://apps.trytoft.dev/apps/"}
	if got := tg.AppURL("mc-hello"); got != "https://apps.trytoft.dev/apps/mc-hello/" {
		t.Errorf("AppURL = %q", got)
	}
	if (&Target{}).AppURL("mc-hello") != "" || (&Target{AppsURL: "ftp://x/"}).AppURL("a") != "" {
		t.Error("a target with no usable apps address produced a link")
	}
}
