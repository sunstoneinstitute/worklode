package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover the impact review lifecycle's web half (WL-REQ-124): the
// dependent owner's note on POST /approvals/{id}/note, and the prior
// approver's decision through the existing decide route.

// impactSeedSeq keeps two seeds in one test off each other's entity ids.
var impactSeedSeq atomic.Int64

// seedImpactApproval drives the real fan-out to produce one open impact row:
// a dependent PR that approver has already approved, a governed reference
// from it to an upstream PR, and a designation of a new upstream head. It
// returns the impact row's id and the dependent's entity id.
//
// approver must be an actor the store already knows — log in first, then
// seed, so the approved row can name them. "" leaves the approval attributed
// to nobody, which is all a test that never gets past requireSession needs.
func seedImpactApproval(t *testing.T, st *store.Store, approver string) (int64, string) {
	t.Helper()
	n := impactSeedSeq.Add(1)
	depEntity := fmt.Sprintf("acme/dep#%d", 500+n)
	upEntity := fmt.Sprintf("acme/up#%d", 500+n)
	dep := seedPRApproval(t, st, prApprovalSeed{EntityID: depEntity, Title: "the dependent"})

	seedEvent(t, st, fmt.Sprintf("impact-seed-%d", n), func(tx *sql.Tx, _ int64) error {
		now := st.Now()
		var by *string
		if approver != "" {
			by = &approver
		}
		if err := store.ResolveApproval(tx, dep.ID, "approved", by, now); err != nil {
			return err
		}
		if _, err := store.InsertAwaitingApproval(tx, now, "pr", upEntity, "up-a",
			"", nil, nil, nil); err != nil {
			return err
		}
		if err := store.InsertGovernedRefs(tx, now, nil, "pr", depEntity, "up-a",
			[]store.GovernedRef{{Kind: "pr", ID: upEntity, Revision: "up-a"}}); err != nil {
			return err
		}
		_, opened, err := store.DesignateRevision(tx, now, "pr", upEntity, "up-b")
		if err != nil {
			return err
		}
		if opened != 1 {
			return fmt.Errorf("designation opened %d impact rows, want 1", opened)
		}
		return nil
	})

	rows, err := st.ListApprovalsForEntityCtx(context.Background(), "pr", depEntity)
	if err != nil {
		t.Fatalf("approval history for %s: %v", depEntity, err)
	}
	for _, r := range rows {
		if r.ReviewKind == "impact" {
			return r.ID, depEntity
		}
	}
	t.Fatalf("no impact row on %s after the designation", depEntity)
	return 0, ""
}

// noteForm submits the impact-note form the way a browser would.
func noteForm(t *testing.T, h http.Handler, session string, id int64, note string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"note": {note}}
	req := httptest.NewRequest("POST", fmt.Sprintf("/approvals/%d/note", id),
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// TestImpactNotePersists: the dependent's owner records what the upstream
// change means, the page they land back on is the one that shows it, and the
// act leaves exactly one event.
func TestImpactNotePersists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, h, iss := newOIDCServer(t, api.Config{})
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	id, _ := seedImpactApproval(t, st, "dana")

	rr := noteForm(t, h, session, id, "the schema change does not reach us")
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("note = %d, want 303; body %s", rr.Code, rr.Body.String())
	}
	if got, want := rr.Header().Get("Location"), fmt.Sprintf("/approvals/%d", id); got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}

	a, err := st.GetApproval(ctx, id)
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if a.Note == nil || *a.Note != "the schema change does not reach us" {
		t.Errorf("note = %v, want the submitted text", a.Note)
	}

	events := storeEventsOfType(t, st, "approval.impact_noted", 1)
	if len(events) != 1 {
		t.Fatalf("approval.impact_noted events = %d, want exactly 1", len(events))
	}
	var payload map[string]any
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatalf("decode event payload %s: %v", events[0].Payload, err)
	}
	if payload["actor"] != "dana" || payload["approval_id"] != float64(id) {
		t.Errorf("event payload = %v, want the approval and the actor", payload)
	}
	if events[0].Source != "web" {
		t.Errorf("event source = %q, want web", events[0].Source)
	}
}

