package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRefusalEndsTheRound: a refusal takes back the sign-off nobody gave yet and
// leaves the idea in Editorial Evaluation, where facts can still be recorded and
// none of them asks for a sign-off again.
func TestRefusalEndsTheRound(t *testing.T) {
	t.Parallel()
	for _, v := range []struct{ who, lane, role, verdict, other string }{
		{"edda", "editor", "editors", "reject", "science-lead"},
		{"sig", "science-lead", "science-leads", "request_changes", "editor"},
	} {
		it := newIntakeTest(t)
		c := it.editorial("RIVERS")
		id, idea, intake := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID, "/api/v1/intake/"+c.Task.ID
		first, other := it.signOff(c, v.lane), it.signOff(c, v.other)
		it.decided(c, v.who, v.lane, v.verdict, "Too wide.")

		back := it.get(id)
		it.at(back, model.IntakeEditorial, model.StepRefused)
		r := back.Refusal
		if r == nil || r.Lane != "editorial/"+v.lane || r.Role != v.role || r.By != v.who || r.Reason != "Too wide." || r.At.IsZero() {
			t.Fatalf("refusal = %+v", r)
		}
		if back.Round != 1 || len(back.Gates) != len(c.Gates) || len(back.Approvals) != 1 || back.Approvals[0].ID != first.ID ||
			back.Ended != nil || back.Revision != c.Revision {
			t.Fatalf("after %s: %+v", v.verdict, back)
		}
		withdrawn := storeEventsOfType(t, it.st, "approval.withdrawn", 1)
		if len(withdrawn) != 1 || !strings.Contains(string(withdrawn[0].Payload), "editorial/"+v.other) {
			t.Errorf("withdrawn = %+v, want the %s's row", withdrawn, v.other)
		}
		// The first refusal counts.
		if rr := it.do("both", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", other.ID),
			model.DecideApprovalInput{Verdict: "reject", Revision: c.Revision, Note: "Me too."}); rr.Code != http.StatusConflict ||
			!strings.Contains(rr.Body.String(), "so this sign-off is no longer asked for: “Too wide.”") {
			t.Errorf("deciding the withdrawn row = %d %s, want 409 and why", rr.Code, rr.Body)
		}
		it.refused(id, v.who, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", first.ID),
			model.DecideApprovalInput{Verdict: "approve", Revision: c.Revision}, 409, "already been decided")

		it.refused(id, "sam", "POST", intake+"/selection", nil, 409, "already started")
		it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop"}, 409, "Both gates are recorded")

		// Facts stay open to everybody, and none of them asks for a sign-off again.
		for who, fact := range map[string]func(who string) *httptest.ResponseRecorder{
			"rob": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-20"})
			},
			"ada": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-20"})
			},
			"sam": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "PUT", intake+"/proposal", proposal("RIVERS2"))
			},
			"bot": func(who string) *httptest.ResponseRecorder {
				return it.do(who, "POST", idea+"/sources", map[string]any{"name": "Dam list", "type": "link", "status": "draft", "url": "https://example.org/dams"})
			},
		} {
			before := it.get(id)
			if rr := fact(who); rr.Code/100 != 2 {
				t.Fatalf("%s records a fact = %d %s", who, rr.Code, rr.Body)
			}
			after := it.get(id)
			it.at(after, model.IntakeEditorial, model.StepRefused)
			if after.Revision == before.Revision || len(after.Approvals) != 1 || after.Refusal == nil || *after.Refusal != *r {
				t.Errorf("after a fact by %s: %+v", who, after)
			}
		}
	}
}
