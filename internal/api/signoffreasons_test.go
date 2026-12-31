package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// gateInStage is a deliverable's gate as the project's stage answers it.
func (e *signoffEnv) gateInStage(name string) model.PublishGate {
	e.t.Helper()
	var st model.ProjectStage
	e.want(http.StatusOK, "GET", "/api/v1/projects/heat/stage", e.crew, nil, &st)
	i := slices.IndexFunc(st.Deliverables, func(g model.PublishGate) bool { return g.Name == name })
	if i < 0 {
		e.t.Fatalf("no %s among %+v", name, st.Deliverables)
	}
	return st.Deliverables[i]
}

// TestGateSaysWhenItOpens: both answers name the stage a deliverable takes
// versions in and whether a version is a commit, before anything is submitted.
func TestGateSaysWhenItOpens(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	for name, want := range map[string]struct {
		stage  string
		commit bool
	}{
		dataset: {"research", false}, analysis: {"research", true}, methodology: {"research", false},
		report: {"report", false}, story: {"story", false},
	} {
		for from, g := range map[string]model.PublishGate{"publish gate": e.gate(name, ""), "stage": e.gateInStage(name)} {
			if g.Stage != want.stage || g.NeedsCommit != want.commit || g.Changes == nil || len(g.Changes) != 0 {
				t.Errorf("%s of %s: stage %q, commit %v, changes %v; want %+v and no changes", from, name, g.Stage, g.NeedsCommit, g.Changes, want)
			}
		}
	}
	// A deliverable the flow does not name opens whenever the Crew wants.
	e.declare("Photo essay")
	if g := e.gate("Photo essay", ""); g.Stage != "" || g.NeedsCommit || g.Changes == nil {
		t.Errorf("gate of a deliverable outside the flow = %+v", g)
	}
}

// TestGateSaysWhatComesFirst: until everything a deliverable is built on has a
// version whose sign-offs are complete, both answers say so in the words the
// submit route refuses with (WL-REQ-1994).
func TestGateSaysWhatComesFirst(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	blocked := func(name string, ref string, words ...string) {
		t.Helper()
		rr := e.want(http.StatusConflict, "POST", e.versionsPath(name), e.crew, aVersion(ref), nil)
		for from, g := range map[string]model.PublishGate{"publish gate": e.gate(name, ""), "stage": e.gateInStage(name)} {
			if g.SubmitBlocked == "" || g.SubmitBlocked != errorText(rr) {
				t.Errorf("%s of %s: submit_blocked = %q, the submit route says %q", from, name, g.SubmitBlocked, errorText(rr))
			}
			for _, w := range words {
				if !strings.Contains(g.SubmitBlocked, w) {
					t.Errorf("%s of %s: submit_blocked = %q, want %q in it", from, name, g.SubmitBlocked, w)
				}
			}
		}
	}
	free := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if g := e.gate(name, ""); g.SubmitBlocked != "" {
				t.Errorf("submit_blocked of %s = %q, want none", name, g.SubmitBlocked)
			}
		}
	}
	e.declare("Photo essay")
	e.enter("research")
	free(dataset, "Photo essay")
	blocked(analysis, commit(1), dataset, "submit that first")
	blocked(methodology, "m1", analysis)
	e.submit(dataset, "d1")
	free(analysis)
	e.enter("report")
	blocked(report, "r1", analysis+" and "+methodology+", which have no version yet; submit those first")
	e.submit(analysis, commit(1))
	blocked(report, "r1", methodology+", which has no version yet, and "+analysis+", which is not signed off yet; finish those first")
	blocked(methodology, "m1", analysis+", which is not signed off yet; finish that first")
	e.signOff(analysis, "v1")
	free(methodology)
	e.submit(methodology, "m1")
	e.approve(methodology, "methodology/science-lead", "v1")
	blocked(report, "r1", methodology+", which is not signed off yet; finish that first")
	e.approve(methodology, "methodology/domain-expert", "v1")
	free(report)

	// A sign-off that the answer to an upstream change opens again counts no more.
	e.submit(analysis, commit(2))
	q := e.impact(methodology, "awaiting")[0]
	free(report) // the question alone takes nothing away, and v1 of the analysis is signed off
	e.explain(q.ID)
	e.want(http.StatusOK, "POST", decidePath(q.ID), e.person["domain-experts"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: q.SubjectRevision, Note: "The dams changed."}, nil)
	blocked(report, "r1", methodology+", which is not signed off yet")
	e.signOff(methodology, "v1")
	free(report)
}

