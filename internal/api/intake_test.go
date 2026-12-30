package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover the path from a private pitch to a project (WL-REQ-1609,
// WL-REQ-1610) the way people walk it: through the API, each with their own
// token.

// intakeTest is a server with an intake project and the people around it: ada
// pitches, sam adopts, edda is an Editor, sig a Science Lead, both is both,
// rob is on the Crew too, admin administers and bot is an agent.
type intakeTest struct {
	*testing.T
	st         *store.Store
	h, metrics http.Handler
	tokens     map[string]string
}

func newIntakeTest(t *testing.T) *intakeTest {
	t.Helper()
	st := newTestStore(t)
	createProject(t, st, "intake")
	it := &intakeTest{T: t, st: st, tokens: map[string]string{
		"admin": seedActor(t, st, "admin", "human", "Admin", true),
		"bot":   seedActor(t, st, "bot", "agent", "Bot", false),
	}}
	for id, groups := range map[string][]string{
		"ada": nil, "sam": nil, "rob": nil, "edda": {"editors"}, "sig": {"science-leads"},
		"both": {"editors", "science-leads"},
	} {
		it.tokens[id] = humanToken(t, st, id, "", groups)
	}
	store.SeedCrewForTests(t, st, "intake", "ada", "sam", "rob", "both", "sig", "admin")
	var err error
	if it.h, it.metrics, err = api.NewServer(st, api.Config{WebOpen: true, IntakeProject: "intake"}); err != nil {
		t.Fatalf("new server: %v", err)
	}
	return it
}

func (it *intakeTest) do(who, method, path string, body any) *httptest.ResponseRecorder {
	it.Helper()
	return doReq(it.T, it.h, method, path, it.tokens[who], body)
}

// ok sends a request that has to succeed and returns the candidate it leaves.
func (it *intakeTest) ok(task, who, method, path string, body any) model.IntakeCandidate {
	it.Helper()
	if rr := it.do(who, method, path, body); rr.Code/100 != 2 {
		it.Fatalf("%s %s %s = %d; body %s", who, method, path, rr.Code, rr.Body)
	}
	return it.get(task)
}

func (it *intakeTest) get(task string) model.IntakeCandidate {
	it.Helper()
	var c model.IntakeCandidate
	decodeBody(it.T, it.do("rob", "GET", "/api/v1/intake/"+task, nil), http.StatusOK, &c)
	return c
}

// refused sends a request that has to fail with code and a message containing
// msg, and checks the candidate did not move.
func (it *intakeTest) refused(task, who, method, path string, body any, code int, msg string) {
	it.Helper()
	before := it.get(task)
	rr := it.do(who, method, path, body)
	if rr.Code != code || !strings.Contains(errorText(rr), msg) {
		it.Errorf("%s %s %s = %d %s; want %d %q", who, method, path, rr.Code, rr.Body, code, msg)
	}
	after := it.get(task)
	if after.Revision != before.Revision || after.Phase != before.Phase || after.Step != before.Step ||
		len(after.Gates) != len(before.Gates) || len(after.Approvals) != len(before.Approvals) || !after.Task.UpdatedAt.Equal(before.Task.UpdatedAt) || after.Task.State != before.Task.State || after.Task.Assignee != before.Task.Assignee {
		it.Errorf("%s %s %s was refused but changed the idea:\n%+v\n%+v", who, method, path, before, after)
	}
}

func errorText(rr *httptest.ResponseRecorder) string {
	var e model.ErrorResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &e)
	for _, f := range e.Fields {
		e.Error += " " + f
	}
	return e.Error
}

// at checks where a candidate stands.
func (it *intakeTest) at(c model.IntakeCandidate, phase, step string) {
	it.Helper()
	if c.Phase != phase || c.Step != step {
		it.Fatalf("idea stands at %s/%s, want %s/%s", c.Phase, c.Step, phase, step)
	}
}

// pitch has ada write and share an idea.
func (it *intakeTest) pitch() model.IntakeCandidate {
	it.Helper()
	i := decodeIdea(it.T, it.do("ada", "POST", "/api/v1/ideas",
		map[string]any{"title": "Rivers", "body": "Who dams them?\n\n- [ ] a", "type": "general"}), http.StatusCreated)
	i = decodeIdea(it.T, it.do("ada", "POST", "/api/v1/ideas/"+i.ID+"/share", nil), http.StatusOK)
	return it.get(i.Task)
}

// adopted is a pitch sam took on.
func (it *intakeTest) adopted() model.IntakeCandidate {
	it.Helper()
	c := it.pitch()
	return it.ok(c.Task.ID, "sam", "POST", "/api/v1/tasks/"+c.Task.ID+"/assign", nil)
}

