package main

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// scanning turns on "every request needs a security scan", puts Sam on the
// scanning team, and has everybody open the console once so their addresses
// are known — which is how a roster person is mailed.
func scanning(t *testing.T) *harness {
	hs := newHarness(t)
	hs.users["sam"] = Viewer{ID: "sam", Name: "Sam", Email: "sam@example.com"}
	ctx := context.Background()
	if err := hs.c.store.SetSetting(ctx, SettingScanRequired, "true"); err != nil {
		t.Fatal(err)
	}
	if err := hs.c.store.AddToRoster(ctx, rosterScanners, Reviewer{ID: "sc1", SubjectType: "user", SubjectID: "sam", SubjectName: "Sam"}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"ada", "grace", "linus", "sam"} {
		hs.do(who, RoleViewer, "GET", "/", nil)
	}
	hs.source.release("orders", "orders", "ada", orders)
	return hs
}

func (hs *harness) raiseToStage(extra url.Values) *Request {
	hs.t.Helper()
	form := url.Values{"app_id": {"orders"}, "deployment_id": {hs.source.deploys["orders"][0].ID},
		"target_id": {"t-stage"}, "reason": {"to stage"}}
	for k, v := range extra {
		form[k] = v
	}
	if w := hs.do("ada", RoleViewer, "POST", "/requests/new", form); w.Code != http.StatusSeeOther {
		hs.t.Fatalf("raising: %s", refusal(w))
	}
	hs.c.sends.Wait()
	return hs.newest()
}

func (hs *harness) attach(req *Request, who string) {
	hs.t.Helper()
	err := hs.c.store.AddAttachment(context.Background(), Attachment{ID: newID(), Scope: AttachRequest,
		RequestID: req.ID, SourceAppID: req.SourceAppID, Filename: "scan.pdf", ContentType: "application/octet-stream",
		SizeBytes: 4, UploadedByID: who, UploadedByName: who}, []byte("scan"), Event{Action: "attachment.added", RequestID: req.ID})
	if err != nil {
		hs.t.Fatal(err)
	}
}

func (hs *harness) mailTo(subject, addr string) bool {
	hs.c.sends.Wait()
	hs.mailMu.Lock()
	defer hs.mailMu.Unlock()
	for _, m := range hs.mails {
		if strings.HasPrefix(m, subject) && strings.Contains(m[strings.LastIndex(m, "\nTo: "):], addr) {
			return true
		}
	}
	return false
}

// The whole path: raised → the scanning team is told → reports attached and
// marked ready → the reviewers are told → approved → deployed.
func TestARequestWaitsForItsScanThenItsReview(t *testing.T) {
	hs := scanning(t)
	req := hs.raiseToStage(nil)
	if req.Status != StatusScanning {
		t.Fatalf("a new request is %s, want scanning", req.Status)
	}
	if !hs.mailTo("A migration needs a security scan", "sam@example.com") {
		t.Errorf("the scanning team was not told: %q", hs.mails)
	}
	if hs.mailTo("A migration is waiting for review", "grace@example.com") {
		t.Error("the reviewers were told before the scan")
	}

	// Nobody may approve what has not been scanned.
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+req.ID+"/approve", url.Values{"owner_group_id": {"g-stage"}}); w.Code < 400 {
		t.Fatalf("a request awaiting its scan was approved: %d", w.Code)
	}
	// Only the scanning team may answer for the scan.
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", nil); w.Code != http.StatusForbidden {
		t.Fatalf("a reviewer marked the scan ready: %d", w.Code)
	}

	// Sam lands on what is waiting for a scan, and the page offers both answers.
	if q := hs.do("sam", RoleViewer, "GET", "/", nil).Body.String(); !strings.Contains(q, "/requests/"+req.ID) || !strings.Contains(q, `aria-current="page">To scan`) {
		t.Error("the scanning team doesn't land on the request waiting for them")
	}
	page := hs.do("sam", RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String()
	if !strings.Contains(page, "Mark ready for review") || !strings.Contains(page, "Fail the scan") {
		t.Error("the request page doesn't offer the scanning team its two answers")
	}

	// Ready needs a report.
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", nil); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("marked ready with nothing attached: %d", w.Code)
	}
	hs.attach(req, "sam")
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", url.Values{"summary": {"Trivy and ZAP, nothing above medium"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("marking ready: %s", refusal(w))
	}
	got := hs.request(req.ID)
	if got.Status != StatusSubmitted || got.ScannedByName != "Sam" || got.ScannedAt == nil || got.ScanSummary == "" {
		t.Fatalf("after the scan: %+v", got)
	}
	for _, addr := range []string{"grace@example.com", "linus@example.com"} {
		if !hs.mailTo("A migration is waiting for review", addr) {
			t.Errorf("reviewer %s was not told", addr)
		}
	}
	if hs.mailTo("A migration is waiting for review", "ada@example.com") {
		t.Error("the requester was mailed as a reviewer")
	}
	if page := hs.do("grace", RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String(); !strings.Contains(page, "Trivy and ZAP") {
		t.Error("the reviewer doesn't see the scan summary")
	}

	hs.approve(req.ID, "grace", url.Values{"owner_group_id": {"g-stage"}})
	hs.tick()
	hs.tick()
	if got := hs.request(req.ID); got.Status != StatusDeployed {
		t.Fatalf("ended %s: %s", got.Status, got.Failure)
	}
}

