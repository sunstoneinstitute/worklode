package api_test

import (
	"net/http"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestFirstVersionWaitsForHandSignOffs: a sign-off that somebody added by hand
// counts like the flow's own, and a newer version does not get past it. Once a
// piece has a version, nothing under it holds up the next one (WL-REQ-1994).
func TestFirstVersionWaitsForHandSignOffs(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	waits := func() {
		t.Helper()
		e.refused(http.StatusConflict, "POST", e.versionsPath(analysis), e.crew, aVersion(commit(1)), dataset+", which is not signed off yet; finish that first")
	}
	e.submit(dataset, "d1")
	var legal model.Approval
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: "legal", Role: "editors"}, &legal)
	waits()
	e.submit(dataset, "d2")
	waits()
	e.want(http.StatusOK, "POST", decidePath(legal.ID), e.person["editors"], model.DecideApprovalInput{Verdict: "approve", Revision: "v2"}, nil)
	e.submit(dataset, "d3") // v3 waits, v2 was signed off
	e.submit(analysis, commit(1))
	e.submit(dataset, "d4")
	e.submit(analysis, commit(2))
}
