package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// These tests hold the offer the Reviews queue and the Approval page show
// (store.CheckDecision, through ApprovalAct) to what the decide route answers,
// on the sign-offs of the editorial path. The probe is a rejection without a
// reason: whoever may decide is asked for one, and nothing is recorded.

// offered reads what one approval offers the bearer of token, on both reads,
// and checks that the decide route answers the same.
func decideOffer(t *testing.T, h http.Handler, who, token string, id int64) model.ApprovalAct {
	t.Helper()
	var d model.ApprovalDetail
	decodeInto(t, doReq(t, h, "GET", strings.TrimSuffix(decidePath(id), "/decide"), token, nil), &d)
	var list model.ApprovalListResponse
	decodeInto(t, doReq(t, h, "GET", "/api/v1/approvals?state=all&entity_kind="+d.EntityKind+"&entity_id="+d.EntityID, token, nil), &list)
	for _, a := range list.Approvals {
		if a.ID == id && *a.Decide != *d.Decide {
			t.Errorf("%s on %d: the queue says %+v, the page %+v", who, id, a.Decide, d.Decide)
		}
	}
	rr := doReq(t, h, "POST", decidePath(id), token, model.DecideApprovalInput{Verdict: "reject", Revision: d.SubjectRevision})
	want := d.Decide.Reason
	if d.Decide.Allowed {
		want = "say why in a note"
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s on %d: offered, but decide = %d %s", who, id, rr.Code, rr.Body)
		}
	}
	if rr.Code/100 != 4 || want == "" || !strings.Contains(errorText(rr), want) {
		t.Errorf("%s on %d: offered %+v, decide = %d %s", who, id, d.Decide, rr.Code, rr.Body)
	}
	return *d.Decide
}

// TestDossierOfferMatchesDecide: who may sign an idea off, and when.
func TestDossierOfferMatchesDecide(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	roles := []string{"editors", "science-leads"}
	for _, id := range []string{"ada", "sam"} {
		it.tokens[id] = humanToken(t, it.st, id, "", roles)
	}
	check := func(id int64, want map[string]string) {
		t.Helper()
		for who, reason := range want {
			got := decideOffer(t, it.h, who, it.tokens[who], id)
			if got.Allowed != (reason == "") || !strings.Contains(got.Reason, reason) {
				t.Errorf("%s on %d: %+v, want %q", who, id, got, reason)
			}
		}
	}
	c := it.editorial("RIVERS")
	editor, science := it.signOff(c, "editor").ID, it.signOff(c, "science-lead").ID
	check(editor, map[string]string{
		"edda": "", "both": "",
		"sig": "a role you do not hold",
		"ada": "your own idea",
		"sam": "You took this idea through Selection",
		"bot": "log in again", // an agent has no login to refresh
	})
	it.decided(c, "both", "editor", "approve", "")
	check(editor, map[string]string{"edda": "already been decided", "both": "already been decided"})
	check(science, map[string]string{"sig": "", "both": "two people"})

	it.decided(c, "sig", "science-lead", "reject", "The question is too wide.")
	check(science, map[string]string{"sig": "already been decided"})
}

