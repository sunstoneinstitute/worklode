package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// The impact review lifecycle (WL-REQ-124): the prior approver's decision.
// approvalpage_test.go covers the dependent owner's note.

// impactSeedSeq keeps two seeds in one test off each other's entity ids.
var impactSeedSeq atomic.Int64

// seedImpactApproval drives the real fan-out to produce one open impact row:
// a dependent PR that approver has already approved, a governed reference
// from it to an upstream PR, and a designation of a new upstream head. It
// returns the impact row's id and the dependent's entity id.
//
// approver must be an actor the store already knows — log in first, then
// seed, so the approved row can name them. "" leaves the approval attributed
// to nobody, which is all a test that never gets past the session check needs.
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
	path := fmt.Sprintf("/api/v1/approvals/%d/decide", id)
	in := model.DecideApprovalInput{Verdict: "approve"}

	if rr := sessionAPI(t, h, other, "POST", path, in); rr.Code != http.StatusForbidden {
		t.Fatalf("a non-prior-approver decide = %d, want 403; body %s", rr.Code, rr.Body)
	}
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		if rr := sessionAPI(t, h, approver, "POST", path, model.DecideApprovalInput{Verdict: verdict, Note: "why"}); rr.Code != http.StatusConflict {
			t.Errorf("%s before the note = %d, want 409; body %s", verdict, rr.Code, rr.Body.String())
		}
	}
	assertUntouched(t, st, id)
	if rr := sessionAPI(t, h, other, "POST", fmt.Sprintf("/api/v1/approvals/%d/note", id), model.ApprovalNoteInput{Note: "one column is renamed"}); rr.Code != http.StatusOK {
		t.Fatalf("note = %d, want 200; body %s", rr.Code, rr.Body.String())
	}

	if rr := sessionAPI(t, h, approver, "POST", path, in); rr.Code != http.StatusOK {
		t.Fatalf("prior-approver decide = %d, want 200; body %s", rr.Code, rr.Body)
	}
	if got := approvalState(t, st, id); got != "approved" {
		t.Errorf("impact state = %q, want approved", got)
	}
}