// TestFirstVersionWaitsForHandSignOffs: a sign-off that somebody added by hand
// counts like the flow's own, and a newer version does not get past it. Once a
// piece has a version, nothing under it holds up the next one.
func TestFirstVersionWaitsForHandSignOffs(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	waits := func(when string, want bool) {
		t.Helper()
		if g := e.gate(analysis, ""); (g.SubmitBlocked != "") != want {
			t.Errorf("%s: submit_blocked = %q, want it to wait: %v", when, g.SubmitBlocked, want)
		}
	}
	e.enter("research")
	e.submit(dataset, "d1")
	waits("a dataset nobody signs", false)
	legal := e.ask(dataset, "legal", "editors", e.crew)
	waits("asked by hand", true)
	e.submit(dataset, "d2")
	waits("asked by hand, and a newer version", true)
	e.want(http.StatusOK, "POST", decidePath(legal.ID), e.person["editors"], model.DecideApprovalInput{Verdict: "approve", Revision: "v2"}, nil)
	waits("given on v2", false)
	e.submit(dataset, "d3")
	waits("v3 waits, v2 was signed off", false)
	e.submit(analysis, commit(1))
	e.submit(dataset, "d4")
	e.submit(analysis, commit(2))
	waits("the second version", false)
}

// TestGateSaysWhyApprovalsAreInQuestion follows one upstream change from the
// open question to the sign-offs it opened again.
func TestGateSaysWhyApprovalsAreInQuestion(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()
	e.enter("report")
	e.submit(report, "r1")
	e.signOff(report, "v1")
	given := e.row(report, "report/expert", "v1")

	e.want(http.StatusCreated, "POST", e.versionsPath(analysis), e.crew,
		model.SubmitVersionInput{Ref: commit(2), URL: "https://example.org/2", Note: "Two more cities."}, nil)
	for from, g := range map[string]model.PublishGate{"publish gate": e.gate(report, ""), "stage": e.gateInStage(report)} {
		if len(g.Changes) != 1 {
			t.Fatalf("%s: changes = %+v, want one", from, g.Changes)
		}
		c := g.Changes[0]
		if c.Approval != g.Impact[0].ID || c.Deliverable != e.id[analysis] || c.Name != analysis || c.Revision != "v2" ||
			c.Note != "Two more cities." || c.SubmittedBy != "cora" || c.SubmittedAt.IsZero() {
			t.Errorf("%s: change = %+v", from, c)
		}
		if c.AnsweredBy != "" || c.AnsweredAt != nil || c.Answer != "" || len(c.Reopened) != 0 {
			t.Errorf("%s: an open question reads as answered: %+v", from, c)
		}
	}
	if g := e.gate(analysis, ""); len(g.Changes) != 0 {
		t.Errorf("changes of the analysis itself = %+v", g.Changes)
	}

	// An answer that the approvals hold leaves nothing to explain.
	q := e.impact(methodology, "awaiting")[0]
	e.explain(q.ID)
	e.want(http.StatusOK, "POST", decidePath(q.ID), e.person["science-leads"],
		model.DecideApprovalInput{Verdict: "approve", Revision: q.SubjectRevision}, nil)
	if g := e.gate(methodology, ""); len(g.Changes) != 0 {
		t.Errorf("changes of the methodology after confirming = %+v", g.Changes)
	}

	q = e.impact(report, "awaiting")[0]
	e.explain(q.ID)
	e.want(http.StatusOK, "POST", decidePath(q.ID), e.person["report-buddies"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: q.SubjectRevision, Note: "Table 2 is wrong now."}, nil)
	c := e.gate(report, "").Changes
	if len(c) != 1 || c[0].AnsweredBy != "bob" || c[0].AnsweredAt == nil || c[0].Answer != "Table 2 is wrong now." || c[0].Revision != "v2" {
		t.Fatalf("changes after the no = %+v", c)
	}
	if len(c[0].Reopened) != 3 || !slices.Contains(c[0].Reopened, model.ReopenedSignOff{Approval: given.ID, ApprovedBy: "dora"}) {
		t.Errorf("reopened = %+v, want the report's three with who gave them", c[0].Reopened)
	}

	// The reason belongs to version 1, so a new version starts without it.
	e.submit(report, "r2")
	if g := e.gate(report, ""); len(g.Changes) != 0 {
		t.Errorf("changes of version 2 = %+v", g.Changes)
	}
	if g := e.gate(report, "v1"); len(g.Changes) != 1 {
		t.Errorf("changes of version 1 = %+v, want them kept", g.Changes)
	}
}