// A failed scan ends the request, tells the requester why, and offers the
// newer release that would fix it.
func TestAFailedScanEndsTheRequest(t *testing.T) {
	hs := scanning(t)
	req := hs.raiseToStage(nil)
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/fail", nil); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("failed with no reason: %d", w.Code)
	}
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/fail", url.Values{"reason": {"CVE-2026-1234 in openssl"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("failing: %s", refusal(w))
	}
	got := hs.request(req.ID)
	if got.Status != StatusScanFailed || !Terminal(got.Status) || got.ScanSummary != "CVE-2026-1234 in openssl" {
		t.Fatalf("after failing: %+v", got)
	}
	if !hs.mailTo("Your migration failed its security scan", "ada@example.com") {
		t.Errorf("the requester was not told: %q", hs.mails)
	}
	page := hs.do("ada", RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String()
	if !strings.Contains(page, "CVE-2026-1234") || !strings.Contains(page, "Migrate a newer release") {
		t.Error("the failed request doesn't say why or offer a newer release")
	}
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", nil); w.Code != http.StatusForbidden {
		t.Fatalf("a failed scan was marked ready afterwards: %d", w.Code)
	}
}

// The requester may withdraw a request awaiting its scan.
func TestARequestAwaitingItsScanCanBeWithdrawn(t *testing.T) {
	hs := scanning(t)
	req := hs.raiseToStage(nil)
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+req.ID+"/withdraw", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("withdrawing: %s", refusal(w))
	}
	if got := hs.request(req.ID); got.Status != StatusWithdrawn {
		t.Fatalf("after withdrawing: %s", got.Status)
	}
}

// With review off the scan still holds the request, and marking it ready
// approves it — with the owning group the requester chose when raising it.
func TestReviewOffStillWaitsForTheScan(t *testing.T) {
	hs := scanning(t)
	_ = hs.c.store.SetSetting(context.Background(), SettingReviewOff, "true")
	req := hs.raiseToStage(url.Values{"owner_group_id": {"g-stage"}})
	if req.Status != StatusScanning {
		t.Fatalf("review off skipped the scan: %s", req.Status)
	}
	hs.attach(req, "ada")
	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("marking ready: %s", refusal(w))
	}
	if got := hs.request(req.ID); got.Status != StatusApproved && got.Status != StatusDeploying && got.Status != StatusDeployed {
		t.Fatalf("with review off, a scanned request is %s", got.Status)
	}
	if hs.mailTo("A migration is waiting for review", "grace@example.com") {
		t.Error("the reviewers were told about a request nobody needs to review")
	}
}

