package api_test

import (
	"database/sql"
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

// These tests walk an investigation from its approved launch to its close
// through the API (WL-REQ-1602, WL-REQ-1605).

// investigation is one project that came from an idea, with its Crew's tokens.
type investigation struct {
	t        *testing.T
	st       *store.Store
	h, admin http.Handler
	alice    string // an administrator who is not on the Crew
	tokens   map[string]string
	pieces   map[string]string // deliverable name to id
}

const (
	pieceDataset     = "Dataset / data product"
	pieceAnalysis    = "Reproducible analysis"
	pieceMethodology = "Methodology"
	pieceReport      = "Scientific report"
	pieceStory       = "Story + social"
)

// newInvestigation builds what a promotion leaves behind: a project seeded by
// an idea's intake task, the story flow stamped on it, the flow's five
// deliverables, and a Crew of three with lena as lead.
func newInvestigation(t *testing.T) *investigation {
	t.Helper()
	st, h, admin, alice := newTestServerWithAdmin(t)
	return buildInvestigation(t, st, h, admin, alice)
}

// buildInvestigation builds the same project on a server of the caller's.
func buildInvestigation(t *testing.T, st *store.Store, h, admin http.Handler, alice string) *investigation {
	t.Helper()
	v := &investigation{t: t, st: st, h: h, admin: admin, alice: alice, tokens: map[string]string{}, pieces: map[string]string{}}
	if err := st.CreateProject(t.Context(), "intake", "Intake", "IN"); err != nil {
		t.Fatal(err)
	}
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, alice, map[string]any{"project": "intake", "title": "Who owns the water?", "priority": "medium", "kind": "feature"})
	for _, id := range []string{"lena", "dag", "mia"} {
		v.tokens[id] = humanToken(t, st, id, id, nil)
	}
	v.exec("seed", func(tx *sql.Tx, _ int64) error {
		if _, err := tx.Exec(`INSERT INTO ideas (id, author, title, type, task, shared_at, created_at, updated_at)
			VALUES ('idea-1', 'mia', 'Who owns the water?', 'story-pitch', 'IN-1', now(), now(), now())`); err != nil {
			return err
		}
		if err := store.SetProjectMetadata(tx, "proj", map[string]string{"kind": "sunstone-story"}, "bounded"); err != nil {
			return err
		}
		// Only a promotion may write this edge, so the store has no function for it
		_, err := tx.Exec(`INSERT INTO entity_edges (from_kind, from_id, to_kind, to_id, rel, created_at)
			VALUES ('project', 'proj', 'task', 'IN-1', 'seeded_by', now())`)
		return err
	})
	for id, lead := range map[string]bool{"lena": true, "dag": false, "mia": false} {
		v.want(http.StatusCreated, "POST", "/participants", alice, map[string]any{"actor": id, "lead": lead})
	}
	v.want(http.StatusOK, "POST", "/approval-flow", alice, model.ApplyApprovalFlowInput{Name: "story"})
	for _, name := range []string{pieceDataset, pieceAnalysis, pieceMethodology, pieceReport, pieceStory} {
		v.pieces[name] = createDeliverableNamed(t, h, alice, "proj", name)
	}
	return v
}

func (v *investigation) exec(ext string, fn func(tx *sql.Tx, eventID int64) error) {
	v.t.Helper()
	seedEvent(v.t, v.st, ext, fn)
}

func (v *investigation) do(method, path, token string, body any) *httptest.ResponseRecorder {
	v.t.Helper()
	return doReq(v.t, v.h, method, "/api/v1/projects/proj"+path, token, body)
}

// want performs a request and fails unless it answers with status; it returns
// the body.
func (v *investigation) want(status int, method, path, token string, body any) string {
	v.t.Helper()
	rr := v.do(method, path, token, body)
	if rr.Code != status {
		v.t.Fatalf("%s %s = %d, want %d: %s", method, path, rr.Code, status, rr.Body.String())
	}
	return rr.Body.String()
}

// refused is want for a refusal, which must also say each of the given things.
func (v *investigation) refused(status int, method, path, token string, body any, says ...string) {
	v.t.Helper()
	got := v.want(status, method, path, token, body)
	for _, s := range says {
		if !strings.Contains(got, s) {
			v.t.Errorf("%s %s refusal %s does not say %q", method, path, got, s)
		}
	}
}

func (v *investigation) enter(token, stage, notes string) model.ProjectStage {
	v.t.Helper()
	rr := v.do("POST", "/stage", token, model.EnterStageInput{Stage: stage, Notes: notes})
	if rr.Code != http.StatusOK {
		v.t.Fatalf("enter %s = %d: %s", stage, rr.Code, rr.Body.String())
	}
	var out model.ProjectStage
	decodeInto(v.t, rr, &out)
	if out.Stage != stage {
		v.t.Fatalf("entered %s, the answer says %q", stage, out.Stage)
	}
	return out
}

func (v *investigation) stage() model.ProjectStage {
	v.t.Helper()
	rr := v.do("GET", "/stage", v.alice, nil)
	if rr.Code != http.StatusOK {
		v.t.Fatalf("read stage = %d: %s", rr.Code, rr.Body.String())
	}
	var out model.ProjectStage
	decodeInto(v.t, rr, &out)
	return out
}

