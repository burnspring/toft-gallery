package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The staged-promotion flow end to end: Dev → Stage → Prod through the
// console's own routes and tick, against fake installs. See harness_test.go.

var orders = []byte("PK\x03\x04 orders release one")

func digestOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// stagedApp is a source app with one release, deployed to Stage through the
// console, with Stage recording a locked npm SBOM for it.
func stagedApp(t *testing.T) (*harness, *Request) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	hs.stage.nextSBOM = sbomFixture(lockedNPM, "node 22.1.0", "npm:a@1.0.0", "npm:b@2.0.0")
	up := hs.shipToStage("orders")
	return hs, up
}

// §7 test 1. **A promoted push never calls Archive.** The source has even
// pruned the release, which is the case the kept bundle exists for; Prod must
// receive the bytes Stage did, digest for digest.
func TestAPromotedPushNeverDownloadsAndShipsStagesBytes(t *testing.T) {
	hs, up := stagedApp(t)
	if up.BundleSHA256 != digestOf(orders) {
		t.Fatalf("Stage's push recorded %s for bytes whose digest is %s", up.BundleSHA256, digestOf(orders))
	}
	kept, _ := hs.c.store.BundleInfo(context.Background(), up.ID)
	if kept == nil || kept.SBOM == "" {
		t.Fatalf("Stage's push kept no bundle, or no SBOM with it: %+v", kept)
	}

	// Dev prunes the release.
	delete(hs.source.archives, up.SourceDeploymentID)
	hits := hs.source.archiveHits

	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("promoting: %s", refusal(w))
	}
	prom := hs.newest()
	if prom.PromotedFrom != up.ID || prom.SourceDeploymentID != up.SourceDeploymentID {
		t.Fatalf("the promotion did not copy its upstream: %+v", prom)
	}
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	if hs.source.archiveHits != hits {
		t.Fatalf("the promoted push downloaded from the source (%d archive reads)", hs.source.archiveHits-hits)
	}
	got := hs.request(prom.ID)
	if got.Status != StatusDeploying {
		t.Fatalf("the promotion is %s: %s", got.Status, got.Failure)
	}
	if len(hs.prod.received) != 1 || !bytes.Equal(hs.prod.received[0], orders) {
		t.Fatalf("Prod received something other than Stage's bytes")
	}
	if got.BundleSHA256 != up.BundleSHA256 {
		t.Errorf("Prod's request recorded %s; Stage sent %s", got.BundleSHA256, up.BundleSHA256)
	}
}

// §7 test 3. **Condition 3 is read live at the push.** Approved, then Stage is
// redeployed outside the console: the push fails and names what Stage serves.
func TestThePushRereadsWhatStageServes(t *testing.T) {
	hs, up := stagedApp(t)
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("promoting: %s", refusal(w))
	}
	prom := hs.newest()
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})

	other := hs.stage.build(up.TargetAppID, []byte("somebody else's bytes"))
	other.CommitSHA = "cafebabe1234"

	hs.tick()
	got := hs.request(prom.ID)
	if got.Status != StatusFailed {
		t.Fatalf("the promotion is %s after Stage moved under it", got.Status)
	}
	if !strings.Contains(got.Failure, "cafebabe") {
		t.Errorf("the failure does not name what Stage serves now: %q", got.Failure)
	}
	if len(hs.prod.received) != 0 {
		t.Error("bytes reached Prod anyway")
	}
}

// D3. A request naming Prod directly is refused; a promotion ignores a forged
// release and copies it from upstream.
func TestProdTakesOnlyPromotionsAndCopiesTheRelease(t *testing.T) {
	hs, up := stagedApp(t)
	newer := hs.source.release("orders", "orders", "ada", []byte("PK newer, never staged"))

	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {newer.ID}, "target_id": {"t-prod"}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Promote a deployed Stage request") {
		t.Fatalf("a direct request to Prod: %s", refusal(w))
	}

	w = hs.promote(up.ID, url.Values{"deployment_id": {newer.ID}, "app_id": {"something-else"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("promoting: %s", refusal(w))
	}
	prom := hs.newest()
	if prom.SourceDeploymentID != up.SourceDeploymentID || prom.SourceAppID != "orders" {
		t.Errorf("the form's release was used: %s, want %s", prom.SourceDeploymentID, up.SourceDeploymentID)
	}
	checks, _ := hs.c.store.Checks(context.Background(), prom.ID)
	if c := CheckOf(checks, CheckDependencies); c == nil || !strings.HasPrefix(c.Summary, "On Stage") {
		t.Errorf("the dependency verdict was not read from Stage: %+v", c)
	}

	// The requester is not the Prod reviewer.
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+prom.ID+"/approve", url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("the requester approved their own promotion: %d", w.Code)
	}
}

