package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestSoloOwnerDecidesOwnSpec is WL-944: the owner of a solo project wrote a
// spec (through an agent running under their credentials) and is its only
// reviewer. Without a flow the decision is refused; once the project carries
// the solo flow, the same person approves it through the web act and the row
// records the self-review.
func TestSoloOwnerDecidesOwnSpec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, h, iss := newOIDCServer(t, api.Config{})
	token := seedActor(t, st, "dana", "human", "Dana", false)
	admin := seedActor(t, st, "root", "human", "Root", true)
	createProject(t, st, "soloproj")
	d := draftSpecForReview(t, h, token, "soloproj", "solo-spec", 71)
	setReviewers(t, h, token, d.ID, []string{"dana"})
	if rr := doReq(t, h, "POST", docPath(d.ID, "/request-approval"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("request approval = %d, body %s", rr.Code, rr.Body.String())
	}
	rows := awaitingFor(t, st, d.ID)
	if len(rows) != 1 {
		t.Fatalf("awaiting rows = %d, want 1", len(rows))
	}
	id := rows[0].ID
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})

	decide := func() *httptest.ResponseRecorder {
		return sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", id),
			model.DecideApprovalInput{Verdict: "approve"})
	}
	if rr := decide(); rr.Code != http.StatusForbidden {
		t.Fatalf("self-decide without a flow = %d, want 403; body %s", rr.Code, rr.Body.String())
	}
	assertUntouched(t, st, id)

	if rr := doReq(t, h, "POST", "/api/v1/projects/soloproj/approval-flow", admin,
		model.ApplyApprovalFlowInput{Name: "solo"}); rr.Code != http.StatusOK {
		t.Fatalf("apply solo flow = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := decide(); rr.Code != http.StatusOK {
		t.Fatalf("self-decide under solo = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	a, err := st.GetApproval(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != "approved" {
		t.Errorf("state = %q, want approved", a.State)
	}
	if a.ExceptionAuthorizedBy == nil || *a.ExceptionAuthorizedBy != "dana" {
		t.Errorf("exception_authorized_by = %v, want dana", a.ExceptionAuthorizedBy)
	}

	if d := approvalPage(t, h, session, id); d.FlowName != "solo" || d.FlowRev != "1" || d.ExceptionAuthorizedByName != "Dana" {
		t.Errorf("page = flow %s@%s, self-reviewed by %q; want solo@1 and Dana", d.FlowName, d.FlowRev, d.ExceptionAuthorizedByName)
	}
}