func (v *investigation) task(title string) string {
	v.t.Helper()
	rr := doReq(v.t, v.h, "POST", "/api/v1/tasks", v.alice, map[string]any{
		"project": "proj", "title": title, "priority": "medium", "kind": "feature"})
	if rr.Code != http.StatusCreated {
		v.t.Fatalf("create task = %d: %s", rr.Code, rr.Body.String())
	}
	return decodeMap(v.t, rr)["id"].(string)
}

// signedOff puts a first version of each deliverable up for sign-off as the
// Crew and approves it as everybody the flow asks; live also reports it
// published. What an earlier call did is not done twice.
func (v *investigation) signedOff(live bool, names ...string) {
	v.t.Helper()
	send := func(status int, method, path, token string, body, out any) {
		v.t.Helper()
		rr := doReq(v.t, v.h, method, "/api/v1"+path, token, body)
		if rr.Code != status {
			v.t.Fatalf("%s %s = %d, want %d: %s", method, path, rr.Code, status, rr.Body.String())
		}
		if out != nil {
			decodeInto(v.t, rr, out)
		}
	}
	for i, name := range names {
		path := "/deliverables/" + v.pieces[name]
		var d model.DeliverableDetail
		send(http.StatusOK, "GET", path, v.alice, nil, &d)
		if d.Version == "" {
			send(http.StatusCreated, "POST", path+"/versions", v.tokens["mia"], model.SubmitVersionInput{Ref: commit(i + 1)}, nil)
			var asked model.ApprovalListResponse
			send(http.StatusOK, "GET", "/approvals?state=awaiting&entity_kind=deliverable&entity_id="+v.pieces[name], v.alice, nil, &asked)
			for _, a := range asked.Approvals {
				role := *a.RequiredRole
				if v.tokens[role] == "" {
					v.tokens[role] = humanToken(v.t, v.st, role, role, []string{"user", role})
				}
				send(http.StatusOK, "POST", decidePath(a.ID)[len("/api/v1"):], v.tokens[role],
					model.DecideApprovalInput{Verdict: "approve", Revision: a.SubjectRevision}, nil)
			}
		}
		if live {
			send(http.StatusOK, "POST", path+"/report", v.tokens["mia"], model.ReportDeliverableInput{State: "published"}, nil)
		}
	}
}