// TestImpactNoteRefusesWithoutSession: the note is a web-session act for the
// same reason the decision is — an open instance has no identity to attribute
// it to, so nothing is written.
func TestImpactNoteRefusesWithoutSession(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	id, _ := seedImpactApproval(t, st, "")

	rr := doForm(t, h, fmt.Sprintf("/approvals/%d/note", id),
		url.Values{"note": {"anonymous"}}, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("open-instance note = %d, want 403", rr.Code)
	}
	a, err := st.GetApproval(context.Background(), id)
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if a.Note != nil {
		t.Errorf("note = %q after a refused act, want NULL", *a.Note)
	}
}

// TestImpactDecideByPriorApprover: the impact question goes to whoever
// approved the dependent (WL-REQ-124) and travels the ordinary decide route.
// Anyone else is refused, which is what keeps the first half from passing
// for the wrong reason.
func TestImpactDecideByPriorApprover(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	approver := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	other := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "erin", "name": "Erin", "groups": []string{"user"},
	})
	id, _ := seedImpactApproval(t, st, "dana")

	if rr := decideForm(t, h, other, id, "approve", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("a non-prior-approver decide = %d, want 403; body %s", rr.Code, rr.Body.String())
	}
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		if rr := decideForm(t, h, approver, id, verdict, nil); rr.Code != http.StatusConflict {
			t.Errorf("%s before the note = %d, want 409; body %s", verdict, rr.Code, rr.Body.String())
		}
	}
	assertUntouched(t, st, id)
	if rr := noteForm(t, h, other, id, "one column is renamed"); rr.Code != http.StatusSeeOther {
		t.Fatalf("note = %d, want 303; body %s", rr.Code, rr.Body.String())
	}

	rr := decideForm(t, h, approver, id, "approve", nil)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("prior-approver decide = %d, want 303; body %s", rr.Code, rr.Body.String())
	}
	if got := approvalState(t, st, id); got != "approved" {
		t.Errorf("impact state = %q, want approved", got)
	}
}