// atGate2 takes an adopted or returned idea to an open Gate 2 with findings.
func (it *intakeTest) atGate2(c model.IntakeCandidate) model.IntakeCandidate {
	it.Helper()
	id, idea := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID
	if len(c.Gates) == 0 {
		it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/selection", nil)
	}
	it.ok(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-01", "summary": "fits"})
	it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate1", map[string]any{"value": "yes"})
	return it.ok(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-02", "findings": []string{"a dam list exists"}})
}

func proposal(key string) *model.LaunchProposal {
	return &model.LaunchProposal{Key: key, Name: "Rivers", Lead: "sam",
		Crew:      []model.ProposedMember{{Actor: "sam", Role: "science-lead"}, {Actor: "ada", Role: "reporter"}},
		ReviewDue: "2027-02-01", PublicationDue: "2027-03-01"}
}

// editorial is an idea both approvers are asked about, proposing key.
func (it *intakeTest) editorial(key string) model.IntakeCandidate {
	it.Helper()
	c := it.atGate2(it.adopted())
	return it.ok(c.Task.ID, "sam", "POST", "/api/v1/intake/"+c.Task.ID+"/gate2",
		model.Gate2Input{Picked: "accept", Proposal: proposal(key)})
}

// signOff is the row of lane on the current dossier.
func (it *intakeTest) signOff(c model.IntakeCandidate, lane string) model.Approval {
	it.Helper()
	for _, a := range c.Approvals {
		if a.Lane == "editorial/"+lane && a.SubjectRevision == c.Revision {
			return a
		}
	}
	it.Fatalf("no %s sign-off at %s among %+v", lane, c.Revision, c.Approvals)
	return model.Approval{}
}

func (it *intakeTest) decide(c model.IntakeCandidate, who, lane, verdict, note string) *httptest.ResponseRecorder {
	it.Helper()
	return it.do(who, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, lane).ID),
		model.DecideApprovalInput{Verdict: verdict, Note: note, Revision: c.Revision})
}

// decided is a decide that has to succeed.
func (it *intakeTest) decided(c model.IntakeCandidate, who, lane, verdict, note string) model.DecideApprovalResponse {
	it.Helper()
	var out model.DecideApprovalResponse
	decodeBody(it.T, it.decide(c, who, lane, verdict, note), http.StatusOK, &out)
	return out
}

func (it *intakeTest) getInto(path string, v any) {
	it.Helper()
	decodeBody(it.T, it.do("rob", "GET", path, nil), http.StatusOK, v)
}