// TestInvestigationWalk takes an approved launch through every stage to its
// close, and asks at each step what the lead may do next.
func TestInvestigationWalk(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena := v.tokens["lena"]

	at := v.stage()
	if at.Stage != "" || at.Next != "research" || at.NextBlocked != "" || at.NeedsReason || at.SeededBy != "IN-1" ||
		at.Lead != "lena" || at.Published || len(at.Deliverables) != 5 || len(at.History) != 0 || at.CloseBlocked == "" {
		t.Fatalf("approved launch = %+v", at)
	}

	v.enter(lena, "research", "")
	v.signedOff(false, pieceDataset, pieceAnalysis, pieceMethodology)
	if at = v.stage(); at.Next != "report" || at.NeedsReason || len(at.Unfinished) != 0 {
		t.Fatalf("finished Research = %+v", at)
	}
	v.enter(lena, "report", "")
	v.signedOff(false, pieceReport)
	v.enter(lena, "story", "")
	v.signedOff(false, pieceStory)

	// Everything is signed off, nothing is live.
	if at = v.stage(); at.Next != "distribution" || !strings.Contains(at.NextBlocked, pieceStory) || at.Published {
		t.Fatalf("unpublished Story = %+v", at)
	}
	v.refused(http.StatusConflict, "POST", "/stage", lena,
		model.EnterStageInput{Stage: "distribution", Notes: "we are in a hurry"}, "published first", pieceDataset)
	v.signedOff(true, pieceDataset, pieceAnalysis, pieceMethodology, pieceReport)
	v.refused(http.StatusConflict, "POST", "/stage", lena,
		model.EnterStageInput{Stage: "distribution"}, "Still missing: "+pieceStory)
	v.signedOff(true, pieceStory)
	v.refused(http.StatusConflict, "POST", "/close", lena, model.CloseProjectInput{}, "External Distribution")

	at = v.enter(lena, "distribution", "")
	if !at.Published || at.Next != "" || at.CloseBlocked != "" || !at.RecommendClosure || len(at.History) != 4 {
		t.Fatalf("distribution = %+v", at)
	}
	v.want(http.StatusOK, "POST", "/close", lena, model.CloseProjectInput{})
	at = v.stage()
	if at.ClosedAt == nil || at.ClosedBy != "lena" || at.CloseBlocked == "" || at.RecommendClosure || !at.Published {
		t.Fatalf("closed = %+v", at)
	}
	stages := make([]string, len(at.History))
	for i, d := range at.History {
		stages[i] = d.Stage
	}
	if !slices.Equal(stages, model.Stages) {
		t.Fatalf("history = %v", stages)
	}
	for _, typ := range []string{"project.stage_entered", "project.closed"} {
		if got, want := countEvents(t, v.st, typ), map[string]int{"project.stage_entered": 4, "project.closed": 1}[typ]; got != want {
			t.Errorf("%s events = %d, want %d", typ, got, want)
		}
	}
	metrics := doReq(t, v.admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_stage_transitions_total{outcome="recorded"} 4`,
		`worklode_stage_transitions_total{outcome="refused_process"} 2`,
		`worklode_stage_transitions_total{outcome="refused_lead"} 0`,
		`worklode_project_closes_total{outcome="recorded"} 1`,
		`worklode_project_closes_total{outcome="refused_process"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestStageRefusals covers every way a stage entry is refused, and that a
// refusal leaves nothing behind.
func TestStageRefusals(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena := v.tokens["lena"]
	enter := func(stage, notes string) model.EnterStageInput {
		return model.EnterStageInput{Stage: stage, Notes: notes}
	}

	for _, who := range []string{v.alice, v.tokens["dag"]} {
		v.refused(http.StatusForbidden, "POST", "/stage", who, enter("research", ""), "only the project lead or their deputy", "the lead is lena")
	}
	v.refused(http.StatusUnprocessableEntity, "POST", "/stage", lena, enter("discovery", ""), "no stage called")
	v.refused(http.StatusUnprocessableEntity, "POST", "/stage", lena, enter("", ""), "no stage called")
	v.refused(http.StatusConflict, "POST", "/stage", lena, enter("report", "skip it"), "next stage is Research")
	if rr := doReq(t, v.h, "POST", "/api/v1/projects/nope/stage", lena, enter("research", "")); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d", rr.Code)
	}
	if rr := doReq(t, v.h, "GET", "/api/v1/projects/nope/stage", lena, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project read = %d", rr.Code)
	}

	v.enter(lena, "research", "")
	v.refused(http.StatusConflict, "POST", "/stage", lena, enter("research", "again"), "already in Research")

	// The stage's own deliverables are unfinished.
	v.refused(http.StatusUnprocessableEntity, "POST", "/stage", lena, enter("report", "  "), pieceDataset+" is not finished", "say why")
	v.signedOff(false, pieceDataset, pieceAnalysis, pieceMethodology)
	// They are finished, and a task is open.
	id := v.task("Call the waterworks")
	v.refused(http.StatusUnprocessableEntity, "POST", "/stage", lena, enter("report", ""), id, "Call the waterworks")
	if at := v.stage(); at.Stage != "research" || !at.NeedsReason || len(at.Unfinished) != 1 {
		t.Fatalf("after refusals = %+v", at)
	}

	at := v.enter(lena, "report", "They answer in November.")
	if !slices.Equal(at.Carryover, []string{id}) || at.History[1].Reason != "They answer in November." {
		t.Fatalf("report = %+v", at)
	}
	if later := v.task("Draw the map"); slices.Contains(v.stage().Carryover, later) {
		t.Errorf("a task made in Report counts as carried over")
	}

	// A deliverable the stage before left unfinished is carried over too.
	v.enter(lena, "story", "The buddy is ill until March.")
	at = v.stage()
	i := slices.IndexFunc(at.Deliverables, func(g model.PublishGate) bool { return g.Name == pieceReport })
	if left := at.Deliverables[i].Deliverable; at.Carryover[len(at.Carryover)-1] != left {
		t.Errorf("carried over into Story = %v, want %s last", at.Carryover, left)
	}

	// Going back needs a reason and works from any later stage.
	v.refused(http.StatusUnprocessableEntity, "POST", "/stage", lena, enter("research", ""), "goes back to Research")
	at = v.enter(lena, "research", "The dataset has a hole.")
	if len(at.History) != 4 || at.Next != "report" {
		t.Fatalf("back in Research = %+v", at)
	}
	if n := countEvents(t, v.st, "project.stage_entered"); n != 4 {
		t.Errorf("stage events = %d, want 4: a refusal wrote one", n)
	}
	// Each entry is one closed decision task that says who decided and why.
	rr := doReq(t, v.h, "GET", "/api/v1/tasks?project=proj&kind=decision", v.alice, nil)
	if n := strings.Count(rr.Body.String(), `"state":"merged"`); n != 4 {
		t.Errorf("closed decision tasks = %d, want 4: %s", n, rr.Body.String())
	}
}

// deputize makes a Crew member the project's deputy.
func (v *investigation) deputize(actor string) {
	v.t.Helper()
	v.want(http.StatusCreated, "POST", "/participants", v.alice, map[string]any{"actor": actor, "role": "editor", "deputy": true})
}

// one reads a single value the tests check against the record itself.
func (v *investigation) one(query string) string {
	v.t.Helper()
	var got string
	if err := v.st.DBForTests().QueryRow(query).Scan(&got); err != nil {
		v.t.Fatal(err)
	}
	return got
}

// TestStageDeputy: the deputy has the lead's authority over the stage and the
// close while there is a lead, and the record names whoever acted.
func TestStageDeputy(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena, dag := v.tokens["lena"], v.tokens["dag"]
	in := model.EnterStageInput{Stage: "research"}
	v.refused(http.StatusForbidden, "POST", "/stage", dag, in, "only the project lead or their deputy", "the lead is lena")
	v.deputize("dag")
	if at := v.stage(); at.Lead != "lena" || at.Deputy != "dag" {
		t.Fatalf("lead %q, deputy %q", at.Lead, at.Deputy)
	}
	v.refused(http.StatusForbidden, "POST", "/stage", v.tokens["mia"], in, "the lead is lena and the deputy is dag")

	const stagedBy = `SELECT (SELECT decided_by FROM decisions WHERE key = 'stage' ORDER BY id DESC LIMIT 1) || ' ' ||
		(SELECT payload->>'by' FROM events WHERE type = 'project.stage_entered' ORDER BY id DESC LIMIT 1) || ' ' ||
		(SELECT change->>'by' FROM state_log WHERE entity_kind = 'project' AND change->>'field' = 'stage' ORDER BY id DESC LIMIT 1)`
	for i, stage := range []string{"research", "report", "story"} {
		// They take turns: one does what the other did not.
		token, who := dag, "dag"
		if i == 1 {
			token, who = lena, "lena"
		}
		v.enter(token, stage, "moving on")
		if got := v.one(stagedBy); got != who+" "+who+" "+who {
			t.Errorf("%s was entered by %s, the record says %q", stage, who, got)
		}
	}
	v.signedOff(true, pieceDataset, pieceAnalysis, pieceMethodology, pieceReport, pieceStory)
	v.enter(dag, "distribution", "")
	v.refused(http.StatusForbidden, "POST", "/close", v.tokens["mia"], model.CloseProjectInput{Notes: "done"}, "only the project lead or their deputy")
	v.want(http.StatusOK, "POST", "/close", dag, model.CloseProjectInput{})
	if at := v.stage(); at.ClosedBy != "dag" || at.Lead != "lena" {
		t.Fatalf("closed by %q under lead %q, want dag under lena", at.ClosedBy, at.Lead)
	}
	if got := v.one(`SELECT payload->>'by' FROM events WHERE type = 'project.closed'`); got != "dag" {
		t.Errorf("the close is recorded as %q, want dag", got)
	}
}

// TestStageWithoutLead: a project without a lead is its deputy's to move, and
// nobody's when it has neither.
func TestStageWithoutLead(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	v.deputize("dag")
	// No route takes the lead away; an old project may still have none.
	v.exec("leadless", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE project_participants SET is_lead = false`)
		return err
	})
	v.refused(http.StatusForbidden, "POST", "/stage", v.tokens["mia"], model.EnterStageInput{Stage: "research"}, "no lead", "its deputy is dag")
	v.enter(v.tokens["dag"], "research", "")
	v.exec("deputyless", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE project_participants SET is_deputy = false`)
		return err
	})
	v.refused(http.StatusForbidden, "POST", "/stage", v.tokens["dag"], model.EnterStageInput{Stage: "report"}, "no lead")
}

