package api_test

import (
	"net/http"
	"strings"
	"testing"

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