// TestIdeaBecomesAProject walks one idea all the way.
func TestIdeaBecomesAProject(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)

	c := it.pitch()
	id, idea := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID
	it.at(c, model.IntakeIdea, model.StepAdopt)
	if c.Round != 1 || c.Gates == nil || c.Approvals == nil || len(c.Facts) != 1 || c.Facts[0].Type != "idea.shared" ||
		c.Facts[0].Actor != "ada" || c.Revision != c.Facts[0].Revision {
		t.Fatalf("shared idea = %+v", c)
	}
	var list model.IntakeListResponse
	it.getInto("/api/v1/intake", &list)
	if len(list.Candidates) != 1 || list.Candidates[0].Task.ID != id {
		t.Fatalf("list = %+v", list)
	}

	c = it.ok(id, "ada", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "sam"})
	it.at(c, model.IntakeSelection, model.StepStartSelection)
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/selection", nil)
	it.at(c, model.IntakeSelection, model.StepLitmus)
	if len(c.Gates) != 1 || c.Gate1 == nil || c.Gate1.Key != "gate1" || c.Gate1.Answer != nil {
		t.Fatalf("Selection poses %+v, want one open gate1", c.Gates)
	}
	c = it.ok(id, "rob", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-01", "summary": "fits"})
	it.at(c, model.IntakeSelection, model.StepGate1)
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate1", map[string]any{"value": "unsure", "notes": "ask Rob"})
	it.at(c, model.IntakeSelection, model.StepGate1)
	if len(c.Gates) != 2 || c.Gates[0].Answer.Value != "unsure" || c.Gates[0].Answer.Notes != "ask Rob" ||
		c.Gates[0].DecidedBy != "sam" || c.Gate1.Key != "gate1-2" || c.Idea.Intake.PreResearchAuthorized {
		t.Fatalf("after unsure: %+v", c.Gates)
	}
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate1", map[string]any{"value": "yes"})
	it.at(c, model.IntakeSelection, model.StepPreResearch)
	if !c.Idea.Intake.PreResearchAuthorized || c.Gate2 == nil || c.Gate2.Answer != nil {
		t.Fatalf("after yes: %+v", c)
	}
	c = it.ok(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-02", "findings": []string{"x"}})
	it.at(c, model.IntakeSelection, model.StepGate2)
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", map[string]any{"picked": "park", "notes": "next month"})
	it.at(c, model.IntakeSelection, model.StepGate2)
	if c.Idea.Intake.Decision != "park" || c.Gate2.Key != "gate2-2" {
		t.Fatalf("after park: %+v", c)
	}
	c = it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2",
		model.Gate2Input{Picked: "narrow", Notes: "only dams after 1990", Proposal: proposal("rivers")})
	it.at(c, model.IntakeEditorial, model.StepSignOff)
	if c.Idea.Intake.Decision != "narrow" || c.Idea.Proposal == nil || c.Idea.Proposal.Key != "RIVERS" || len(c.Approvals) != 2 {
		t.Fatalf("after narrow: %+v", c)
	}
	for _, a := range c.Approvals {
		if a.State != "awaiting" || a.SubjectRevision != c.Revision || a.RequiredRole == nil {
			t.Errorf("sign-off = %+v, want awaiting at %s", a, c.Revision)
		}
	}

	if out := it.decided(c, "edda", "editor", "approve", ""); out.PromotedTo != "" {
		t.Fatalf("one sign-off promoted to %q", out.PromotedTo)
	}
	it.at(it.get(id), model.IntakeEditorial, model.StepSignOff)
	if out := it.decided(c, "sig", "science-lead", "approve", "good"); out.PromotedTo != "rivers" {
		t.Fatalf("second sign-off promoted to %q, want rivers", out.PromotedTo)
	}

	revision := c.Revision
	c = it.get(id)
	it.at(c, model.IntakePromoted, model.StepDone)
	if c.PromotedTo != "rivers" || c.Revision != revision || c.Task.State != "merged" || !c.Task.Closed {
		t.Fatalf("promoted = %+v", c)
	}
	it.checkProject(id)

	// The record stays, and nothing more is written to it.
	const kept = "cannot change any more"
	it.refused(id, "ada", "PATCH", idea, map[string]any{"title": "x"}, 409, kept)
	it.refused(id, "ada", "DELETE", idea, nil, 409, kept)
	it.refused(id, "sam", "DELETE", idea, nil, 409, kept)
	it.refused(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-01"}, 409, kept)
	it.refused(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-01"}, 409, kept)
	it.refused(id, "sam", "POST", idea+"/sources", map[string]any{"name": "n", "type": "link", "status": "draft"}, 409, kept)
	it.refused(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "rob"}, 409, kept)
	it.refused(id, "admin", "POST", "/api/v1/tasks/"+id+"/unassign", nil, 409, kept)
	it.refused(id, "sam", "POST", "/api/v1/intake/"+id+"/selection", nil, 409, kept)
	it.refused(id, "sam", "POST", "/api/v1/intake/"+id+"/gate1", map[string]any{"value": "yes"}, 409, kept)
	it.refused(id, "sam", "PUT", "/api/v1/intake/"+id+"/proposal", proposal("OTHER"), 409, kept)
	it.refused(id, "sam", "POST", "/api/v1/intake/"+id+"/close", map[string]any{"reason": "x"}, 409, kept)
	if rr := it.do("sig", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", it.signOff(c, "editor").ID),
		model.DecideApprovalInput{Verdict: "reject", Note: "n", Revision: revision}); rr.Code != http.StatusConflict {
		t.Errorf("deciding after promotion = %d %s, want 409", rr.Code, rr.Body)
	}

	metrics := doReq(t, it.metrics, "GET", "/metrics", "", nil).Body.String()
	for action, n := range map[string]int{"captured": 1, "adopted": 1, "selection_started": 1, "gate1_recorded": 2,
		"gate2_recorded": 2, "proposal_changed": 0, "sent_back": 0, "promoted": 1, "killed": 0} {
		if want := fmt.Sprintf("worklode_intake_flow_total{action=%q} %d\n", action, n); !strings.Contains(metrics, want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}

// checkProject checks everything promotion has to create for proposal("rivers").
func (it *intakeTest) checkProject(task string) {
	it.Helper()
	ctx := it.Context()
	p, err := it.st.GetProject(ctx, "rivers")
	if err != nil {
		it.Fatalf("get project: %v", err)
	}
	if p.Key != "RIVERS" || p.Name != "Rivers" || p.Labels["kind"] != "sunstone-story" || p.Horizon != "bounded" {
		it.Errorf("project = %+v", p)
	}
	var edges int
	it.scan(&edges, `SELECT count(*) FROM entity_edges WHERE rel = 'seeded_by' AND from_kind = 'project'
		AND from_id = 'rivers' AND to_kind = 'task' AND to_id = $1`, task)
	if edges != 1 {
		it.Errorf("seeded_by edges = %d, want 1", edges)
	}
	var flow string
	it.scan(&flow, `SELECT approval_flow -> 'flow' ->> 'name' FROM projects WHERE id = 'rivers'`)
	if flow != "story" {
		it.Errorf("flow snapshot = %q, want story", flow)
	}

	ms, err := it.st.ListMilestones(ctx, "rivers")
	if err != nil || len(ms) != 2 {
		it.Fatalf("milestones = %+v, %v; want 2", ms, err)
	}
	if ms[0].Title != "Internal review" || ms[0].DueOn != "2027-02-01" ||
		ms[1].Title != "Publication" || ms[1].DueOn != "2027-03-01" {
		it.Errorf("milestones = %+v", ms)
	}
	var names, lanes string
	it.scan(&names, `SELECT string_agg(name, ', ' ORDER BY name) FROM deliverables WHERE project_id = 'rivers'`)
	if names != "Dataset / data product, Methodology, Reproducible analysis, Scientific report, Story + social" {
		it.Errorf("deliverables = %s", names)
	}
	it.scan(&lanes, `SELECT string_agg(a.lane, ' ' ORDER BY a.lane) FROM approvals a JOIN deliverables d ON d.id = a.entity_id
		WHERE a.entity_kind = 'deliverable' AND d.project_id = 'rivers' AND a.state = 'awaiting' AND a.subject_revision = ''`)
	if len(strings.Fields(lanes)) != 10 {
		it.Errorf("awaiting lanes = %s, want 10", lanes)
	}

	crew, err := it.st.ListParticipants(ctx, "rivers")
	if err != nil {
		it.Fatal(err)
	}
	var got []string
	for _, m := range crew {
		got = append(got, fmt.Sprintf("%s/%v/%v", m.ActorID, m.Roles, m.IsLead))
	}
	slices.Sort(got)
	if want := []string{"ada/[reporter]/false", "sam/[science-lead]/true"}; !slices.Equal(got, want) {
		it.Errorf("crew = %v, want %v", got, want)
	}
	if n := len(storeEventsOfType(it.T, it.st, "intake.promoted", 1)); n != 1 {
		it.Errorf("intake.promoted events = %d, want 1", n)
	}
}

func (it *intakeTest) scan(dst any, query string, args ...any) {
	it.Helper()
	if err := it.st.Tx(it.Context(), func(tx *sql.Tx) error {
		return tx.QueryRow(query, args...).Scan(dst)
	}); err != nil {
		it.Fatalf("%s: %v", query, err)
	}
}

// TestSelectionRefusals takes one idea through Selection and, at each step,
// tries what does not belong there yet or belongs to somebody else.
func TestSelectionRefusals(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.pitch()
	id, idea, intake := c.Task.ID, "/api/v1/ideas/"+c.Idea.ID, "/api/v1/intake/"+c.Task.ID
	yes := map[string]any{"value": "yes"}

	// Nobody has adopted it, and an agent cannot by starting.
	it.refused(id, "bot", "POST", intake+"/selection", nil, 409, "Nobody has adopted this idea yet")
	it.refused(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "bot"}, 422, "not a person")
	it.refused(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "nobody"}, 422, "not a person")
	it.refused(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-02"}, 409, "Pre-research starts when Gate 1")

	it.ok(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", nil)
	it.refused(id, "rob", "POST", "/api/v1/tasks/"+id+"/assign", nil, 403, "sam adopted this idea")
	it.refused(id, "rob", "POST", "/api/v1/tasks/"+id+"/unassign", nil, 403, "sam adopted this idea")
	it.refused(id, "rob", "POST", intake+"/selection", nil, 403, "only sam can do this")
	it.refused(id, "sam", "POST", intake+"/gate1", yes, 409, "Selection has not started yet")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop"}, 409, "Selection has not started yet")
	it.refused(id, "sam", "POST", intake+"/close", map[string]any{"reason": "no"}, 409, "sent back")

	it.ok(id, "sam", "POST", intake+"/selection", nil)
	it.refused(id, "sam", "POST", intake+"/selection", nil, 409, "already started")
	it.refused(id, "sam", "POST", "/api/v1/tasks/"+id+"/unassign", nil, 409, "Assign it to another person instead")
	it.refused(id, "sam", "POST", intake+"/gate1", yes, 409, "Record a litmus test for this round")
	it.refused(id, "sam", "POST", intake+"/gate1", map[string]any{"value": "maybe"}, 422, "yes, no or unsure")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop"}, 409, "Gate 1 comes first")
	it.refused(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-02"}, 409, "Pre-research starts when Gate 1")
	it.refused(id, "ada", "DELETE", idea, nil, 409, "Selection has started")
	it.refused(id, "rob", "DELETE", idea, nil, 403, "Only the author")

	it.ok(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-01"})
	it.refused(id, "rob", "POST", intake+"/gate1", yes, 403, "only sam can do this")
	it.refused(id, "ada", "POST", intake+"/gate1", yes, 403, "only sam can do this")
	it.refused(id, "admin", "POST", intake+"/gate1", yes, 403, "only sam can do this")
	it.refused(id, "bot", "POST", intake+"/gate1", yes, 403, "only sam can do this")
	it.ok(id, "sam", "POST", intake+"/gate1", yes)
	it.refused(id, "sam", "POST", intake+"/gate1", yes, 409, "already recorded")
	it.refused(id, "sam", "PUT", intake+"/proposal", proposal("RIVERS"), 409, "part of Gate 2")

	accept := model.Gate2Input{Picked: "accept", Proposal: proposal("RIVERS")}
	it.refused(id, "sam", "POST", intake+"/gate2", accept, 409, "Record the pre-research findings")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop"}, 409, "Record the pre-research findings")
	it.ok(id, "sam", "PUT", idea+"/pre-research", map[string]any{"date": "2026-10-02"})
	it.refused(id, "rob", "POST", intake+"/gate2", accept, 403, "only sam can do this")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "go"}, 422, "accept, narrow, park or stop")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "accept"}, 422, "Describe the project")
	it.refused(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "narrow", Proposal: proposal("RIVERS")}, 422, "narrowed question")

	// Stop ends it, and the record stays.
	c = it.ok(id, "sam", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop", Notes: "no data"})
	it.at(c, model.IntakeKilled, model.StepDone)
	if c.Task.State != "abandoned" || len(c.Gates) != 2 || c.Idea.Intake.Decision != "stop" {
		t.Fatalf("stopped = %+v", c)
	}
	const kept = "This idea was stopped"
	it.refused(id, "ada", "PATCH", idea, map[string]any{"title": "x"}, 409, kept)
	it.refused(id, "ada", "DELETE", idea, nil, 409, kept)
	it.refused(id, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-10-01"}, 409, kept)
	it.refused(id, "sam", "POST", intake+"/gate2", accept, 409, kept)
	it.refused(id, "admin", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "rob"}, 409, kept)

	wantErr(t, it.do("sam", "GET", "/api/v1/intake/IN-999", nil), http.StatusNotFound, "")
	wantErr(t, it.do("sam", "POST", "/api/v1/intake/IN-999/selection", nil), http.StatusNotFound, "")
}

// TestProposalIsChecked sends Gate 2 each project that could not be created.
func TestProposalIsChecked(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	createProject(t, it.st, "taken")
	c := it.atGate2(it.adopted())
	for _, tc := range []struct {
		change func(p *model.LaunchProposal)
		code   int
		msg    string
	}{
		{func(p *model.LaunchProposal) { p.Key = "r i" }, 422, "2 to 10 capital letters"},
		{func(p *model.LaunchProposal) { p.Key = "" }, 422, "2 to 10 capital letters"},
		{func(p *model.LaunchProposal) { p.Key = "REQ" }, 422, "reserved"},
		{func(p *model.LaunchProposal) { p.Key = "TAKEN" }, 409, "already uses the key TAKEN"},
		{func(p *model.LaunchProposal) { p.Name = " " }, 422, "name"},
		{func(p *model.LaunchProposal) { p.Lead = "" }, 422, "leads the project"},
		{func(p *model.LaunchProposal) { p.Lead = "bot" }, 422, "not a person"},
		{func(p *model.LaunchProposal) { p.Crew[1].Actor = "ghost" }, 422, "not a person"},
		{func(p *model.LaunchProposal) { p.Crew[1].Role = "wizard" }, 422, "not a Crew role"},
		{func(p *model.LaunchProposal) { p.Crew[1] = p.Crew[0] }, 422, "named twice"},
		{func(p *model.LaunchProposal) { p.ReviewDue = "" }, 422, "internal review"},
		{func(p *model.LaunchProposal) { p.PublicationDue = "1 March" }, 422, "publication as YYYY-MM-DD"},
		{func(p *model.LaunchProposal) { p.PublicationDue = "2027-01-01" }, 422, "cannot come before"},
	} {
		p := proposal("RIVERS")
		tc.change(p)
		it.refused(c.Task.ID, "sam", "POST", "/api/v1/intake/"+c.Task.ID+"/gate2",
			model.Gate2Input{Picked: "accept", Proposal: p}, tc.code, tc.msg)
	}
}

// TestIntakeTaskHasNoSideDoors tries every ordinary task, decision, sign-off
// and reference route on an idea in Selection and in Editorial Evaluation.
func TestIntakeTaskHasNoSideDoors(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	other := createTaskViaAPI(t, it.h, it.tokens["admin"], map[string]any{
		"project": "intake", "title": "Other work", "priority": "high", "kind": "chore"})["id"].(string)
	const intakeOnly = "is an idea in intake"

	for _, c := range []model.IntakeCandidate{it.atGate2(it.adopted()), it.editorial("RIVERS")} {
		id, task := c.Task.ID, "/api/v1/tasks/"+c.Task.ID
		gate := c.Gates[len(c.Gates)-1].Key
		doors := []struct {
			method, path string
			body         any
		}{
			{"POST", task + "/decisions", map[string]any{"key": "x", "question": "q", "response_type": "yes_no"}},
			{"POST", task + "/decisions", map[string]any{"key": "gate2-9", "group": "gate2", "question": "q", "response_type": "yes_no"}},
			{"POST", task + "/decisions/" + gate + "/decide", map[string]any{"picked": []string{"accept"}}},
			{"PATCH", task, map[string]any{"title": "x"}},
			{"PATCH", task, map[string]any{"body": "x"}},
			{"PATCH", task, map[string]any{"priority": "high"}},
			{"PUT", task + "/skills", map[string]any{"skills": []string{}}},
			{"POST", task + "/reviewers", map[string]any{"reviewers": []string{"rob"}}},
			{"POST", task + "/checklist", map[string]any{"title": "a", "checked": true}},
			{"POST", task + "/decompose", map[string]any{"into": []string{"a", "b"}}},
			{"POST", task + "/state", map[string]any{"state": "merged"}},
			{"POST", task + "/abandon", nil},
			{"POST", task + "/complete", map[string]any{"message": "done"}},
			{"DELETE", task, map[string]any{"justification": "x"}},
			{"POST", task + "/claim", map[string]any{"worktree": "w"}},
			{"POST", task + "/start", nil},
			{"POST", task + "/instructions", map[string]any{"body": "x"}},
			{"POST", task + "/edges", map[string]any{"to": other, "type": "buildDependsOn"}},
			{"POST", task + "/edges", map[string]any{"to": other, "type": "childOf"}},
			{"POST", "/api/v1/tasks/" + other + "/edges", map[string]any{"to": id, "type": "childOf"}},
			{"POST", "/api/v1/tasks", map[string]any{"project": "intake", "title": "t", "priority": "low", "kind": "chore", "parent": id}},
			{"POST", "/api/v1/approvals", map[string]any{"entity_kind": "task", "entity_id": id, "lane": "editorial/editor", "revision": c.Revision, "actor": "sam"}},
			{"POST", "/api/v1/approvals", map[string]any{"entity_kind": "task", "entity_id": id}},
			{"POST", "/api/v1/references", map[string]any{"from_kind": "project", "from": "intake", "to_kind": "task", "to": id, "rel": "seeded_by"}},
			{"POST", "/api/v1/refs/rename", map[string]any{"from": id, "to": "INTAKE-900"}},
		}
		for _, d := range doors {
			// sam adopted the idea and admin may do anything an administrator
			// can: neither gets past the gates here.
			for _, who := range []string{"sam", "admin"} {
				before := it.get(id)
				rr := it.do(who, d.method, d.path, d.body)
				if rr.Code == http.StatusForbidden && who == "sam" && !strings.Contains(errorText(rr), intakeOnly) {
					continue // the route itself is an administrator's
				}
				if rr.Code/100 != 4 || rr.Code == http.StatusNotFound || rr.Code == http.StatusBadRequest {
					t.Errorf("%s %s %s %v = %d %s, want a refusal", who, d.method, d.path, d.body, rr.Code, rr.Body)
				} else if !strings.Contains(errorText(rr), intakeOnly) && !strings.Contains(errorText(rr), "it becomes a project when") {
					t.Errorf("%s %s %s %v = %d %s, want it to say %q", who, d.method, d.path, d.body, rr.Code, rr.Body, intakeOnly)
				}
				after := it.get(id)
				if a, b := asJSON(t, before), asJSON(t, after); a != b {
					t.Fatalf("%s %s %s changed the idea:\n%s\n%s", who, d.method, d.path, a, b)
				}
			}
		}
		rr := it.do("sam", "POST", "/api/v1/tasks/claim-next", map[string]any{"project": "intake", "worktree": "w", "kind": "design"})
		if strings.Contains(rr.Body.String(), id) {
			t.Errorf("claim-next handed out %s, want no idea in intake", rr.Body)
		}
		// A gate that is still open cannot be reworded either.
		if c.Phase == model.IntakeSelection {
			it.refused(id, "sam", "PATCH", task+"/decisions/"+gate, map[string]any{"question": "Really?"}, 409, intakeOnly)
		}
	}

	// A stopped idea stays stopped.
	c := it.atGate2(it.adopted())
	id := c.Task.ID
	it.ok(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "stop"})
	it.refused(id, "admin", "POST", "/api/v1/tasks/"+id+"/reopen", nil, 409, intakeOnly)
	it.refused(id, "admin", "DELETE", "/api/v1/tasks/"+id, map[string]any{"justification": "x"}, 409, intakeOnly)

	// A deleted one stays deleted, unless its idea comes back too.
	c = it.pitch()
	if rr := it.do("ada", "DELETE", "/api/v1/ideas/"+c.Idea.ID, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("delete idea = %d %s", rr.Code, rr.Body)
	}
	if rr := it.do("admin", "POST", "/api/v1/tasks/"+c.Task.ID+"/undelete", nil); rr.Code != http.StatusConflict {
		t.Errorf("undelete = %d %s, want 409", rr.Code, rr.Body)
	}
	if rr := it.do("sam", "GET", "/api/v1/intake/"+c.Task.ID, nil); rr.Code != http.StatusNotFound {
		t.Errorf("deleted candidate = %d, want 404", rr.Code)
	}

	// Ordinary work is untouched: it may wait for an idea, and is assigned,
	// decided on and closed as before.
	c = it.pitch()
	for _, d := range []struct {
		path string
		body any
	}{
		{"/assign", map[string]any{"assignee": "rob"}},
		{"/assign", map[string]any{"assignee": "sam"}},
		{"/unassign", nil},
		{"/decisions", map[string]any{"key": "x", "question": "q", "response_type": "yes_no"}},
		{"/decisions/x/decide", map[string]any{"value": "yes"}},
		{"/edges", map[string]any{"to": c.Task.ID, "type": "buildDependsOn"}},
		{"/abandon", nil},
	} {
		if rr := it.do("rob", "POST", "/api/v1/tasks/"+other+d.path, d.body); rr.Code/100 != 2 {
			t.Errorf("POST %s on an ordinary task = %d %s, want it to work as before", d.path, rr.Code, rr.Body)
		}
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAdoptingJoinsTheIntakeCrew: whoever takes an idea on needs nobody to add
// them to the intake project first, and the Crew says they are there.
func TestAdoptingJoinsTheIntakeCrew(t *testing.T) {
	it := newIntakeTest(t)
	c := it.pitch()
	onCrew := func() bool {
		return strings.Contains(it.do("sam", "GET", "/api/v1/projects/"+c.Task.Project+"/participants", nil).Body.String(), `"edda"`)
	}
	if onCrew() {
		t.Fatal("edda is on the intake Crew before they adopt anything")
	}
	it.ok(c.Task.ID, "edda", "POST", "/api/v1/tasks/"+c.Task.ID+"/assign", nil)
	if !onCrew() {
		t.Error("edda adopted an idea and is not on the intake Crew")
	}
}

// TestDeletedIdeaFreesItsAdopter: an idea that is gone keeps nobody on the
// intake Crew.
func TestDeletedIdeaFreesItsAdopter(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.pitch()
	it.ok(c.Task.ID, "edda", "POST", "/api/v1/tasks/"+c.Task.ID+"/assign", nil)
	leave := "/api/v1/projects/" + c.Task.Project + "/participants/edda"
	if rr := it.do("edda", "DELETE", leave, nil); rr.Code/100 != 4 {
		t.Fatalf("edda leaves with an idea in hand = %d: %s", rr.Code, rr.Body)
	}
	if rr := it.do("ada", "DELETE", "/api/v1/ideas/"+c.Idea.ID, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("delete the idea = %d: %s", rr.Code, rr.Body)
	}
	if rr := it.do("edda", "DELETE", leave, nil); rr.Code/100 != 2 {
		t.Errorf("edda leaves after the idea is gone = %d: %s", rr.Code, rr.Body)
	}
}

// TestStartingSelectionAdopts: a person's own pitch needs no adoption first
// (WL-REQ-125), so whoever starts Selection has taken it on. An AI's does.
func TestStartingSelectionAdopts(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.pitch()
	c = it.ok(c.Task.ID, "ada", "POST", "/api/v1/intake/"+c.Task.ID+"/selection", nil)
	it.at(c, model.IntakeSelection, model.StepLitmus)
	if c.Task.Assignee != "ada" {
		t.Errorf("adopter = %q, want ada", c.Task.Assignee)
	}

	i := decodeIdea(t, it.do("bot", "POST", "/api/v1/ideas",
		map[string]any{"title": "Lakes", "body": "Which ones shrink?", "type": "general"}), http.StatusCreated)
	i = decodeIdea(t, it.do("bot", "POST", "/api/v1/ideas/"+i.ID+"/share", nil), http.StatusOK)
	it.refused(i.Task, "ada", "POST", "/api/v1/intake/"+i.Task+"/selection", nil, 409, "Nobody has adopted this idea yet")
	it.ok(i.Task, "ada", "POST", "/api/v1/tasks/"+i.Task+"/assign", nil)
	it.ok(i.Task, "ada", "POST", "/api/v1/intake/"+i.Task+"/selection", nil)
}

// TestAdoptingSeveralAtOnce: one person takes on ideas at the same moment, and
// none of them trips over the Crew row another one adds.
func TestAdoptingSeveralAtOnce(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	ids := make([]string, 8)
	for i := range ids {
		ids[i] = it.pitch().Task.ID
	}
	codes := make([]*httptest.ResponseRecorder, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			path := "/api/v1/tasks/" + id + "/assign"
			if i%2 == 1 {
				path = "/api/v1/intake/" + id + "/selection"
			}
			codes[i] = it.do("edda", "POST", path, nil)
		})
	}
	wg.Wait()
	for i, rr := range codes {
		if rr.Code/100 != 2 || it.get(ids[i]).Task.Assignee != "edda" {
			t.Errorf("idea %d = %d %s", i, rr.Code, rr.Body)
		}
	}
}