// TestLeadAndDeputyActAtOnce: of the lead's and the deputy's act at the same
// moment one is recorded, and it is recorded as that person's.
func TestLeadAndDeputyActAtOnce(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	v.deputize("dag")
	people, codes := []string{"lena", "dag"}, make([]int, 2)
	var wg sync.WaitGroup
	for i, who := range people {
		wg.Go(func() {
			codes[i] = v.do("POST", "/stage", v.tokens[who], model.EnterStageInput{Stage: "research"}).Code
		})
	}
	wg.Wait()
	won := slices.Index(codes, http.StatusOK)
	if won < 0 || codes[1-won] != http.StatusConflict {
		t.Fatalf("answers = %v, want one 200 and one 409", codes)
	}
	if got := v.one(`SELECT decided_by FROM decisions WHERE key = 'stage'`); got != people[won] {
		t.Errorf("recorded as %q, want %q", got, people[won])
	}
}

// TestTwoStageActsAtOnce: of several identical entries at the same moment one
// is recorded and the rest are told the project is already there.
func TestTwoStageActsAtOnce(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	for _, stage := range []string{"research", "report"} {
		codes := make([]int, 6)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = v.do("POST", "/stage", v.tokens["lena"], model.EnterStageInput{Stage: stage, Notes: "now"}).Code
			}()
		}
		wg.Wait()
		slices.Sort(codes)
		if codes[0] != http.StatusOK || codes[1] != http.StatusConflict || codes[5] != http.StatusConflict {
			t.Fatalf("%s: answers = %v, want one 200 and the rest 409", stage, codes)
		}
	}
	if at := v.stage(); at.Stage != "report" || len(at.History) != 2 {
		t.Fatalf("after the race = %+v", at)
	}
}

// close takes the investigation to its close.
func (v *investigation) close() {
	v.t.Helper()
	lena := v.tokens["lena"]
	for _, s := range []string{"research", "report", "story"} {
		v.enter(lena, s, "moving on")
	}
	v.signedOff(true, pieceDataset, pieceAnalysis, pieceMethodology, pieceReport, pieceStory)
	v.enter(lena, "distribution", "moving on")
	v.want(http.StatusOK, "POST", "/close", lena, model.CloseProjectInput{Notes: "done"})
}

