package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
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