// TestRejectingRoleMayClose: the next move belongs to the role that sent the
// idea back (WL-REQ-1609), beside the adopter.
func TestRejectingRoleMayClose(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	closing, why := "/api/v1/intake/"+c.Task.ID+"/close", map[string]any{"reason": "No data."}
	it.refused(c.Task.ID, "edda", "POST", closing, why, 403, "adopted this idea")
	it.decided(c, "edda", "editor", "reject", "Too wide.")
	it.refused(c.Task.ID, "sig", "POST", closing, why, 403, "adopted this idea")
	it.refused(c.Task.ID, "rob", "POST", closing, why, 403, "adopted this idea")
	it.refused(c.Task.ID, "edda", "POST", closing, map[string]any{"reason": " "}, 422, "Say why")
	c = it.ok(c.Task.ID, "edda", "POST", closing, why)
	it.at(c, model.IntakeKilled, model.StepDone)
	if c.Ended == nil || c.Ended.By != "edda" {
		t.Errorf("ended = %+v", c.Ended)
	}
}

// signers is who can still give each editorial sign-off, by lane.
func signers(c model.IntakeCandidate) map[string][]string {
	out := map[string][]string{}
	for _, l := range c.Signers {
		out[strings.TrimPrefix(l.Lane, "editorial/")] = []string{}
		for _, p := range l.People {
			out[strings.TrimPrefix(l.Lane, "editorial/")] = append(out[strings.TrimPrefix(l.Lane, "editorial/")], p.Actor)
		}
	}
	return out
}