// TestCloseRefusals covers the close's own refusals and what a closed project
// refuses afterwards.
func TestCloseRefusals(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena, dag := v.tokens["lena"], v.tokens["dag"]
	v.refused(http.StatusConflict, "POST", "/close", lena, model.CloseProjectInput{Notes: "x"}, "External Distribution")
	for _, s := range []string{"research", "report", "story"} {
		v.enter(lena, s, "moving on")
	}
	v.signedOff(true, pieceDataset, pieceAnalysis, pieceMethodology, pieceReport, pieceStory)
	id := v.task("Send the newsletter")
	v.enter(lena, "distribution", "the newsletter is late")
	v.refused(http.StatusForbidden, "POST", "/close", dag, model.CloseProjectInput{Notes: "x"}, "only the project lead or their deputy can close", "the lead is lena")
	v.refused(http.StatusUnprocessableEntity, "POST", "/close", lena, model.CloseProjectInput{}, id, "Send the newsletter")
	if at := v.stage(); !at.NeedsReason || at.RecommendClosure || at.CloseBlocked != "" {
		t.Fatalf("before the close = %+v", at)
	}
	// A new unpublished version takes the project out of reach again.
	extra := createDeliverableNamed(t, v.h, v.alice, "proj", "Correction")
	v.refused(http.StatusConflict, "POST", "/close", lena, model.CloseProjectInput{Notes: "x"}, "Correction")
	v.pieces["Correction"] = extra
	v.signedOff(true, "Correction")

	v.want(http.StatusCreated, "POST", "/lead-handoff", lena, model.RequestLeadHandoffInput{To: "dag"})
	v.want(http.StatusOK, "POST", "/close", lena, model.CloseProjectInput{Notes: "Outreach sends it."})

	closed := "this project is closed"
	v.refused(http.StatusConflict, "POST", "/close", lena, model.CloseProjectInput{Notes: "x"}, closed)
	v.refused(http.StatusConflict, "POST", "/stage", lena, model.EnterStageInput{Stage: "report", Notes: "x"}, closed)
	v.refused(http.StatusConflict, "POST", "/participants", v.alice, map[string]any{"actor": "alice"}, closed)
	v.refused(http.StatusConflict, "DELETE", "/participants/mia", v.alice, nil, closed)
	v.refused(http.StatusConflict, "POST", "/lead-handoff", lena, model.RequestLeadHandoffInput{To: "dag"}, closed)
	v.refused(http.StatusConflict, "POST", "/approval-flow", v.alice, model.ApplyApprovalFlowInput{Name: "story"}, closed)
	v.refused(http.StatusConflict, "POST", "/milestones", v.alice, model.CreateMilestoneInput{Title: "Epilogue"}, closed)

	// The roster is kept and the open handoff is gone.
	var crew model.ParticipantListResponse
	decodeInto(t, v.do("GET", "/participants", v.alice, nil), &crew)
	if len(crew.Participants) != 3 || crew.LeadHandoff != nil {
		t.Fatalf("closed crew = %+v", crew)
	}
}

// TestCloseRacesStageAct: a close and a step back at the same moment never
// both succeed.
func TestCloseRacesStageAct(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena := v.tokens["lena"]
	for _, s := range []string{"research", "report", "story"} {
		v.enter(lena, s, "moving on")
	}
	v.signedOff(true, pieceDataset, pieceAnalysis, pieceMethodology, pieceReport, pieceStory)
	v.enter(lena, "distribution", "")
	var closeCode, backCode int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		closeCode = v.do("POST", "/close", lena, model.CloseProjectInput{}).Code
	}()
	go func() {
		defer wg.Done()
		backCode = v.do("POST", "/stage", lena, model.EnterStageInput{Stage: "story", Notes: "one more thing"}).Code
	}()
	wg.Wait()
	if (closeCode == http.StatusOK) == (backCode == http.StatusOK) {
		t.Fatalf("close = %d, back = %d: want exactly one 200", closeCode, backCode)
	}
}

// TestCockpitTellsTheLifecycle: the mode, its basis and the stage come from
// the idea and the decisions, and no query parameter changes them.
func TestCockpitTellsTheLifecycle(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	check := func(mode, stage, basis string) {
		t.Helper()
		for _, q := range []string{"", "?variant=operations", "?variant=editorial_decision"} {
			var c model.CockpitProjection
			decodeInto(t, v.do("GET", "/cockpit"+q, v.alice, nil), &c)
			if c.Mode.Name != mode || c.Stage == nil || c.Stage.Stage != stage || !strings.Contains(c.Mode.Basis.Summary, basis) {
				t.Fatalf("cockpit%s = %+v stage %+v, want %s / %q / %q", q, c.Mode, c.Stage, mode, stage, basis)
			}
		}
	}
	check("approved_launch", "", "IN-1")
	v.enter(v.tokens["lena"], "research", "")
	check("operations", "research", "In Research")
	v.enter(v.tokens["lena"], "report", "moving on")
	check("operations", "report", "In Report")
}