// D4 condition 2 at raise: an older Stage request is not promotable once a
// newer one has deployed.
func TestOnlyTheNewestStageReleasePromotes(t *testing.T) {
	hs, first := stagedApp(t)
	hs.source.release("orders", "orders", "ada", []byte("PK release two"))
	hs.shipToStage("orders")
	w := hs.promote(first.ID, nil)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "newer release") {
		t.Fatalf("promoting the older Stage request: %s", refusal(w))
	}
}

// D6. A Stage push whose bundle cannot be kept fails before the hand-off.
func TestAFailedBundleWriteFailsTheStagePushBeforeTheHandOff(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	if _, err := hs.c.store.pool.Exec(context.Background(),
		`ALTER TABLE mc_bundles ADD CONSTRAINT refuse_all CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	req := hs.newest()
	hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
	hs.tick()
	got := hs.request(req.ID)
	if got.Status != StatusFailed || !strings.Contains(got.Failure, "keep a copy of the release") {
		t.Fatalf("the Stage push is %s: %q", got.Status, got.Failure)
	}
	if len(hs.stage.received) != 0 {
		t.Error("the bytes were handed to Stage although they could not be kept")
	}
}

// A target nothing requires keeps nothing.
func TestAnUngatedTargetKeepsNoBundle(t *testing.T) {
	hs := newHarness(t)
	ctx := context.Background()
	hs.prodRow.RequiresTargetID = ""
	hs.saveTarget(ctx, hs.prodRow)
	hs.source.release("orders", "orders", "ada", orders)
	up := hs.shipToStage("orders")
	if b, _ := hs.c.store.BundleInfo(ctx, up.ID); b != nil {
		t.Error("a push to a target nothing requires kept its bundle")
	}
}

// D8. The prune keeps the in-flight and the newest deployed bundle per pair,
// removes the rest, and keeps an upstream bundle a promotion in flight reads.
func TestPruneKeepsOnlyWhatCouldStillBePromoted(t *testing.T) {
	hs, first := stagedApp(t)
	ctx := context.Background()
	hs.source.release("orders", "orders", "ada", []byte("PK release two"))
	second := hs.shipToStage("orders")

	// A third, approved and not yet pushed, with a bundle of its own as a
	// tick that died after keeping it would leave.
	hs.source.release("orders", "orders", "ada", []byte("PK release three"))
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	third := hs.newest()
	hs.approve(third.ID, "grace", nil)
	_ = hs.c.store.PutBundle(ctx, third.ID, "x", []byte("x"))

	if _, err := hs.c.store.PruneBundles(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{first.ID: false, second.ID: true, third.ID: true} {
		b, _ := hs.c.store.BundleInfo(ctx, id)
		if (b != nil) != want {
			t.Errorf("bundle %s kept=%v, want %v", id, b != nil, want)
		}
	}

	// Prod's state does not decide anything: the newest Stage bundle survives
	// a deployed promotion of it, because a failed Prod build raised again
	// needs the same bytes.
	_, _ = hs.c.store.pool.Exec(ctx, `UPDATE mc_requests SET status='cancelled' WHERE id=$1`, third.ID)
	if w := hs.promote(second.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	hs.tick()
	if got := hs.request(prom.ID); got.Status != StatusDeployed {
		t.Fatalf("the promotion ended %s: %s", got.Status, got.Failure)
	}
	if b, _ := hs.c.store.BundleInfo(ctx, second.ID); b == nil {
		t.Error("the newest Stage bundle was pruned once Prod deployed")
	}
}

// D12 and D13: parity is recorded after the promotion deploys; a difference
// holds the next promotion until a reviewer who did not raise it acknowledges.
func TestADifferenceHoldsTheNextPromotionUntilAcknowledged(t *testing.T) {
	hs, up := stagedApp(t)
	hs.prod.nextSBOM = sbomFixture(lockedNPM, "node 22.1.0", "npm:a@1.0.1", "npm:b@2.0.0")
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	hs.tick()
	checks, _ := hs.c.store.Checks(context.Background(), prom.ID)
	parity := CheckOf(checks, CheckParity)
	if parity == nil || parity.Status != CheckDiffers || !strings.Contains(parity.Report, "changed npm:a 1.0.0 → 1.0.1") {
		t.Fatalf("parity: %+v", parity)
	}
	mailed := false
	for _, m := range hs.mails {
		mailed = mailed || strings.Contains(m, "built different packages")
	}
	if !mailed {
		t.Error("the administrators were not told about the difference")
	}

	// A new release through Stage cannot go to Prod while the difference stands.
	hs.source.release("orders", "orders", "ada", []byte("PK release two"))
	next := hs.shipToStage("orders")
	if w := hs.promote(next.ID, nil); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "acknowledge") {
		t.Fatalf("the hold did not hold: %s", refusal(w))
	}

	path := "/requests/" + prom.ID + "/checks/" + parity.ID + "/acknowledge"
	if w := hs.do("ada", RoleViewer, "POST", path, url.Values{"reason": {"mine"}}); w.Code != http.StatusForbidden {
		t.Errorf("the requester, not a reviewer, acknowledged: %d", w.Code)
	}
	if err := hs.c.store.AddReviewer(context.Background(), Reviewer{ID: "rv3", SubjectType: "user", SubjectID: "ada", SubjectName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	if w := hs.do("ada", RoleViewer, "POST", path, url.Values{"reason": {"mine"}}); w.Code != http.StatusForbidden {
		t.Errorf("a reviewer acknowledged a difference on their own promotion: %d", w.Code)
	}
	deps := CheckOf(checks, CheckDependencies)
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+prom.ID+"/checks/"+deps.ID+"/acknowledge",
		url.Values{"reason": {"x"}}); w.Code != http.StatusConflict {
		t.Errorf("acknowledging a dependencies check: %d", w.Code)
	}
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+prom.ID+"/checks/"+parity.ID+"/waive",
		url.Values{"reason": {"x"}}); w.Code != http.StatusConflict {
		t.Errorf("waiving a parity check: %d", w.Code)
	}
	if w := hs.do("grace", RoleViewer, "POST", path, url.Values{"reason": {"a patch bump, read the changelog"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("acknowledging: %s", refusal(w))
	}
	if w := hs.do("linus", RoleViewer, "POST", path, url.Values{"reason": {"again"}}); w.Code != http.StatusConflict {
		t.Errorf("acknowledging twice: %d", w.Code)
	}
	if w := hs.promote(next.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("the hold did not lift: %s", refusal(w))
	}
}

// D11. On a target requiring locked dependencies, a failing check blocks
// approval until a reviewer who did not raise it waives it.
func TestAnUnlockedReleaseWaitsForAWaiver(t *testing.T) {
	hs := newHarness(t)
	ctx := context.Background()
	hs.prodRow.RequiresLockfile = true
	hs.saveTarget(ctx, hs.prodRow)
	hs.source.release("orders", "orders", "ada", orders)
	hs.stage.nextSBOM = sbomFixture(unlockedPy, "python 3.12.4", "PyPI:flask@3.0.0")
	up := hs.shipToStage("orders")
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	checks, _ := hs.c.store.Checks(ctx, prom.ID)
	lock := CheckOf(checks, CheckLockfile)
	if lock == nil || lock.Status != CheckFail {
		t.Fatalf("lockfile check: %+v", lock)
	}
	w := hs.do("grace", RoleViewer, "POST", "/requests/"+prom.ID+"/approve", url.Values{"owner_group_id": {"g-prod"}})
	if w.Code != http.StatusConflict {
		t.Fatalf("approval with a failing lockfile check: %s", refusal(w))
	}
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+prom.ID+"/checks/"+lock.ID+"/waive", url.Values{}); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a waiver with no reason: %d", w.Code)
	}
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+prom.ID+"/checks/"+lock.ID+"/waive",
		url.Values{"reason": {"Python, until the platform reads hashes"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("waiving: %s", refusal(w))
	}
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	if got := hs.request(prom.ID); got.Status != StatusDeploying {
		t.Fatalf("the waived promotion is %s: %s", got.Status, got.Failure)
	}
}

// D2. Stage cannot be removed while Prod requires it, and the refusal says so.
func TestARequiredTargetCannotBeRemoved(t *testing.T) {
	hs := newHarness(t)
	w := hs.do("ada", RoleEditor, "POST", "/targets/t-stage/delete", url.Values{})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Prod requires this target") {
		t.Fatalf("removing Stage: %s", refusal(w))
	}
}

// D5. Send newest on a gated target sends what Stage has, not the source's newest.
func TestSendNewestOnAGatedTargetSendsStagesRelease(t *testing.T) {
	hs, up := stagedApp(t)
	ctx := context.Background()
	hs.prodRow.FastTrack = true
	hs.saveTarget(ctx, hs.prodRow)
	// A first promotion makes the link the fast-track needs.
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	first := hs.newest()
	hs.approve(first.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	hs.tick()
	link, _ := hs.c.store.FindLink(ctx, "t-prod", "orders")
	if link == nil {
		t.Fatal("no link after the first promotion")
	}

	staged := hs.shipToStage("orders") // the same release, sent again
	hs.source.release("orders", "orders", "ada", []byte("PK newest on dev, never staged"))

	w := hs.do("grace", RoleViewer, "POST", "/links/"+link.ID+"/send", url.Values{"reason": {"hotfix"}, "confirm": {"Prod"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("send newest: %s", refusal(w))
	}
	sent := hs.newest()
	if sent.PromotedFrom != staged.ID || sent.SourceDeploymentID != staged.SourceDeploymentID {
		t.Errorf("send newest sent %s (from %q), want Stage's %s", sent.SourceDeploymentID, sent.PromotedFrom, staged.SourceDeploymentID)
	}
}

// The pages a promotion adds render with every check status, so a wrong field
// cannot abort a request page mid-tag.
func TestPromotionPagesRender(t *testing.T) {
	hs, up := stagedApp(t)
	for _, path := range []string{"/requests/" + up.ID, "/requests/new?promote=" + up.ID, "/targets", "/apps/orders"} {
		w := hs.do("grace", RoleEditor, "GET", path, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %s", path, refusal(w))
		}
		if strings.Contains(w.Body.String(), "<no value>") {
			t.Errorf("%s rendered <no value>", path)
		}
	}
	w := hs.do("ada", RoleViewer, "GET", "/requests/"+up.ID, nil)
	if !strings.Contains(w.Body.String(), "Promote to Prod") {
		t.Error("a deployed Stage request does not offer the promotion")
	}
	w = hs.do("ada", RoleEditor, "GET", "/targets", nil)
	if !strings.Contains(w.Body.String(), "Stage → Prod") {
		t.Error("the Targets page does not show the chain")
	}
}

// A failed build on the target is recorded with the tail of its log, read from
// /logs: the platform's deployment reads carry no build_log, and a failure
// with no reason was what the first run of the staged plan recorded.
func TestAFailedBuildRecordsItsLog(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	hs.stage.failNext = "==> Installing\nERROR: app did not become ready"
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"}})
	if w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	req := hs.newest()
	hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
	hs.tick()
	hs.tick()
	got := hs.request(req.ID)
	if got.Status != StatusFailed || !strings.Contains(got.Failure, "did not become ready") {
		t.Fatalf("the failed build recorded %s: %q", got.Status, got.Failure)
	}
}

// A target that names an owning group owns every app created on it: the
// approver is not asked, and a group posted anyway does not replace it.
func TestAPromotionIsOwnedByTheTargetsGroup(t *testing.T) {
	hs, up := stagedApp(t)
	ctx := context.Background()
	hs.prodRow.DefaultOwnerGroupID, hs.prodRow.DefaultOwnerGroupName = "g-prod", "prod owners"
	hs.saveTarget(ctx, hs.prodRow)
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	hs.prod.groups = append(hs.prod.groups, Group{ID: "g-other", Name: "someone else", Members: 1})
	if page := hs.do("grace", RoleViewer, "GET", "/requests/"+prom.ID, nil).Body.String(); strings.Contains(page, `name="owner_group_id"`) ||
		!strings.Contains(page, "prod owners") {
		t.Error("the approver was offered a group although Prod fixes it")
	}
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-other"}})
	hs.tick()
	got := hs.request(prom.ID)
	if got.OwnerGroupID != "g-prod" || got.Status != StatusDeploying {
		t.Fatalf("the promotion is %s, owned by %q", got.Status, got.OwnerGroupID)
	}
	if a := hs.prod.apps[got.TargetAppID]; a == nil || a.OwnerGroupID != "g-prod" {
		t.Errorf("the app on Prod is not owned by Prod's group: %+v", a)
	}
}

// A target may be this same install: the console's read key pulls the release
// and its deploy key pushes it back under a name of its own, so the app is
// tried out before a second install exists.
func TestATargetCanBeThisSameInstall(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	hs.saveTarget(context.Background(), &Target{ID: "t-self", Kind: TargetKindTarget, Label: "Test",
		BaseURL: hs.source.srv.URL})

	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID},
		"target_id": {"t-self"}, "reason": {"try it here"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	req := hs.newest()
	if req.DestinationSlug != "orders-test" {
		t.Fatalf("a same-install migration defaulted to %q, which collides with the source app", req.DestinationSlug)
	}
	hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-dev"}})
	hs.tick()
	hs.tick()
	if got := hs.request(req.ID); got.Status != StatusDeployed {
		t.Fatalf("the same-install migration ended %s: %s", got.Status, got.Failure)
	}
	if len(hs.source.received) != 1 || !bytes.Equal(hs.source.received[0], orders) {
		t.Fatalf("the install did not receive the release back")
	}
}

// The reviewer picker offers whoever has opened the console, and adds them by
// the name the platform gave rather than by anything the form says.
func TestTheReviewerPickerOffersWhoeverOpenedTheConsole(t *testing.T) {
	hs := newHarness(t)
	hs.users["mary"] = Viewer{ID: "mary", Name: "Mary", Email: "mary@example.com"}
	hs.do("mary", RoleViewer, "GET", "/", nil)

	page := hs.do("ada", RoleOwner, "GET", "/reviewers", nil).Body.String()
	if !strings.Contains(page, `value="user:mary"`) {
		t.Fatalf("somebody who opened the console is not offered as a reviewer")
	}
	if w := hs.do("ada", RoleOwner, "POST", "/reviewers", url.Values{"who": {"user:mary"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("adding a picked reviewer: %s", refusal(w))
	}
	roster, _ := hs.c.store.ListReviewers(context.Background())
	for _, rv := range roster {
		if rv.SubjectID == "mary" {
			if rv.SubjectType != "user" || rv.SubjectName != "Mary" {
				t.Fatalf("added as %s %q", rv.SubjectType, rv.SubjectName)
			}
			return
		}
	}
	t.Fatal("the picked reviewer is not on the roster")
}

// A Toft account with no display name is shown by its email, and a request it
// raised under its bare id is repaired the next time it is seen.
func TestAPersonWithNoNameIsShownByEmail(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "nameless", orders)
	hs.users["nameless"] = Viewer{ID: "nameless", Email: "nameless@example.com"}
	w := hs.do("nameless", RoleViewer, "POST", "/requests/new", url.Values{
		"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID},
		"target_id": {"t-stage"}, "reason": {"r"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	if got := hs.newest().RequesterName; got != "nameless@example.com" {
		t.Fatalf("the requester is recorded as %q", got)
	}
	// A row from before the fallback, recorded under the id.
	ctx := context.Background()
	if _, err := hs.c.store.pool.Exec(ctx, `UPDATE mc_requests SET requester_name = requester_id`); err != nil {
		t.Fatal(err)
	}
	if err := hs.c.store.SeePerson(ctx, Person{ID: "nameless", Email: "nameless@example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := hs.newest().RequesterName; got != "nameless@example.com" {
		t.Fatalf("the id placeholder was not repaired: %q", got)
	}
}

// Review is a setting. Off, a request is approved as it is raised, in the
// requester's name, and sent; anything a person still has to decide — here the
// owning group of a first migration — leaves it awaiting review, saying why.
// On, the default, nothing changes.
func TestReviewCanBeTurnedOffInSettings(t *testing.T) {
	ctx := context.Background()
	raise := func(hs *harness, extra url.Values) *Request {
		form := url.Values{"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID},
			"target_id": {"t-stage"}, "reason": {"r"}}
		for k, v := range extra {
			form[k] = v
		}
		if w := hs.do("ada", RoleViewer, "POST", "/requests/new", form); w.Code != http.StatusSeeOther {
			t.Fatalf("raising: %s", refusal(w))
		}
		return hs.newest()
	}

	// On by default: the request waits.
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	if got := raise(hs, nil); got.Status != StatusSubmitted {
		t.Fatalf("with review on by default the request is %s", got.Status)
	}

	// Turned off on the Settings page: approved and sent.
	hs = newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	if w := hs.do("ada", RoleOwner, "POST", "/settings", url.Values{"review_shown": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("saving settings: %d %s", w.Code, refusal(w))
	}
	if !hs.c.reviewOff(ctx) {
		t.Fatal("unticking the box did not turn review off")
	}
	form := hs.do("ada", RoleViewer, "GET", "/target-info?target_id=t-stage&app_id=orders", nil).Body.String()
	if !strings.Contains(form, `name="owner_group_id"`) {
		t.Fatal("with review off, a first migration's form doesn't ask for the owning group")
	}
	req := raise(hs, url.Values{"owner_group_id": {"g-stage"}})
	if req.Status != StatusApproved || req.DecidedByID != "ada" || req.OwnerGroupID != "g-stage" {
		t.Fatalf("with review off the request is %s, decided by %q, owned by %q", req.Status, req.DecidedByID, req.OwnerGroupID)
	}
	hs.tick()
	hs.tick()
	if got := hs.request(req.ID); got.Status != StatusDeployed {
		t.Fatalf("the unreviewed migration ended %s: %s", got.Status, got.Failure)
	}

	// Off, but nobody chose a group: it waits, and the history says why.
	hs.source.release("orders2", "orders2", "ada", orders)
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{"app_id": {"orders2"},
		"deployment_id": {hs.source.deploys["orders2"][0].ID}, "target_id": {"t-stage"}, "reason": {"r"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	waiting := hs.newest()
	if waiting.Status != StatusSubmitted {
		t.Fatalf("a request with no owning group was %s", waiting.Status)
	}
	evs, _ := hs.c.store.RequestEvents(ctx, waiting.ID)
	said := false
	for _, e := range evs {
		said = said || (e.Action == "review.needed" && strings.Contains(e.Detail, "owning group"))
	}
	if !said {
		t.Error("the history doesn't say why the request waits for a reviewer")
	}

	// Ticked again: review is back on.
	hs.do("ada", RoleOwner, "POST", "/settings", url.Values{"review_shown": {"1"}, "require_review": {"on"}})
	if hs.c.reviewOff(ctx) {
		t.Error("ticking the box did not turn review back on")
	}
}

// The name an app gets on the target is shown on the request form, filled
// with what it will actually be, and whatever the requester types is used.
func TestTheNameOnTheTargetIsShownAndEditable(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	body := hs.do("ada", RoleViewer, "GET", "/target-info?target_id=t-stage&app_id=orders", nil).Body.String()
	if !strings.Contains(body, `name="destination_slug"`) || !strings.Contains(body, `value="orders"`) {
		t.Fatalf("the form doesn't show the name the app will have:\n%s", body)
	}
	if !strings.Contains(hs.do("ada", RoleViewer, "GET", "/target-info?target_id=t-stage&app_id=orders&slug=orders-v2", nil).Body.String(), `value="orders-v2"`) {
		t.Error("a prefilled name isn't kept")
	}
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{"app_id": {"orders"},
		"deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"},
		"reason": {"r"}, "destination_slug": {"Orders Staging"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	if got := hs.newest().DestinationSlug; got != "orders-staging" {
		t.Fatalf("the typed name became %q", got)
	}
}

// An editor can take a reviewer off the roster, and they can no longer approve.
func TestAReviewerCanBeRemoved(t *testing.T) {
	hs := newHarness(t)
	ctx := context.Background()
	roster, _ := hs.c.store.ListReviewers(ctx)
	if len(roster) == 0 {
		t.Skip("the harness starts with no reviewer")
	}
	before := len(roster)
	if w := hs.do("ada", RoleViewer, "POST", "/reviewers/"+roster[0].ID+"/delete", nil); w.Code == http.StatusSeeOther {
		t.Fatal("a viewer removed a reviewer")
	}
	if w := hs.do("ada", RoleOwner, "POST", "/reviewers/"+roster[0].ID+"/delete", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("removing: %d %s", w.Code, refusal(w))
	}
	after, _ := hs.c.store.ListReviewers(ctx)
	if len(after) != before-1 {
		t.Fatalf("the roster went from %d to %d", before, len(after))
	}
}

// The app's display name on the target is chosen beside its slug: sent when
// the app is created there, and sent again — renaming it — on a later request.
func TestTheAppNameOnTheTargetIsChosenAndCarried(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	body := hs.do("ada", RoleViewer, "GET", "/target-info?target_id=t-stage&app_id=orders", nil).Body.String()
	if !strings.Contains(body, `name="destination_name"`) {
		t.Fatal("the form doesn't offer the app name")
	}
	raise := func(name string) *Request {
		w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{"app_id": {"orders"},
			"deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"},
			"reason": {"r"}, "destination_name": {name}, "owner_group_id": {"g-stage"}})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("raising: %s", refusal(w))
		}
		req := hs.newest()
		hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
		hs.tick()
		hs.tick()
		return hs.request(req.ID)
	}
	first := raise("Orders (staging)")
	if first.Status != StatusDeployed {
		t.Fatalf("the first migration ended %s: %s", first.Status, first.Failure)
	}
	if a := hs.stage.apps[first.TargetAppID]; a == nil || a.Name != "Orders (staging)" {
		t.Fatalf("the app was created as %+v", a)
	}
	if got := hs.do("ada", RoleViewer, "GET", "/target-info?target_id=t-stage&app_id=orders", nil).Body.String(); !strings.Contains(got, `value="Orders (staging)"`) {
		t.Error("a later request doesn't start from the name the app has there")
	}
	hs.source.release("orders", "orders", "ada", orders)
	second := raise("Orders — staging")
	if second.Status != StatusDeployed {
		t.Fatalf("the second migration ended %s: %s", second.Status, second.Failure)
	}
	if a := hs.stage.apps[first.TargetAppID]; a == nil || a.Name != "Orders — staging" {
		t.Fatalf("a later request didn't rename the app: %+v", a)
	}
}

// A run that sent something stays to follow the build, so the request reads
// Deployed when the target is done rather than at the next scheduled run.
func TestARunFollowsWhatItSent(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{"app_id": {"orders"},
		"deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"}, "reason": {"r"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("raising: %s", refusal(w))
	}
	req := hs.newest()
	hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
	ctx := context.Background()
	hs.c.runTick(ctx, "the test")
	if got := hs.request(req.ID); got.Status != StatusDeploying {
		t.Fatalf("after the push the request is %s", got.Status)
	}
	settled, _, _ := hs.c.follow(ctx, "the test", time.Now().Add(2*time.Second), 50*time.Millisecond)
	hs.c.sends.Wait()
	if got := hs.request(req.ID); got.Status != StatusDeployed || settled != 1 {
		t.Fatalf("following, the request ended %s with %d settled", got.Status, settled)
	}
	// Nothing in flight: it returns at once.
	start := time.Now()
	hs.c.follow(ctx, "the test", time.Now().Add(time.Minute), time.Second)
	if time.Since(start) > 500*time.Millisecond {
		t.Error("follow waited with nothing in flight")
	}
}

// Migrating syncs the environment: created with the source's plain values,
// and on a later migration a new name is added, a dropped one removed, an
// empty one filled in, and a value set on the target is kept.
func TestMigratingSyncsTheEnvironment(t *testing.T) {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	hs.source.mu.Lock()
	hs.source.setEnv("orders", "MAX_TOKENS", "2048", false)
	hs.source.setEnv("orders", "REGION", "eu", false)
	hs.source.setEnv("orders", "OLD", "x", false)
	hs.source.setEnv("orders", "API_KEY", "secret", true)
	hs.source.mu.Unlock()
	migrate := func() *Request {
		w := hs.do("ada", RoleViewer, "POST", "/requests/new", url.Values{"app_id": {"orders"},
			"deployment_id": {hs.source.deploys["orders"][0].ID}, "target_id": {"t-stage"}, "reason": {"r"}})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("raising: %s", refusal(w))
		}
		req := hs.newest()
		hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
		hs.tick()
		hs.tick()
		got := hs.request(req.ID)
		if got.Status != StatusDeployed {
			t.Fatalf("the migration ended %s: %s", got.Status, got.Failure)
		}
		return got
	}
	env := func(appID string) map[string]EnvVar {
		hs.stage.mu.Lock()
		defer hs.stage.mu.Unlock()
		out := map[string]EnvVar{}
		for _, v := range hs.stage.env[appID] {
			out[v.Key] = v
		}
		return out
	}
	val := func(v EnvVar) string {
		if v.Value == nil {
			return "<none>"
		}
		return *v.Value
	}

	first := migrate()
	got := env(first.TargetAppID)
	if val(got["MAX_TOKENS"]) != "2048" || val(got["REGION"]) != "eu" {
		t.Fatalf("plain values didn't come over: %+v", got)
	}
	if k := got["API_KEY"]; !k.Sensitive || !k.Unset {
		t.Fatalf("the sensitive variable should arrive as a name with no value: %+v", k)
	}

	// On the target: a value changed, one emptied, one added there only.
	hs.stage.mu.Lock()
	hs.stage.setEnv(first.TargetAppID, "REGION", "us", false)
	hs.stage.setEnv(first.TargetAppID, "MAX_TOKENS", "", false)
	hs.stage.setEnv(first.TargetAppID, "TARGET_ONLY", "t", false)
	hs.stage.mu.Unlock()
	// On the source: one added, one deleted.
	hs.source.mu.Lock()
	hs.source.setEnv("orders", "NEW", "n", false)
	kept := hs.source.env["orders"][:0]
	for _, v := range hs.source.env["orders"] {
		if v.Key != "OLD" {
			kept = append(kept, v)
		}
	}
	hs.source.env["orders"] = kept
	hs.source.mu.Unlock()
	hs.source.release("orders", "orders", "ada", orders)

	second := migrate()
	got = env(second.TargetAppID)
	switch {
	case val(got["REGION"]) != "us":
		t.Errorf("the target's own value was overwritten: %q", val(got["REGION"]))
	case val(got["MAX_TOKENS"]) != "2048":
		t.Errorf("an empty value wasn't filled in: %q", val(got["MAX_TOKENS"]))
	case val(got["NEW"]) != "n":
		t.Errorf("a variable added on the source didn't come over: %+v", got["NEW"])
	case got["OLD"].Key != "":
		t.Errorf("a variable deleted on the source is still on the target")
	case val(got["TARGET_ONLY"]) != "t":
		t.Errorf("a variable added on the target only was removed")
	}
	evs, _ := hs.c.store.RequestEvents(context.Background(), second.ID)
	said := false
	for _, e := range evs {
		said = said || (e.Action == "env.synced" && strings.Contains(e.Detail, "removed OLD"))
	}
	if !said {
		t.Error("the history doesn't say what the sync changed")
	}
}

// "Migrate a newer release" on a deployed request: the next version of the
// same app, prefilled with the app and the target and never the release. A
// promotion's newer release starts where its chain began, because Prod takes
// nothing directly; the release already sent is marked and not preselected.
func TestADeployedRequestOffersANewerRelease(t *testing.T) {
	hs, up := stagedApp(t)
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	hs.approve(prom.ID, "grace", url.Values{"owner_group_id": {"g-prod"}})
	hs.tick()
	hs.tick()
	if got := hs.request(prom.ID); got.Status != StatusDeployed {
		t.Fatalf("the promotion ended %s: %s", got.Status, got.Failure)
	}

	for _, rq := range []*Request{up, prom} {
		page := hs.do("ada", RoleViewer, "GET", "/requests/"+rq.ID, nil).Body.String()
		for _, want := range []string{"Migrate a newer release", "next=" + rq.ID, "app=orders",
			"target=t-stage", "sent=" + up.SourceDeploymentID} {
			if !strings.Contains(page, want) {
				t.Errorf("request %d offers no newer release to Stage (%q missing)", rq.Seq, want)
			}
		}
		if strings.Contains(page, "target=t-prod&amp;sent") {
			t.Errorf("request %d offers a newer release straight to Prod, which takes nothing directly", rq.Seq)
		}
	}
	if page := hs.do("ada", RoleViewer, "GET", "/requests/"+prom.ID, nil).Body.String(); !strings.Contains(page, "goes to Stage first") {
		t.Error("the promotion's offer doesn't say a newer release starts at Stage")
	}

	form := hs.do("ada", RoleViewer, "GET", "/requests/new?next="+prom.ID+"&app=orders&target=t-stage&sent="+up.SourceDeploymentID, nil).Body.String()
	if !strings.Contains(form, "A newer release of a migrated app") || !strings.Contains(form, "sent="+up.SourceDeploymentID) {
		t.Error("the form doesn't say where it came from, or drops the release already sent")
	}

	picker := func() string {
		return hs.do("ada", RoleViewer, "GET", "/releases?app_id=orders&sent="+up.SourceDeploymentID, nil).Body.String()
	}
	if got := picker(); !strings.Contains(got, "Nothing newer yet") || strings.Contains(got, "checked") {
		t.Error("with nothing newer deployed the picker preselects the release already sent, or says nothing")
	}
	hs.source.release("orders", "orders", "ada", []byte("PK release two"))
	got := picker()
	if strings.Contains(got, "Nothing newer yet") || !strings.Contains(got, "Earlier request") {
		t.Fatalf("a newer release is on the list but the picker doesn't tell them apart: %s", got)
	}
	newest := hs.source.deploys["orders"][0].ID
	if !regexp.MustCompile(`value="` + newest + `" required\s+checked`).MatchString(got) {
		t.Error("the newer release serving now isn't preselected")
	}
}