// TestVersionOfferMatchesDecide: who may sign off a deliverable's version and
// who may answer an impact question about it, down to a closed project.
func TestVersionOfferMatchesDecide(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	noor := humanToken(t, st, "noor", "noorh", []string{"user"})
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/approval-flow", e.admin,
		model.ApplyApprovalFlowInput{Name: "story", Reviewers: map[string]string{"methodology/domain-expert": "noor"}}, nil)
	tokens := map[string]string{
		"ana": e.person["analysis-reviewers"], "sol": e.person["science-leads"], "dora": e.person["domain-experts"],
		"jo": e.person["journalists"], "cora": e.crew, "noor": noor,
		"bot": seedActor(t, st, "bot", "agent", "Bot", false),
	}
	if _, err := st.DBForTests().Exec(
		`UPDATE actors SET groups = '["analysis-reviewers"]', groups_synced_at = now() WHERE id = 'bot'`); err != nil {
		t.Fatal(err)
	}
	check := func(id int64, want map[string]string) {
		t.Helper()
		for who, reason := range want {
			got := decideOffer(t, h, who, tokens[who], id)
			if got.Allowed != (reason == "") || !strings.Contains(got.Reason, reason) {
				t.Errorf("%s on %d: %+v, want %q", who, id, got, reason)
			}
		}
	}

	e.enter("research")
	check(e.row(analysis, "analysis/peer", "").ID, map[string]string{"ana": "nothing has been designated"})
	e.submit(dataset, "d1")
	if err := st.UpsertHumanActor(t.Context(), "cora", "cora", false, "corah", "", []string{"user", "analysis-reviewers"}); err != nil {
		t.Fatal(err)
	}
	e.submit(analysis, commit(1))
	peer := e.row(analysis, "analysis/peer", "v1").ID
	check(peer, map[string]string{
		"ana": "", "jo": "a role you do not hold", "cora": "you authored this change", "bot": "never an agent or a service",
	})
	e.approve(analysis, "analysis/peer", "v1")
	check(peer, map[string]string{"ana": "already been decided"})

	e.submit(methodology, "m1")
	expert := e.row(methodology, "methodology/domain-expert", "v1").ID
	check(expert, map[string]string{"noor": "", "dora": "waits for the reviewer it names"})
	e.want(http.StatusOK, "POST", decidePath(expert), noor, model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}, nil)
	e.approve(methodology, "methodology/science-lead", "v1")

	// Only the people whose approval is at stake answer an impact question,
	// and only while they hold the role they gave it in.
	e.submit(analysis, commit(2))
	question := e.impact(methodology, "awaiting")[0].ID
	check(question, map[string]string{"sol": "once cora has done that", "noor": "once cora has done that", "jo": "only someone who approved"})
	e.explain(question)
	check(question, map[string]string{"sol": "", "noor": "", "jo": "only someone who approved", "dora": "only someone who approved"})
	if err := st.UpsertHumanActor(t.Context(), "sol", "sol", false, "solh", "", []string{"user"}); err != nil {
		t.Fatal(err)
	}
	check(question, map[string]string{"sol": "only someone who approved", "noor": ""})

	cora := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "cora", "name": "Cora", "groups": []string{"user"}, "githubUsername": "corah",
	})
	if d := approvalPage(t, h, cora, question); d.WriteNote == nil || !d.WriteNote.Allowed {
		t.Errorf("write_note = %+v, want allowed", d.WriteNote)
	}
	e.close()
	check(question, map[string]string{"noor": "closed"})
	check(e.row(analysis, "analysis/peer", "v2").ID, map[string]string{"ana": "closed"})
	d := approvalPage(t, h, cora, question)
	rr := sessionAPI(t, h, cora, "POST", strings.TrimSuffix(decidePath(question), "decide")+"note", model.ApprovalNoteInput{Note: "late"})
	if d.WriteNote.Allowed || rr.Code != http.StatusConflict || errorText(rr) != d.WriteNote.Reason {
		t.Errorf("write_note in a closed project = %+v, the route answers %d %s", d.WriteNote, rr.Code, rr.Body)
	}
}

// TestReviewsPageOffersWhatDecideAccepts: a signed-in reader of the queue is
// offered the decision only where they may take it, and the reason elsewhere.
func TestReviewsPageOffersWhatDecideAccepts(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	id := e.row(analysis, "analysis/peer", "v1").ID
	for _, c := range []struct{ who, group, reason string }{
		{"rana", "analysis-reviewers", ""}, {"jon", "journalists", "deciding this approval needs a role you do not hold"},
	} {
		session := sessionFor(t, h, iss, map[string]any{
			"preferred_username": c.who, "name": c.who, "groups": []string{"user", c.group}, "githubUsername": c.who + "h",
		})
		var list model.ApprovalListResponse
		decodeInto(t, sessionAPI(t, h, session, "GET", "/api/v1/approvals", nil), &list)
		i := slices.IndexFunc(list.Approvals, func(a model.AwaitingApproval) bool { return a.ID == id })
		if i < 0 || list.Approvals[i].Decide == nil {
			t.Fatalf("%s: the queue has no offer for %d: %+v", c.who, id, list.Approvals)
		}
		if got := *list.Approvals[i].Decide; got.Allowed != (c.reason == "") || !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: offered %+v, want reason %q", c.who, got, c.reason)
		}
	}
}