// TestStageSideDoors: the generic routes cannot write, change or undo a stage
// entry, and cannot loosen what the project has to deliver.
func TestStageSideDoors(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena := v.tokens["lena"]
	v.enter(lena, "research", "")
	record := v.stageTask()
	work := v.task("Write the report")
	api := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, v.h, method, "/api/v1"+path, lena, body)
	}
	stageRow := map[string]any{"key": "stage", "group": "stage", "question": "Enter Report?",
		"response_type": "single_select_notes", "options": []map[string]string{{"label": "report"}, {"label": "distribution"}}}

	if rr := api("POST", "/tasks/"+work+"/decisions", map[string]any{"key": "tone", "question": "Which tone?", "response_type": "freetext"}); rr.Code != http.StatusCreated {
		t.Fatalf("an ordinary question = %d: %s", rr.Code, rr.Body.String())
	}
	for _, door := range []struct {
		name, method, path string
		body               any
	}{
		{"pose a stage question", "POST", "/tasks/" + work + "/decisions", stageRow},
		{"rename a question to stage", "PATCH", "/tasks/" + work + "/decisions/tone", map[string]any{"key": "stage"}},
		{"create a task that poses one", "POST", "/tasks", map[string]any{"project": "proj", "title": "Enter Report?",
			"kind": "decision", "priority": "medium", "decisions": []any{stageRow}}},
		{"add a question to the record", "POST", "/tasks/" + record + "/decisions", map[string]any{"key": "more", "question": "More?", "response_type": "freetext"}},
		{"reword the record", "PATCH", "/tasks/" + record, map[string]any{"title": "Enter Story?"}},
		{"delete the record", "DELETE", "/tasks/" + record, map[string]any{"justification": "tidy"}},
		{"reopen the record", "POST", "/tasks/" + record + "/reopen", map[string]any{}},
		{"set the record's state", "POST", "/tasks/" + record + "/state", map[string]any{"state": "released"}},
		{"move the record away", "POST", "/refs/rename", model.RefRenameInput{From: record, Project: "IN"}},
		{"take a second origin", "POST", "/references", model.EntityEdge{FromKind: "project", From: "proj", ToKind: "task", To: work, Rel: "seeded_by"}},
		{"claim the idea for another project", "POST", "/references", model.EntityEdge{FromKind: "project", From: "intake", ToKind: "task", To: "IN-1", Rel: "seeded_by"}},
	} {
		if rr := api(door.method, door.path, door.body); rr.Code != http.StatusConflict {
			t.Errorf("%s = %d, want 409: %s", door.name, rr.Code, rr.Body.String())
		}
	}
	// The recorded answer is final.
	if rr := api("PATCH", "/tasks/"+record+"/decisions/stage", map[string]any{"question": "Really?"}); rr.Code < 400 {
		t.Errorf("edit the recorded answer = %d", rr.Code)
	}
	if rr := api("POST", "/tasks/"+record+"/decisions/stage/decide", map[string]any{"picked": []string{"distribution"}}); rr.Code < 400 {
		t.Errorf("answer the record again = %d", rr.Code)
	}

	// The sign-offs, the labels and the horizon are the approval's.
	v.refused(http.StatusConflict, "POST", "/approval-flow", v.alice, model.ApplyApprovalFlowInput{Name: "solo"}, "approved idea")
	for _, body := range []map[string]any{{"labels": map[string]string{}}, {"horizon": "standing"}, {"approval_flow": nil}, {"closed_at": nil}} {
		if rr := doReq(t, v.h, "PATCH", "/api/v1/projects/proj", v.alice, body); rr.Code != http.StatusBadRequest {
			t.Errorf("PATCH project %v = %d, want 400", body, rr.Code)
		}
	}
	p, err := v.st.GetProject(t.Context(), "proj")
	if err != nil || p.Horizon != "bounded" || p.Labels["kind"] != "sunstone-story" || p.ApprovalFlowName != "story" {
		t.Fatalf("project after the attempts = %+v, %v", p, err)
	}

	// What the project has to deliver cannot be taken away to look published.
	rr := v.do("POST", "/milestones", v.alice, model.CreateMilestoneInput{Title: "Internal review"})
	milestone, _ := decodeMap(t, rr)["id"].(string)
	if rr := api("PATCH", "/deliverables/"+v.pieces[pieceDataset], map[string]any{"milestone": milestone}); rr.Code != http.StatusOK {
		t.Fatalf("attach = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := api("DELETE", "/milestones/"+milestone+"?cascade=true", nil); rr.Code != http.StatusConflict {
		t.Errorf("cascade delete = %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if rr := api("PATCH", "/deliverables/"+v.pieces[pieceDataset], map[string]any{"milestone": ""}); rr.Code != http.StatusOK {
		t.Fatalf("detach = %d", rr.Code)
	}
	if rr := api("POST", "/refs/rename", model.RefRenameInput{From: v.pieces[pieceDataset], Project: "IN"}); rr.Code != http.StatusConflict {
		t.Errorf("move the dataset away = %d, want 409: %s", rr.Code, rr.Body.String())
	}

	if at := v.stage(); at.Stage != "research" || len(at.History) != 1 || len(at.Deliverables) != 5 || at.SeededBy != "IN-1" {
		t.Fatalf("after every attempt = %+v", at)
	}
}

// TestForgedStageRowCountsForNothing: even a stage row written straight into
// the table does not move the project without the project's own log.
func TestForgedStageRowCountsForNothing(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	id := v.task("Enter Distribution?")
	v.exec("forge", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`INSERT INTO decisions (task_id, key, position, "group", question, response_type, options, answer, decided_by, decided_at)
			VALUES ($1, 'stage', 1, 'stage', 'Enter?', 'single_select_notes', '[{"label":"distribution"}]', '{"picked":["distribution"]}', 'mia', now())`, id)
		return err
	})
	if at := v.stage(); at.Stage != "" || len(at.History) != 0 {
		t.Fatalf("a forged row moved the project: %+v", at)
	}
}