// TestImpactAnswerAfterTheNoteChanged (WL-REQ-1925): an answer that sends back
// the hash of the note is refused once somebody changed the note, and nothing is
// decided. One without the hash is not checked, and on an ordinary review the
// hash means nothing.
func TestImpactAnswerAfterTheNoteChanged(t *testing.T) {
	t.Parallel()
	st, h, admin, iss := newOIDCServerWithAdmin(t)
	session := map[string]string{}
	for _, who := range []string{"dana", "erin"} {
		session[who] = sessionFor(t, h, iss, map[string]any{"preferred_username": who, "name": who, "groups": []string{"user"}})
	}
	note := func(id int64, text string) {
		t.Helper()
		if rr := sessionAPI(t, h, session["erin"], "POST", fmt.Sprintf("/api/v1/approvals/%d/note", id), model.ApprovalNoteInput{Note: model.Markdown(text)}); rr.Code != http.StatusOK {
			t.Fatalf("note = %d %s", rr.Code, rr.Body)
		}
	}
	answer := func(id int64, verdict, seen string) *httptest.ResponseRecorder {
		t.Helper()
		return sessionAPI(t, h, session["dana"], "POST", decidePath(id), model.DecideApprovalInput{Verdict: verdict, Note: "because", NoteSHA256: seen})
	}
	id, entity := seedImpactApproval(t, st, "dana")
	note(id, "One column is renamed.")
	read := approvalPage(t, h, session["dana"], id).NoteSHA256
	note(id, "Two columns are renamed.")
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		var got model.ErrorResponse
		rr := answer(id, verdict, read)
		if rr.Code != http.StatusConflict {
			t.Fatalf("%s on the note before = %d %s, want 409", verdict, rr.Code, rr.Body)
		}
		if decodeInto(t, rr, &got); got.Changed != entity || got.Error != "nothing was decided, because somebody wrote or changed the note on what this change means after you read it" {
			t.Errorf("refusal = %+v", got)
		}
		assertUntouched(t, st, id)
	}
	if rr := answer(id, "approve", approvalPage(t, h, session["dana"], id).NoteSHA256); rr.Code != http.StatusOK {
		t.Errorf("answer to the note that stands = %d %s, want 200", rr.Code, rr.Body)
	}

	id, _ = seedImpactApproval(t, st, "dana")
	note(id, "One column is renamed.")
	if rr := answer(id, "approve", ""); rr.Code != http.StatusOK {
		t.Errorf("answer without the hash = %d %s, want 200", rr.Code, rr.Body)
	}
	review := seedPRApproval(t, st, prApprovalSeed{EntityID: "acme/dep#900", Title: "an ordinary review"})
	if rr := answer(review.ID, "approve", read); rr.Code != http.StatusOK {
		t.Errorf("an ordinary review with a note's hash = %d %s, want 200", rr.Code, rr.Body)
	}
	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if want := `worklode_approval_decisions_total{decision="approve",outcome="conflict"} 1`; !strings.Contains(metrics, want+"\n") {
		t.Errorf("metrics lack %s", want)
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
	e.signOff(analysis, "v1")
	vic, err := st.CreateToken(t.Context(), "vic", "vic's token", nil)
	if err != nil {
		t.Fatal(err)
	}
	e.want(http.StatusCreated, "POST", e.versionsPath(methodology), vic, aVersion("m1"), nil)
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
		for read, sha := range map[string]string{"the approval": page.NoteSHA256, "the gate": g.Impact[0].NoteSHA256, "the stage": stage.Impact[0].NoteSHA256} {
			if sha != store.NoteSHA256(&page.Approval) {
				t.Errorf("%s gives the note's hash as %q", read, sha)
			}
		}
		if *g.Impact[0].Decide != *page.Decide || *stage.Impact[0].Decide != *page.Decide {
			t.Errorf("deciding, for %s: the gate says %+v, the stage %+v, the approval %+v",
				who, g.Impact[0].Decide, stage.Impact[0].Decide, page.Decide)
		}
		if turn := map[bool]string{true: "you", false: "someone_else"}[reason == ""]; page.Note == nil && (page.WaitingOn != turn || queue[q.ID].WaitingOn != turn) {
			t.Errorf("before the note it waits on %q for %s, in the queue on %q; want %q", page.WaitingOn, who, queue[q.ID].WaitingOn, turn)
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
	// Then it is the turn of whoever signed the methodology off.
	for who, turn := range map[string]string{"sol": "you", "dora": "you", "cora": "someone_else", "dep": "someone_else", "mel": "someone_else"} {
		if page := approvalPage(t, h, session[who], q.ID); page.WaitingOn != turn {
			t.Errorf("after the note it waits on %q for %s, want %q", page.WaitingOn, who, turn)
		}
	}

	// The note was about that version of the analysis; the next needs its own,
	// and no note about the one before lands on it.
	e.submit(analysis, commit(3))
	seen := q.SubjectRevision
	q = e.impact(methodology, "awaiting")[0]
	late := model.ApprovalNoteInput{Note: "Two cities.", Revision: seen}
	path := fmt.Sprintf("/api/v1/approvals/%d/note", q.ID)
	if rr := sessionAPI(t, h, session["cora"], "POST", path, late); rr.Code != http.StatusConflict || !strings.Contains(errorText(rr), "another change after you read") {
		t.Errorf("a note on the version before = %d %s", rr.Code, rr.Body)
	}
	if page := approvalPage(t, h, session["cora"], q.ID); page.Note != nil || page.WaitingOn != "you" {
		t.Errorf("after a late note = %+v", page.AwaitingApproval)
	}
	late.Revision = q.SubjectRevision
	if rr := sessionAPI(t, h, session["cora"], "POST", path, late); rr.Code != http.StatusOK {
		t.Errorf("a note on the version they read = %d %s", rr.Code, rr.Body)
	}
	e.submit(analysis, commit(4))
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
