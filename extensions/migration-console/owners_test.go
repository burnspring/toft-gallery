package main

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// owned starts a harness where Ada owns orders, Grace is in its owning group,
// and everybody has opened the console once — which is how they become
// people an owner can be picked from.
func owned(t *testing.T) *harness {
	hs := newHarness(t)
	hs.source.release("orders", "orders", "ada", orders)
	hs.source.mu.Lock()
	hs.source.apps["orders"].OwnerGroupID = "g-ops"
	hs.source.mu.Unlock()
	g := hs.users["grace"]
	g.Groups = append(g.Groups, struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}{"g-ops", "Ops"})
	hs.users["grace"] = g
	for _, who := range []string{"ada", "grace", "linus"} {
		hs.do(who, RoleViewer, "GET", "/", nil)
	}
	return hs
}

// An owner is picked from the list, never an id typed in; the app's owners are
// offered first; an owner may do what the requester may, gets the
// requester's mail, and may be added on a finished request too.
func TestOwnersComeFromTheListAndShareTheRequestersPowers(t *testing.T) {
	hs := owned(t)
	req := hs.raiseToStage(nil)

	page := hs.do("ada", RoleViewer, "GET", "/requests/"+req.ID, nil).Body.String()
	og := strings.Index(page, `label="Owners of Orders"`)
	if og < 0 || strings.Index(page, `value="grace"`) < og || strings.Index(page, `value="grace"`) > strings.Index(page, `value="linus"`) {
		t.Error("the app's owning group isn't offered first")
	}

	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+req.ID+"/viewers", url.Values{"user_id": {"somebody-typed"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an id nobody has seen was accepted: %d", w.Code)
	}
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+req.ID+"/viewers", url.Values{"user_id": {"linus"}}); w.Code != http.StatusOK {
		t.Fatalf("adding Linus: %d %s", w.Code, w.Body.String())
	}
	if !hs.mailTo("You’re an owner of a migration request", "linus@example.com") {
		t.Error("the new owner wasn't told")
	}
	vs, _ := hs.c.store.ListRequestViewers(context.Background(), req.ID)
	if len(vs) != 1 || vs[0].UserName != "Linus" || vs[0].UserEmail != "linus@example.com" {
		t.Fatalf("the owner's name and address aren't the console's: %+v", vs)
	}

	// Linus, as an owner, adds Grace — and Grace's rejection reaches him.
	if w := hs.do("linus", RoleViewer, "POST", "/requests/"+req.ID+"/viewers", url.Values{"user_id": {"grace"}}); w.Code != http.StatusOK {
		t.Fatalf("an owner adding an owner: %d", w.Code)
	}
	// Grace reviews as well; being an owner doesn't make her the requester.
	if w := hs.do("grace", RoleViewer, "POST", "/requests/"+req.ID+"/reject", url.Values{"reason": {"not this week"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("rejecting: %s", refusal(w))
	}
	if !hs.mailTo("Your migration request was rejected", "linus@example.com") {
		t.Error("an owner didn't get the requester's mail")
	}

	// Finished, and still open to a new owner.
	other := hs.raiseToStage(nil)
	if w := hs.do("linus", RoleViewer, "POST", "/requests/"+other.ID+"/withdraw", nil); w.Code != http.StatusForbidden {
		t.Fatalf("somebody who isn't an owner withdrew: %d", w.Code)
	}
	hs.do("ada", RoleViewer, "POST", "/requests/"+other.ID+"/viewers", url.Values{"user_id": {"linus"}})
	if w := hs.do("linus", RoleViewer, "POST", "/requests/"+other.ID+"/withdraw", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("an owner couldn't withdraw: %s", refusal(w))
	}
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+other.ID+"/viewers", url.Values{"user_id": {"grace"}}); w.Code != http.StatusOK {
		t.Fatalf("an owner couldn't be added to a finished request: %d", w.Code)
	}
}

// Owners delete what never deployed; an editor deletes anything; the number is
// typed back; the history keeps the deletion; a promoted request is refused.
func TestDeletingARequest(t *testing.T) {
	hs, up := stagedApp(t)
	ctx := context.Background()

	open := hs.raiseToStage(nil)
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+open.ID+"/delete", url.Values{"confirm": {"999"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("deleted without the number typed back: %d", w.Code)
	}
	if w := hs.do("linus", RoleViewer, "POST", "/requests/"+open.ID+"/delete", url.Values{"confirm": {itoa64(open.Seq)}}); w.Code != http.StatusForbidden {
		t.Fatalf("a reviewer who isn't an owner deleted: %d", w.Code)
	}
	w := hs.do("ada", RoleViewer, "POST", "/requests/"+open.ID+"/delete", url.Values{"confirm": {"#" + itoa64(open.Seq)}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "deleted=") {
		t.Fatalf("the owner couldn't delete an open request: %s", refusal(w))
	}
	if got, _ := hs.c.store.GetRequest(ctx, open.ID); got != nil {
		t.Fatal("the request is still there")
	}
	evs, _ := hs.c.store.RequestEvents(ctx, open.ID)
	found := false
	for _, e := range evs {
		found = found || (e.Action == "request.deleted" && e.ActorName == "Ada")
	}
	if !found {
		t.Error("the history doesn't record the deletion")
	}

	// Deployed: not the owner's to delete; an editor's — unless promoted.
	if w := hs.do("ada", RoleViewer, "POST", "/requests/"+up.ID+"/delete", url.Values{"confirm": {itoa64(up.Seq)}}); w.Code != http.StatusForbidden {
		t.Fatalf("an owner deleted a deployed request: %d", w.Code)
	}
	if w := hs.promote(up.ID, nil); w.Code != http.StatusSeeOther {
		t.Fatal(refusal(w))
	}
	prom := hs.newest()
	if w := hs.do("grace", RoleOwner, "POST", "/requests/"+up.ID+"/delete", url.Values{"confirm": {itoa64(up.Seq)}}); w.Code != http.StatusConflict {
		t.Fatalf("a request a promotion names was deleted: %d", w.Code)
	}
	if w := hs.do("grace", RoleOwner, "POST", "/requests/"+prom.ID+"/delete", url.Values{"confirm": {itoa64(prom.Seq)}}); w.Code != http.StatusSeeOther {
		t.Fatalf("an editor deleting the promotion: %s", refusal(w))
	}
	if w := hs.do("grace", RoleOwner, "POST", "/requests/"+up.ID+"/delete", url.Values{"confirm": {itoa64(up.Seq)}}); w.Code != http.StatusSeeOther {
		t.Fatalf("an editor deleting a deployed request: %s", refusal(w))
	}
	if q := hs.do("ada", RoleViewer, "GET", "/?deleted="+itoa64(up.Seq), nil).Body.String(); !strings.Contains(q, "was deleted") {
		t.Error("the queue doesn't say the request was deleted")
	}
	if l, _ := hs.c.store.FindLink(ctx, "t-stage", "orders"); l == nil {
		t.Error("deleting the deployed request removed the link to the app on Stage")
	}
}

func itoa64(n int64) string { return fmtInt(n) }

func fmtInt(n int64) string { return strconv.FormatInt(n, 10) }