// stageTask is the id of the task that records the latest stage entry.
func (v *investigation) stageTask() string {
	v.t.Helper()
	var id string
	if err := v.st.DBForTests().QueryRow(
		`SELECT task_id FROM decisions WHERE key = 'stage' ORDER BY id DESC LIMIT 1`).Scan(&id); err != nil {
		v.t.Fatal(err)
	}
	return id
}

// TestProjectsWithoutStages: a project that is neither from an idea nor under
// a flow that names stages works as it always did, and says so when asked.
func TestProjectsWithoutStages(t *testing.T) {
	t.Parallel()
	st, h, alice := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, alice, map[string]any{"project": "proj", "title": "Ship it", "priority": "medium", "kind": "feature"})
	if rr := doReq(t, h, "POST", "/api/v1/projects/proj/participants", alice, map[string]any{"actor": "alice", "lead": true}); rr.Code != http.StatusCreated {
		t.Fatalf("crew = %d", rr.Code)
	}
	for _, body := range []any{
		model.EntityEdge{FromKind: "project", From: "proj", ToKind: "task", To: "WL-1", Rel: "seeded_by"},
	} {
		if rr := doReq(t, h, "POST", "/api/v1/references", alice, body); rr.Code != http.StatusCreated {
			t.Fatalf("reference = %d: %s", rr.Code, rr.Body.String())
		}
	}
	if rr := doReq(t, h, "POST", "/api/v1/projects/proj/approval-flow", alice, model.ApplyApprovalFlowInput{Name: "solo"}); rr.Code != http.StatusOK {
		t.Fatalf("solo flow = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/decisions", alice, map[string]any{"key": "stage", "question": "Which stage first?", "response_type": "freetext"}); rr.Code != http.StatusCreated {
		t.Fatalf("a question called stage = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/decisions/stage/decide", alice, map[string]any{"freetext": "research"}); rr.Code != http.StatusOK {
		t.Fatalf("answer it = %d: %s", rr.Code, rr.Body.String())
	}

	rr := doReq(t, h, "GET", "/api/v1/projects/proj/stage", alice, nil)
	var at model.ProjectStage
	decodeInto(t, rr, &at)
	if at.Stage != "" || at.Next != "" || at.SeededBy != "" || at.NeedsReason || !strings.Contains(at.NextBlocked, "no stages") {
		t.Fatalf("stage = %+v", at)
	}
	for path, body := range map[string]any{"stage": model.EnterStageInput{Stage: "research"}, "close": model.CloseProjectInput{}} {
		if rr := doReq(t, h, "POST", "/api/v1/projects/proj/"+path, alice, body); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "no stages") {
			t.Errorf("%s = %d: %s", path, rr.Code, rr.Body.String())
		}
	}
	rr = doReq(t, h, "GET", "/api/v1/projects/proj/cockpit", alice, nil)
	if body := rr.Body.String(); strings.Contains(body, `"stage"`) || !strings.Contains(body, `"operations"`) ||
		!strings.Contains(body, "no intake lifecycle facts are present") {
		t.Errorf("cockpit = %s", body)
	}
}

// TestOnlyTheLeadChoosesTheDeputy: a deputy may do everything the lead may, so
// nobody becomes one, or leaves the project without one, on their own say
// (WL-REQ-1605).
func TestOnlyTheLeadChoosesTheDeputy(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	v.tokens["sam"] = humanToken(t, v.st, "sam", "sam", nil)
	lena, dag, sam := v.tokens["lena"], v.tokens["dag"], v.tokens["sam"]
	deputy := func(id string) map[string]any { return map[string]any{"actor": id, "role": "editor", "deputy": true} }

	v.want(http.StatusForbidden, "POST", "/participants", sam, map[string]any{"actor": "sam"})
	v.want(http.StatusForbidden, "POST", "/invitations", sam, map[string]any{"display_name": "A friend"})
	v.want(http.StatusForbidden, "DELETE", "/participants/mia", sam, nil)
	v.want(http.StatusForbidden, "POST", "/participants", dag, deputy("dag"))
	v.want(http.StatusCreated, "POST", "/participants", dag, map[string]any{"actor": "sam"})
	v.want(http.StatusForbidden, "POST", "/participants", sam, deputy("sam"))

	v.want(http.StatusCreated, "POST", "/participants", lena, deputy("dag"))
	v.want(http.StatusForbidden, "DELETE", "/participants/dag", sam, nil)
	v.want(http.StatusOK, "POST", "/stage", dag, map[string]any{"stage": "research"})
	v.want(http.StatusNoContent, "DELETE", "/participants/dag", dag, nil)
}