// Without the setting, nothing changes: a request goes straight to review,
// and now the reviewers are told it is there.
func TestWithoutScanningRequestsGoStraightToReview(t *testing.T) {
	hs := newHarness(t)
	for _, who := range []string{"ada", "grace"} {
		hs.do(who, RoleViewer, "GET", "/", nil)
	}
	hs.source.release("orders", "orders", "ada", orders)
	req := hs.raiseToStage(nil)
	if req.Status != StatusSubmitted {
		t.Fatalf("a new request is %s", req.Status)
	}
	if !hs.mailTo("A migration is waiting for review", "grace@example.com") {
		t.Errorf("the reviewers weren't told: %q", hs.mails)
	}
}

// The UI review's must-fixes, pinned: the scanning team can write the note it
// is shown; an upload while awaiting the scan reloads the page so "Mark ready"
// follows it; Remove is only drawn for whoever may remove; and the reports a
// scan was marked ready on can't be taken away afterwards.
func TestTheScanningTeamsPageDoesWhatItShows(t *testing.T) {
	hs := scanning(t)
	req := hs.raiseToStage(nil)

	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/note", url.Values{"note": {"scanning tonight"}}); w.Code != http.StatusOK {
		t.Fatalf("the scanning team's note was refused: %d %s", w.Code, w.Body.String())
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "trivy.txt")
	_, _ = fw.Write([]byte("no findings"))
	_ = mw.Close()
	r := httptest.NewRequest("POST", "/requests/"+req.ID+"/attachments", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("X-Toft-Role", roleBlob(RoleViewer))
	r.Header.Set("X-Toft-Act-For", "sam")
	w := httptest.NewRecorder()
	hs.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("an upload awaiting the scan: %d, HX-Refresh %q", w.Code, w.Header().Get("HX-Refresh"))
	}

	removeOffered := func(who string) bool {
		return strings.Contains(hs.do(who, RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String(), "/delete\"")
	}
	if !removeOffered("sam") || removeOffered("grace") {
		t.Error("Remove is drawn for someone other than the uploader")
	}

	if w := hs.do("sam", RoleViewer, "POST", "/requests/"+req.ID+"/scan/ready", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("marking ready: %s", refusal(w))
	}
	if removeOffered("sam") {
		t.Error("the scanner is offered to remove a report the scan was marked ready on")
	}
	atts, _ := hs.c.store.RequestAttachments(context.Background(), req.ID)
	if w := hs.do("sam", RoleViewer, "POST", "/attachments/"+atts[0].ID+"/delete", nil); w.Code != http.StatusConflict {
		t.Fatalf("a report was removed after the scan was marked ready: %d", w.Code)
	}
	if page := hs.do("grace", RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String(); !strings.Contains(page, "Marked ready without a summary") {
		t.Error("with no summary the reviewer sees nothing of the scan")
	}
}

// After a failed scan the picker shows the failed release and won't offer it,
// and a release another open request carries is named and not preselected.
func TestThePickerMarksFailedAndInFlightReleases(t *testing.T) {
	hs := scanning(t)
	failed := hs.raiseToStage(nil)
	hs.do("sam", RoleViewer, "POST", "/requests/"+failed.ID+"/scan/fail", url.Values{"reason": {"CVE"}})
	dep := failed.SourceDeploymentID

	form := hs.do("ada", RoleViewer, "GET", "/requests/new?next="+failed.ID+"&app=orders&target=t-stage&sent="+dep, nil).Body.String()
	if !strings.Contains(form, "A fixed release") || !strings.Contains(form, "failed=1") {
		t.Error("the form from a failed scan reads as a newer version of something migrated")
	}
	got := hs.do("ada", RoleViewer, "GET", "/releases?app_id=orders&sent="+dep+"&failed=1", nil).Body.String()
	if !strings.Contains(got, "Failed its scan") || !regexp.MustCompile(`value="`+dep+`" required\s+disabled`).MatchString(got) {
		t.Errorf("the failed release is offered again:\n%s", got)
	}

	hs.source.release("orders", "orders", "ada", []byte("PK release two"))
	open := hs.raiseToStage(nil)
	got = hs.do("ada", RoleViewer, "GET", "/releases?app_id=orders", nil).Body.String()
	if !strings.Contains(got, fmt.Sprintf("In #%d · Awaiting scan", open.Seq)) || strings.Contains(got, "checked") {
		t.Errorf("a release already in an open request is preselected or unmarked:\n%s", got)
	}
}