// TestWhoCanStillSign: from the pitch on, an idea names the people who could
// sign it off, and whoever takes part in it drops out.
func TestWhoCanStillSign(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	want := func(c model.IntakeCandidate, editor, lead []string) {
		t.Helper()
		if got := signers(c); !slices.Equal(got["editor"], editor) || !slices.Equal(got["science-lead"], lead) {
			t.Fatalf("signers = %v, want editor %v and science lead %v", got, editor, lead)
		}
	}
	c := it.pitch()
	want(c, []string{"both", "edda"}, []string{"both", "sig"})
	if c.Signers[0].Role != "editors" || c.Signers[0].People[0].DisplayName != "both" {
		t.Errorf("signers = %+v, want the role and a name", c.Signers)
	}
	id := c.Task.ID
	// The one who adopts it cannot sign it off, whatever their login says.
	c = it.ok(id, "both", "POST", "/api/v1/tasks/"+id+"/assign", nil)
	want(c, []string{"edda"}, []string{"sig"})
	it.ok(id, "both", "POST", "/api/v1/intake/"+id+"/selection", nil)
	// An act answers with them too, and the list has them for every idea.
	var out model.IntakeCandidate
	decodeBody(t, it.do("both", "POST", "/api/v1/intake/"+id+"/gate1", map[string]any{"value": "no"}), http.StatusOK, &out)
	want(out, []string{"edda"}, []string{"sig"})
	var all model.IntakeListResponse
	it.getInto("/api/v1/intake", &all)
	want(all.Candidates[0], []string{"edda"}, []string{"sig"})
	// Having answered a gate counts after handing the idea on.
	c = it.ok(id, "both", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "sam"})
	want(c, []string{"edda"}, []string{"sig"})

	// A sign-off that is given needs nobody any more, and its giver is out of the other.
	e := it.editorial("RIVERS")
	want(e, []string{"both", "edda"}, []string{"both", "sig"})
	it.decided(e, "both", "editor", "approve", "")
	e = it.get(e.Task.ID)
	if got := signers(e); got["editor"] != nil || !slices.Equal(got["science-lead"], []string{"sig"}) {
		t.Errorf("signers after the first sign-off = %v", got)
	}
	it.decided(e, "sig", "science-lead", "approve", "")
	if e = it.get(e.Task.ID); e.Signers == nil || len(e.Signers) != 0 {
		t.Errorf("signers of a promoted idea = %+v, want none", e.Signers)
	}
}