// TestImpactNoteComesFirst (WL-RULE-1447): on a deliverable the note is for
// whoever submitted its current version, the lead and the deputy, while on the
// Crew. The approval, the queue and the publish gate say so, the note route
// agrees, and nobody decides before the note is there.
func TestImpactNoteComesFirst(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	session := map[string]string{}
	for who, group := range map[string]string{
		"cora": "user", "vic": "user", "dep": "user", "mel": "user", "sol": "science-leads", "dora": "domain-experts",
	} {
		session[who] = sessionFor(t, h, iss, map[string]any{
			"preferred_username": who, "name": strings.ToUpper(who[:1]) + who[1:], "groups": []string{"user", group}, "githubUsername": who + "h",
		})
	}
	for who, deputy := range map[string]bool{"vic": false, "dep": true, "mel": false} {
		e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", e.admin,
			map[string]any{"actor": who, "role": "member", "deputy": deputy}, nil)
	}
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	vic, err := st.CreateToken(t.Context(), "vic", "vic's token", nil)
	if err != nil {
		t.Fatal(err)
	}
	e.want(http.StatusCreated, "POST", e.versionsPath(methodology), vic, model.SubmitVersionInput{Ref: "m1"}, nil)
	e.signOff(methodology, "v1")
	e.submit(analysis, commit(2))
	q := e.impact(methodology, "awaiting")[0]

	note := func(who, text string) *httptest.ResponseRecorder {
		t.Helper()
		return sessionAPI(t, h, session[who], "POST", fmt.Sprintf("/api/v1/approvals/%d/note", q.ID), model.ApprovalNoteInput{Note: model.Markdown(text)})
	}
	// says checks every read's answer to "may this person write the note"
	// against the note route's; reason is "" for whoever may.
	says := func(who, reason string) {
		t.Helper()
		var g model.PublishGate
		decodeInto(t, sessionAPI(t, h, session[who], "GET", "/api/v1/deliverables/"+e.id[methodology]+"/publish-gate", nil), &g)
		var ps model.ProjectStage
		decodeInto(t, sessionAPI(t, h, session[who], "GET", "/api/v1/projects/heat/stage", nil), &ps)
		stage := ps.Deliverables[slices.IndexFunc(ps.Deliverables, func(g model.PublishGate) bool { return g.Name == methodology })]
		queue, _ := approvalQueue(t, h, session[who], "")
		page := approvalPage(t, h, session[who], q.ID)
		for read, act := range map[string]*model.ApprovalAct{
			"the approval": page.WriteNote, "the queue": queue[q.ID].WriteNote,
			"the gate": g.Impact[0].WriteNote, "the stage": stage.Impact[0].WriteNote,
		} {
			if act == nil || act.Allowed != (reason == "") || act.Reason != reason {
				t.Errorf("%s tells %s %+v, want %q", read, who, act, reason)
			}
		}
		if *g.Impact[0].Decide != *page.Decide || *stage.Impact[0].Decide != *page.Decide {
			t.Errorf("deciding, for %s: the gate says %+v, the stage %+v, the approval %+v",
				who, g.Impact[0].Decide, stage.Impact[0].Decide, page.Decide)
		}
		want := http.StatusForbidden
		if reason == "" {
			reason, want = "needs text", http.StatusUnprocessableEntity
		}
		if rr := note(who, " "); rr.Code != want || !strings.Contains(errorText(rr), reason) {
			t.Errorf("an empty note by %s = %d %s, want %d %q", who, rr.Code, rr.Body, want, reason)
		}
	}
	decide := func(who, verdict string) *httptest.ResponseRecorder {
		t.Helper()
		return sessionAPI(t, h, session[who], "POST", decidePath(q.ID),
			model.DecideApprovalInput{Verdict: verdict, Note: "because", Revision: q.SubjectRevision})
	}

	const whose = " can write what this change means. That is for whoever submitted the current version, " +
		"the project's lead and the deputy, while they are on the Crew."
	for _, who := range []string{"vic", "cora", "dep"} {
		says(who, "")
	}
	for _, who := range []string{"mel", "sol", "dora"} {
		says(who, "Only Vic, Cora or Dep"+whose)
	}
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		if rr := decide("sol", verdict); rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "once Vic, Cora or Dep has done that") {
			t.Errorf("%s before the note = %d %s", verdict, rr.Code, rr.Body)
		}
	}
	if d := approvalPage(t, h, session["sol"], q.ID); d.State != "awaiting" || d.Decide.Allowed || !strings.Contains(d.Decide.Reason, "Vic, Cora or Dep") {
		t.Errorf("before the note: %s, decide %+v", d.State, d.Decide)
	}
	if g := e.gate(methodology, ""); !strings.Contains(g.Reasons[0], "First, whoever submitted v1") {
		t.Errorf("the gate does not ask for the note: %q", g.Reasons)
	}

	// The author can write the note until they leave the Crew; the lead and
	// the deputy can correct it.
	if rr := note("vic", "One more city."); rr.Code != http.StatusOK {
		t.Fatalf("vic's note = %d %s", rr.Code, rr.Body)
	}
	e.want(http.StatusNoContent, "DELETE", "/api/v1/projects/heat/participants/vic", e.admin, nil, nil)
	says("vic", "Only Cora or Dep"+whose)
	if rr := note("dep", "Two more cities."); rr.Code != http.StatusOK {
		t.Fatalf("dep's note = %d %s", rr.Code, rr.Body)
	}
	if g := e.gate(methodology, ""); g.Impact[0].Note == nil || *g.Impact[0].Note != "Two more cities." || strings.Contains(g.Reasons[0], "First,") {
		t.Errorf("gate after the note = %+v", g)
	}

	// The note was about that version of the analysis; the next needs its own.
	e.submit(analysis, commit(3))
	q = e.impact(methodology, "awaiting")[0]
	if rr := decide("sol", "approve"); rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "once Cora or Dep has done that") {
		t.Errorf("deciding on the next version without a note = %d %s", rr.Code, rr.Body)
	}
	if rr := note("cora", "The same two cities."); rr.Code != http.StatusOK {
		t.Fatalf("cora's note = %d %s", rr.Code, rr.Body)
	}
	if rr := decide("sol", "approve"); rr.Code != http.StatusOK {
		t.Fatalf("decide = %d %s", rr.Code, rr.Body)
	}
	if rr := note("cora", "too late"); rr.Code != http.StatusConflict {
		t.Errorf("correcting a decided question = %d %s", rr.Code, rr.Body)
	}
}