// TestOnlyTheCrewChangesThePlan: milestones, deliverables, states reported by
// hand and sign-offs asked for by hand belong to the Crew and to an
// administrator. Everybody else reads them.
func TestOnlyTheCrewChangesThePlan(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	if err := st.CreateActor(t.Context(), "alice", "human", "Alice", true); err != nil {
		t.Fatal(err)
	}
	alice, err := st.CreateToken(t.Context(), "alice", "test token", nil)
	if err != nil {
		t.Fatal(err)
	}
	v := buildInvestigation(t, st, h, nil, alice)
	browser := sessionFor(t, h, iss, map[string]any{"preferred_username": "olga", "name": "Olga",
		"groups": []string{"user"}, "githubUsername": "olga"})
	olga, err := st.CreateToken(t.Context(), "olga", "test token", nil)
	if err != nil {
		t.Fatal(err)
	}
	const says = "only somebody on this project's Crew can change what it delivers"
	send := func(token, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, h, method, "/api/v1"+path, token, body)
	}
	made := func(rr *httptest.ResponseRecorder) string {
		t.Helper()
		if rr.Code != http.StatusCreated {
			t.Fatalf("create = %d: %s", rr.Code, rr.Body)
		}
		return decodeMap(t, rr)["id"].(string)
	}

	for i, who := range []string{v.tokens["mia"], alice} {
		milestone := made(send(who, "POST", "/projects/proj/milestones", model.CreateMilestoneInput{Title: "Fieldwork"}))
		piece := made(send(who, "POST", "/projects/proj/deliverables", model.CreateDeliverableInput{Name: fmt.Sprint("Map ", i)}))
		acts := []struct {
			method, path string
			body         any
		}{
			{"POST", "/projects/proj/milestones", model.CreateMilestoneInput{Title: "More"}},
			{"POST", "/projects/proj/deliverables", model.CreateDeliverableInput{Name: fmt.Sprint("More ", i)}},
			{"PATCH", "/deliverables/" + piece, map[string]any{"milestone": milestone}},
			{"POST", "/references", model.EntityEdge{FromKind: "milestone", From: milestone, ToKind: "deliverable", To: piece, Rel: "depends_on"}},
			{"POST", "/deliverables/" + piece + "/report", model.ReportDeliverableInput{State: "failed"}},
			{"POST", "/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: piece, Actor: "dag"}},
			{"PATCH", "/deliverables/" + piece, map[string]any{"milestone": ""}},
			{"POST", "/refs/rename", model.RefRenameInput{From: piece, To: fmt.Sprint("WL-DEL-9", i, "0")}},
			{"POST", "/refs/rename", model.RefRenameInput{From: milestone, To: fmt.Sprint("WL-MILE-9", i, "0")}},
			{"DELETE", fmt.Sprint("/milestones/WL-MILE-9", i, "0"), nil},
		}
		for j, act := range acts {
			if j == len(acts)-1 {
				// Its old ref still finds the milestone, and the rule with it.
				if rr := send(olga, act.method, "/milestones/"+milestone, nil); rr.Code != http.StatusForbidden {
					t.Errorf("olga deletes a milestone by its old ref = %d: %s", rr.Code, rr.Body)
				}
			}
			if rr := send(olga, act.method, act.path, act.body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), says) {
				t.Errorf("olga: %s %s = %d: %s", act.method, act.path, rr.Code, rr.Body)
			}
			if rr := send(who, act.method, act.path, act.body); rr.Code/100 != 2 {
				t.Errorf("one who may: %s %s = %d: %s", act.method, act.path, rr.Code, rr.Body)
			}
		}
	}

	// The same rules hold in the web app, which signs its requests with the
	// session of whoever is at the browser.
	for path, body := range map[string]any{
		"/projects/proj/deliverables":                         model.CreateDeliverableInput{Name: "Olga's map"},
		"/deliverables/" + v.pieces[pieceDataset] + "/report": model.ReportDeliverableInput{State: "failed"},
	} {
		if rr := webReq(t, h, browser, "POST", "/api/v1"+path, body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), says) {
			t.Errorf("olga sends %s from the web app = %d: %s", path, rr.Code, rr.Body)
		}
	}

	// A project without stages keeps its open plan.
	createProject(t, st, "tools")
	id := made(send(olga, "POST", "/projects/tools/deliverables", model.CreateDeliverableInput{Name: "Release"}))
	if rr := send(olga, "POST", "/deliverables/"+id+"/report", model.ReportDeliverableInput{State: "published"}); rr.Code != http.StatusOK {
		t.Errorf("report in an engineering project = %d: %s", rr.Code, rr.Body)
	}
}