// TestDossierApprovalOpensTheDossier: a sign-off covers the whole dossier, so
// the approval queue leads to it and not to the intake task, which shows only
// the pitch.
func TestDossierApprovalOpensTheDossier(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	want := "/ideas/" + c.Idea.ID + "/intake"
	var queue model.ApprovalListResponse
	it.getInto("/api/v1/approvals", &queue)
	if len(queue.Approvals) != 2 {
		t.Fatalf("approvals = %+v, want the two editorial ones", queue.Approvals)
	}
	for _, a := range queue.Approvals {
		if a.URL != want {
			t.Errorf("%s opens %q, want %q", a.Lane, a.URL, want)
		}
		var detail model.ApprovalDetail
		it.getInto(fmt.Sprintf("/api/v1/approvals/%d", a.ID), &detail)
		if detail.URL != want {
			t.Errorf("approval %d opens %q, want %q", a.ID, detail.URL, want)
		}
	}
}

// TestEndedIdeaSaysWhy: both ways to end an idea keep who, when and why.
func TestEndedIdeaSaysWhy(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.atGate2(it.adopted())
	if c.Ended != nil {
		t.Errorf("a running idea ended: %+v", c.Ended)
	}
	c = it.ok(c.Task.ID, "sam", "POST", "/api/v1/intake/"+c.Task.ID+"/gate2", model.Gate2Input{Picked: "stop", Notes: "No data before 2010."})
	if c.Ended == nil || c.Ended.By != "sam" || c.Ended.At.IsZero() || c.Ended.Reason != "No data before 2010." {
		t.Errorf("ended by a stop = %+v", c.Ended)
	}

	c = it.editorial("RIVERS")
	it.decided(c, "edda", "editor", "reject", "Too wide.")
	c = it.ok(c.Task.ID, "sam", "POST", "/api/v1/intake/"+c.Task.ID+"/close", map[string]any{"reason": "Nobody has time for a new round."})
	if c.Ended == nil || c.Ended.By != "sam" || c.Ended.At.IsZero() || c.Ended.Reason != "Nobody has time for a new round." {
		t.Errorf("ended by a close = %+v", c.Ended)
	}

	c = it.editorial("DAMS")
	it.decided(c, "edda", "editor", "approve", "")
	it.decided(c, "sig", "science-lead", "approve", "")
	if c = it.get(c.Task.ID); c.Phase != model.IntakePromoted || c.Ended != nil {
		t.Errorf("a promoted idea = %s, ended %+v", c.Phase, c.Ended)
	}
}

// TestFindingsKeepTheirRound: what an earlier pass through Selection found is
// told from what this one found.
func TestFindingsKeepTheirRound(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	c := it.editorial("RIVERS")
	it.decided(c, "edda", "editor", "reject", "Too wide.")
	idea := "/api/v1/ideas/" + c.Idea.ID
	var research model.PreResearch
	it.getInto(idea+"/pre-research", &research)
	if research.Round != 1 || research.Date != "2026-10-02" || it.get(c.Task.ID).Round != 2 {
		t.Errorf("pre-research after a rejection = %+v, want round 1", research)
	}
	// An older date does not hide the newer round.
	it.ok(c.Task.ID, "sam", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-09-01", "summary": "narrower"})
	var tests model.LitmusTestListResponse
	it.getInto(idea+"/litmus-tests", &tests)
	if l := tests.LitmusTests; len(l) != 2 || l[0].Round != 2 || l[0].Summary != "narrower" || l[1].Round != 1 {
		t.Errorf("litmus tests = %+v, want round 2 before round 1", l)
	}
}

// TestIntakeRefusalsNamePeople: a refusal calls people what they are called.
func TestIntakeRefusalsNamePeople(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	for id, name := range map[string]string{"sam": "Sam Vik", "ada": "Ada Lind"} {
		if err := it.st.UpsertHumanActor(t.Context(), id, name, false, "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	c := it.adopted()
	id := c.Task.ID
	it.refused(id, "rob", "POST", "/api/v1/intake/"+id+"/selection", nil, 403, "Sam Vik adopted this idea, so only Sam Vik can do this.")
	it.refused(id, "rob", "POST", "/api/v1/tasks/"+id+"/assign", nil, 403, "Only Sam Vik or an administrator")
	it.refused(id, "sam", "POST", "/api/v1/tasks/"+id+"/assign", map[string]any{"assignee": "bot"}, 422, `"Bot" is not a person`)
	it.atGate2(c)
	twice := proposal("RIVERS")
	twice.Crew = append(twice.Crew, twice.Crew[1])
	it.refused(id, "sam", "POST", "/api/v1/intake/"+id+"/gate2", model.Gate2Input{Picked: "accept", Proposal: twice}, 422, "Ada Lind is named twice")
}
