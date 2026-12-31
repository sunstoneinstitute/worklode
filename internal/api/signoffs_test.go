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
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests drive the versions of a deliverable and their sign-offs
// through the API, on the flow the instance ships (WL-REQ-124, WL-REQ-1607).

const (
	dataset     = "Dataset / data product"
	analysis    = "Reproducible analysis"
	methodology = "Methodology"
	report      = "Scientific report"
	story       = "Story + social"
)

// signoffEnv is one story project past promotion: its flow, its five
// deliverables, a Crew of one, and a person holding each reviewing role.
type signoffEnv struct {
	t      *testing.T
	st     *store.Store
	h      http.Handler
	admin  string            // alice, who set the project up
	crew   string            // cora, the Crew and its lead
	person map[string]string // role -> token of the person holding it
	id     map[string]string // deliverable name -> id
}

func newSignoffEnv(t *testing.T) *signoffEnv {
	t.Helper()
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true})
	return newSignoffEnvOn(t, st, h, token)
}

// newSignoffEnvOn is newSignoffEnv on a server the test already has.
func newSignoffEnvOn(t *testing.T, st *store.Store, h http.Handler, token string) *signoffEnv {
	t.Helper()
	e := &signoffEnv{t: t, st: st, h: h, admin: token, person: map[string]string{}, id: map[string]string{}}
	createProject(t, st, "heat")
	e.crew = humanToken(t, st, "cora", "corah", []string{"user"})
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", token,
		map[string]any{"actor": "cora", "role": "member", "lead": true}, nil)
	for role, who := range map[string]string{
		"analysis-reviewers": "ana", "science-leads": "sol", "domain-experts": "dora",
		"report-buddies": "bob", "journalists": "jo", "editors": "eddie",
		"data-scientists": "dan", "publishers": "pat",
	} {
		e.person[role] = humanToken(t, st, who, who+"h", []string{"user", role})
	}
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/approval-flow", token,
		model.ApplyApprovalFlowInput{Name: "story"}, nil)
	for _, name := range []string{dataset, analysis, methodology, report, story} {
		e.declare(name)
	}
	return e
}

func (e *signoffEnv) declare(name string) string {
	e.t.Helper()
	var d model.Deliverable
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/deliverables", e.admin,
		model.CreateDeliverableInput{Name: name, Artifact: "cms://" + strings.ReplaceAll(name, " ", "-")}, &d)
	e.id[name] = d.ID
	return d.ID
}

// want performs a request, checks its status and decodes the answer.
func (e *signoffEnv) want(code int, method, path, token string, body, out any) *httptest.ResponseRecorder {
	e.t.Helper()
	rr := doReq(e.t, e.h, method, path, token, body)
	if rr.Code != code {
		e.t.Fatalf("%s %s = %d, want %d; body %s", method, path, rr.Code, code, rr.Body.String())
	}
	if out != nil {
		decodeInto(e.t, rr, out)
	}
	return rr
}

// refused is want for a refusal, whose message must hold every word given.
func (e *signoffEnv) refused(code int, method, path, token string, body any, words ...string) {
	e.t.Helper()
	msg := e.want(code, method, path, token, body, nil).Body.String()
	for _, w := range words {
		if !strings.Contains(msg, w) {
			e.t.Errorf("%s %s: message %s does not say %q", method, path, msg, w)
		}
	}
}

func (e *signoffEnv) close() {
	e.t.Helper()
	seedEvent(e.t, e.st, "close-heat", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'alice' WHERE id = 'heat'`)
		return err
	})
}

func (e *signoffEnv) versionsPath(name string) string {
	return "/api/v1/deliverables/" + e.id[name] + "/versions"
}

// submit puts a new version up for sign-off as the Crew.
func (e *signoffEnv) submit(name, ref string) model.DeliverableVersion {
	e.t.Helper()
	var v model.DeliverableVersion
	e.want(http.StatusCreated, "POST", e.versionsPath(name), e.crew,
		model.SubmitVersionInput{Ref: ref, URL: "https://example.org/" + ref, Note: "what changed"}, &v)
	return v
}

// aVersion is a version that the server accepts wherever one may be submitted.
func aVersion(ref string) model.SubmitVersionInput {
	return model.SubmitVersionInput{Ref: ref, URL: "https://example.org/" + ref}
}

// rows lists every approval of a deliverable, any state.
func (e *signoffEnv) rows(name string) []model.AwaitingApproval {
	e.t.Helper()
	var out model.ApprovalListResponse
	e.want(http.StatusOK, "GET", "/api/v1/approvals?state=all&entity_kind=deliverable&entity_id="+e.id[name],
		e.admin, nil, &out)
	return out.Approvals
}

// row finds one sign-off by lane and revision.
func (e *signoffEnv) row(name, lane, revision string) model.AwaitingApproval {
	e.t.Helper()
	for _, a := range e.rows(name) {
		if a.Lane == lane && a.SubjectRevision == revision && a.ReviewKind == "review" {
			return a
		}
	}
	e.t.Fatalf("%s has no %s sign-off at %q: %+v", name, lane, revision, e.rows(name))
	return model.AwaitingApproval{}
}

func sameRow(a, b model.AwaitingApproval) bool {
	return a.ID == b.ID && a.State == b.State && a.SubjectRevision == b.SubjectRevision
}

func decidePath(id int64) string { return fmt.Sprintf("/api/v1/approvals/%d/decide", id) }

func (e *signoffEnv) approve(name, lane, revision string) {
	e.t.Helper()
	a := e.row(name, lane, revision)
	e.want(http.StatusOK, "POST", decidePath(a.ID), e.person[*a.RequiredRole],
		model.DecideApprovalInput{Verdict: "approve", Revision: revision}, nil)
}

// signOff approves every open lane of a deliverable's version.
func (e *signoffEnv) signOff(name, revision string) {
	e.t.Helper()
	for _, a := range e.rows(name) {
		if a.ReviewKind == "review" && a.SubjectRevision == revision && a.State == "awaiting" {
			e.approve(name, a.Lane, revision)
		}
	}
}

func (e *signoffEnv) deliverable(name string) model.Deliverable {
	e.t.Helper()
	var d model.DeliverableDetail
	e.want(http.StatusOK, "GET", "/api/v1/deliverables/"+e.id[name], e.admin, nil, &d)
	return d.Deliverable
}

// commit renders a full commit hash.
func commit(n int) string { return fmt.Sprintf("%040x", n) }

// research submits and signs off the three research deliverables.
func (e *signoffEnv) research() {
	e.t.Helper()
	e.submit(dataset, "2026-01")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	e.signOff(methodology, "v1")
}

// TestDeliverableLife takes one deliverable from its first version, through
// a request for changes and a new version, to three sign-offs.
func TestDeliverableLife(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()

	v := e.submit(report, "draft-1")
	if v.N != 1 || v.Revision != "v1" || v.CreatedBy != "cora" || v.Ref != "draft-1" {
		t.Errorf("first version = %+v", v)
	}
	wantBuiltOn := []model.VersionRef{
		{Deliverable: e.id[analysis], Name: analysis, Revision: "v1"},
		{Deliverable: e.id[methodology], Name: methodology, Revision: "v1"},
	}
	if !slices.Equal(v.BuiltOn, wantBuiltOn) {
		t.Errorf("built on %+v, want %+v", v.BuiltOn, wantBuiltOn)
	}
	buddy := e.row(report, "report/buddy", "v1")
	if buddy.State != "awaiting" || buddy.Title != report || buddy.Project != "heat" || buddy.ProjectName != "heat" ||
		buddy.URL != "https://example.org/draft-1" {
		t.Errorf("queue row = %+v", buddy)
	}
	e.approve(report, "report/buddy", "v1")

	// The journalist sends it back, and says why.
	jo := e.row(report, "report/journalist", "v1")
	e.want(http.StatusOK, "POST", decidePath(jo.ID), e.person["journalists"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: "v1", Note: " Define wet-bulb. "}, nil)
	jo = e.row(report, "report/journalist", "v1")
	if jo.DecisionNote == nil || *jo.DecisionNote != "Define wet-bulb." || jo.Note != nil {
		t.Errorf("reason on the row = %v, impact note %v", jo.DecisionNote, jo.Note)
	}

	// The new version asks all three again and keeps the old answers.
	e.submit(report, "draft-2")
	if a := e.row(report, "report/buddy", "v1"); a.State != "approved" {
		t.Errorf("the buddy's old sign-off = %+v, want it kept", a)
	}
	moved := e.row(report, "report/journalist", "v2")
	if moved.ID != jo.ID || moved.State != "awaiting" || moved.DecisionNote != nil || moved.ResolvingActor != nil {
		t.Errorf("the journalist's open row after v2 = %+v, want row %d reset", moved, jo.ID)
	}
	if n := len(e.rows(report)); n != 4 {
		t.Errorf("%d rows, want three open and one old: %+v", n, e.rows(report))
	}
	e.signOff(report, "v2")

	e.submit(report, "draft-3")
	if d := e.deliverable(report); d.Version != "v3" {
		t.Errorf("after v3: %+v", d)
	}

	var list model.DeliverableVersionListResponse
	e.want(http.StatusOK, "GET", e.versionsPath(report), e.admin, nil, &list)
	if len(list.Versions) != 3 || list.Versions[0].Revision != "v3" || list.Versions[2].Ref != "draft-1" ||
		!slices.Equal(list.Versions[2].BuiltOn, wantBuiltOn) || list.Versions[1].Note != "what changed" {
		t.Errorf("versions = %+v", list.Versions)
	}
}

func TestSubmitVersionRefusals(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)

	e.refused(http.StatusForbidden, "POST", e.versionsPath(dataset), e.person["journalists"], aVersion("d1"), "Crew")
	e.refused(http.StatusNotFound, "POST", "/api/v1/deliverables/HEAT-DEL-99/versions", e.crew, aVersion("d1"))
	e.refused(http.StatusConflict, "POST", e.versionsPath(analysis), e.crew, aVersion(commit(1)), dataset, "no version yet")
	e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew, aVersion("  "), "which version")
	e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew,
		model.SubmitVersionInput{Ref: "d1"}, "give the address", "https://")
	for _, bad := range []string{"javascript:alert(1)", "http://example.org/d1", "example.org/d1", "https://", "https:///d1"} {
		e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew,
			model.SubmitVersionInput{Ref: "d1", URL: bad}, "a full one that starts with https://")
	}
	e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew, aVersion(strings.Repeat("x", 501)), "too long")

	e.submit(dataset, "d1")
	e.refused(http.StatusConflict, "POST", e.versionsPath(dataset), e.crew, aVersion("d1"), "already the current version")
	for _, ref := range []string{"main", commit(1)[:12], strings.Repeat("g", 40), commit(1) + "0"} {
		e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(analysis), e.crew, aVersion(ref), "full commit hash")
	}
	upper := strings.Repeat("ABCDEF0123", 4)
	if v := e.submit(analysis, upper); v.Ref != strings.ToLower(upper) {
		t.Errorf("commit stored as %s", v.Ref)
	}
	e.refused(http.StatusConflict, "POST", e.versionsPath(analysis), e.crew, aVersion(strings.ToLower(upper)), "already the current version")
	e.refused(http.StatusConflict, "POST", e.versionsPath(methodology), e.crew, aVersion("m1"), analysis, "not signed off yet")
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	e.signOff(methodology, "v1")
	e.submit(report, "r1")
	e.submit(dataset, "d2")

	e.close()
	e.refused(http.StatusConflict, "POST", e.versionsPath(dataset), e.crew, aVersion("d3"), "closed")
	var list model.DeliverableVersionListResponse
	e.want(http.StatusOK, "GET", e.versionsPath(dataset), e.crew, nil, &list)
	if len(list.Versions) != 2 {
		t.Errorf("a refused submit left %d versions, want 2", len(list.Versions))
	}

	// A project without a flow has no versions to sign off.
	createProject(t, e.st, "plain")
	var d model.Deliverable
	e.want(http.StatusCreated, "POST", "/api/v1/projects/plain/deliverables", e.admin,
		model.CreateDeliverableInput{Name: "Docs"}, &d)
	e.refused(http.StatusConflict, "POST", "/api/v1/deliverables/"+d.ID+"/versions", e.admin, aVersion("x"), "no review flow")
}

func TestDecideVersionRefusals(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.submit(dataset, "d1")

	waiting := e.row(analysis, "analysis/peer", "")
	ana := e.person["analysis-reviewers"]
	verdict := func(v, revision, note string) model.DecideApprovalInput {
		return model.DecideApprovalInput{Verdict: v, Revision: revision, Note: note}
	}
	e.refused(http.StatusUnprocessableEntity, "POST", decidePath(waiting.ID), ana, verdict("approve", "", ""), "no version has been chosen")

	// The submitter holds the role too, and still may not decide.
	if err := e.st.UpsertHumanActor(t.Context(), "cora", "cora", false, "corah", "", []string{"user", "analysis-reviewers"}); err != nil {
		t.Fatal(err)
	}
	e.submit(analysis, commit(1))
	path := decidePath(e.row(analysis, "analysis/peer", "v1").ID)
	e.refused(http.StatusForbidden, "POST", path, e.crew, verdict("approve", "v1", ""), "authored")
	e.refused(http.StatusForbidden, "POST", path, e.person["journalists"], verdict("approve", "v1", ""), "role")
	e.refused(http.StatusUnprocessableEntity, "POST", path, ana, verdict("approve", "", ""), "which version")
	e.refused(http.StatusUnprocessableEntity, "POST", path, ana, verdict("reject", "v1", " "), "say why")
	e.refused(http.StatusUnprocessableEntity, "POST", path, ana, verdict("request_changes", "v1", ""), "say why")

	bot := seedActor(t, e.st, "bot", "agent", "Bot", false)
	if _, err := e.st.DBForTests().Exec(
		`UPDATE actors SET groups = '["analysis-reviewers"]', groups_synced_at = now() WHERE id = 'bot'`); err != nil {
		t.Fatal(err)
	}
	e.refused(http.StatusForbidden, "POST", path, bot, verdict("approve", "v1", ""), "never an agent")

	// The row moves with the new version, so what ana read is out of date.
	e.submit(analysis, commit(2))
	e.refused(http.StatusConflict, "POST", path, ana, verdict("approve", "v1", ""), "changed after you read it")
	if a := e.row(analysis, "analysis/peer", "v2"); a.State != "awaiting" {
		t.Errorf("after the refusals the row is %+v", a)
	}
	e.want(http.StatusOK, "POST", path, ana, verdict("reject", "v2", "The model leaks."), nil)
	e.refused(http.StatusConflict, "POST", path, ana, verdict("approve", "v2", ""), "already been decided")

	e.submit(analysis, commit(3))
	a := e.row(analysis, "analysis/peer", "v3")
	e.close()
	e.refused(http.StatusConflict, "POST", decidePath(a.ID), ana, verdict("approve", "v3", ""), "closed")
}

// TestNamedReviewerDecides: a lane the project gave to one person takes no
// one else's decision, whatever role they hold.
func TestNamedReviewerDecides(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	noor := humanToken(t, e.st, "noor", "noorh", []string{"user"})
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/approval-flow", e.admin,
		model.ApplyApprovalFlowInput{Name: "story", Reviewers: map[string]string{"analysis/peer": "noor"}}, nil)
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	a := e.row(analysis, "analysis/peer", "v1")
	in := model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}
	e.refused(http.StatusForbidden, "POST", decidePath(a.ID), e.person["analysis-reviewers"], in, "waits for the reviewer it names")
	e.want(http.StatusOK, "POST", decidePath(a.ID), noor, in, nil)
}

// TestAdhocApprovalCannotForge: nobody files a row that would stand in for a
// sign-off the process requires.
func TestAdhocApprovalCannotForge(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	file := func(in model.RequireApprovalInput) (model.RequireApprovalInput, string) {
		return in, "/api/v1/approvals"
	}
	in, path := file(model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[analysis], Lane: "analysis/peer"})
	e.refused(http.StatusConflict, "POST", path, e.crew, in, "already asks")
	in.Lane = " Analysis/Peer "
	e.refused(http.StatusConflict, "POST", path, e.crew, in, "already asks")
	in.Lane, in.Revision = "analysis/peer", "v1"
	e.refused(http.StatusConflict, "POST", path, e.crew, in, "already asks")
	in.Lane = "legal"
	e.refused(http.StatusConflict, "POST", path, e.crew, in, "not the current version")
	task := createTaskViaAPI(t, e.h, e.admin, map[string]any{
		"project": "heat", "title": "Intake", "priority": "medium", "kind": "decision"})["id"].(string)
	e.refused(http.StatusConflict, "POST", path, e.crew,
		model.RequireApprovalInput{EntityKind: "task", EntityID: task, Lane: "editorial/editor"}, "Gate 2")

	// An extra lane is welcome, follows the versions, and replaces none of the
	// flow's.
	in.Revision = ""
	e.want(http.StatusCreated, "POST", path, e.crew, in, nil)
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	legal := e.row(analysis, "legal", "v1")
	e.want(http.StatusOK, "POST", decidePath(legal.ID), e.admin, model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}, nil)
	if a := e.row(analysis, "analysis/peer", "v1"); a.State != "awaiting" {
		t.Errorf("with only the extra lane approved, the flow's = %+v", a)
	}
	e.submit(analysis, commit(2))
	if a := e.row(analysis, "legal", "v2"); a.State != "awaiting" {
		t.Errorf("the extra lane on v2 = %+v", a)
	}
}

// field performs a request that must be refused for one named field, and
// returns what is said about it.
func (e *signoffEnv) field(method, path, token string, body any, name string) string {
	e.t.Helper()
	rr := doReq(e.t, e.h, method, path, token, body)
	var out model.ErrorResponse
	if rr.Code != http.StatusUnprocessableEntity {
		e.t.Errorf("%s %s = %d, want 422 naming %s; body %s", method, path, rr.Code, name, rr.Body)
		return ""
	}
	decodeInto(e.t, rr, &out)
	if out.Fields[name] == "" {
		e.t.Errorf("%s %s does not name %s: %+v", method, path, name, out)
	}
	return out.Fields[name]
}

// TestOnePieceOfEachName: the stages count the review flow's deliverables by
// name and nobody can remove one, so a second would block the project for good.
func TestOnePieceOfEachName(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	for _, name := range []string{methodology, "  METHODOLOGY "} {
		if msg := e.field("POST", "/api/v1/projects/heat/deliverables", e.crew,
			model.CreateDeliverableInput{Name: name}, "name"); !strings.Contains(msg, "already has its Methodology, "+e.id[methodology]) {
			t.Errorf("%q: %q", name, msg)
		}
	}
	// Any other name may come twice, and so may this one elsewhere.
	createProject(t, e.st, "plain")
	for _, path := range []string{"/api/v1/projects/heat/deliverables", "/api/v1/projects/plain/deliverables"} {
		for range 2 {
			e.want(http.StatusCreated, "POST", path, e.admin, model.CreateDeliverableInput{Name: "Interview notes"}, nil)
		}
	}
	twins := make([]model.Deliverable, 2)
	for i := range twins {
		e.want(http.StatusCreated, "POST", "/api/v1/projects/plain/deliverables", e.admin,
			model.CreateDeliverableInput{Name: "methodology"}, &twins[i])
	}

	// Neither do they come in from another project, or with the flow.
	e.refused(http.StatusConflict, "POST", "/api/v1/refs/rename", e.admin,
		model.RefRenameInput{From: twins[0].ID, Project: "HEAT"}, "already has its Methodology")
	e.refused(http.StatusConflict, "POST", "/api/v1/projects/plain/approval-flow", e.admin,
		model.ApplyApprovalFlowInput{Name: "story"}, twins[0].ID, twins[1].ID, "one Methodology")
	createProject(t, e.st, "attic")
	e.want(http.StatusOK, "POST", "/api/v1/refs/rename", e.admin, model.RefRenameInput{From: twins[0].ID, Project: "ATTIC"}, nil)
	e.want(http.StatusOK, "POST", "/api/v1/projects/plain/approval-flow", e.admin, model.ApplyApprovalFlowInput{Name: "story"}, nil)

	// Two at once: the project's lock lets one through.
	var codes [2]int
	var wg sync.WaitGroup
	for i := range codes {
		post := e.post("/api/v1/projects/plain/deliverables", e.admin, model.CreateDeliverableInput{Name: analysis})
		wg.Go(func() { codes[i] = post() })
	}
	wg.Wait()
	if slices.Sort(codes[:]); codes != [2]int{http.StatusCreated, http.StatusUnprocessableEntity} {
		t.Errorf("two at once = %v", codes)
	}
}

// TestUnknownReviewerIsNamed: a reviewer nobody knows, and a sign-off the flow
// does not have, are refused where they were written.
func TestUnknownReviewerIsNamed(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	seedActor(t, e.st, "bot", "agent", "Bot", false)
	apply := func(lane, who string) string {
		t.Helper()
		return e.field("POST", "/api/v1/projects/heat/approval-flow", e.admin,
			model.ApplyApprovalFlowInput{Name: "story", Reviewers: map[string]string{"analysis/peer": "ana", lane: who}}, "reviewers")
	}
	for _, c := range []struct{ lane, who, says string }{
		{"methodology/domain-expert", "ghost", `nobody called "ghost"`},
		{"methodology/domain-expert", "bot", "bot is an agent"},
		{"methodology/domain-experts", "dora", `no sign-off "methodology/domain-experts"`},
		{"methodology/domain-experts", "", `no sign-off "methodology/domain-experts"`},
	} {
		if msg := apply(c.lane, c.who); !strings.Contains(msg, c.says) {
			t.Errorf("%s=%s: %q does not say %q", c.lane, c.who, msg, c.says)
		}
	}
	if row := e.row(analysis, "analysis/peer", ""); row.RequiredActor != nil {
		t.Errorf("a refused flow named a reviewer: %+v", row)
	}

	in := model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[analysis], Lane: "legal", Actor: "ghost"}
	if msg := e.field("POST", "/api/v1/approvals", e.crew, in, "actor"); !strings.Contains(msg, `nobody called "ghost"`) {
		t.Errorf("unknown actor: %q", msg)
	}
	in.Actor = "bot"
	if msg := e.field("POST", "/api/v1/approvals", e.crew, in, "actor"); !strings.Contains(msg, "bot is an agent") {
		t.Errorf("an agent: %q", msg)
	}
	in.Actor = "ana"
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew, in, nil)
}

// TestTextNobodyCanStore: Postgres has no NUL character, so a text holding one
// is refused by the name of its field.
func TestTextNobodyCanStore(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	const bad = "a\x00b"
	for _, c := range []struct {
		path  string
		body  any
		field string
	}{
		{e.versionsPath(dataset), model.SubmitVersionInput{Ref: bad}, "ref"},
		{e.versionsPath(dataset), model.SubmitVersionInput{Ref: "d1", Note: bad}, "note"},
		{"/api/v1/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: bad}, "lane"},
		{"/api/v1/projects/heat/approval-flow", model.ApplyApprovalFlowInput{Name: "story",
			Reviewers: map[string]string{"analysis/peer": bad}}, "reviewers"},
	} {
		who := e.crew
		if c.field == "reviewers" {
			who = e.admin
		}
		if msg := e.field("POST", c.path, who, c.body, c.field); !strings.Contains(msg, "a character that cannot be stored") {
			t.Errorf("%s: %q", c.field, msg)
		}
	}
	e.submit(dataset, "d1")
}

// TestAddressNobodyCanHave: an id with a character that cannot be stored names
// nothing, on every route that takes one.
func TestAddressNobodyCanHave(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	for _, id := range []string{"%00", "HEAT-1%00", "%ff"} {
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/v1/tasks/" + id, nil},
			{"PATCH", "/api/v1/tasks/" + id, map[string]any{"title": "x"}},
			{"GET", "/api/v1/projects/" + id, nil},
			{"POST", "/api/v1/projects/" + id + "/deliverables", model.CreateDeliverableInput{Name: "x"}},
			{"POST", "/api/v1/deliverables/" + id + "/versions", aVersion("d1")},
			{"DELETE", "/api/v1/projects/heat/participants/" + id, nil},
			{"GET", "/api/v1/rules/" + id, nil},
			{"GET", "/projects/" + id, nil},
			{"GET", "/blob/" + id, nil},
		} {
			e.refused(http.StatusNotFound, call.method, call.path, e.admin, call.body, "not found")
		}
	}
}

// TestSignOffsOnTheActivityPage: who approved what is on the project's page for
// everybody who can read it.
func TestSignOffsOnTheActivityPage(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	a := e.row(methodology, "methodology/science-lead", "v1")
	e.want(http.StatusOK, "POST", decidePath(a.ID), e.person["science-leads"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: "v1", Note: "Say why these cities."}, nil)
	e.signOff(methodology, "v1")
	e.approve(methodology, "methodology/science-lead", "v1")
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: "legal", Role: "editors"}, nil)

	want := []string{
		"Cora asked for a sign-off of the deliverable “Dataset / data product”",
		"Sol approved the deliverable “Methodology”",
		"Dora approved the deliverable “Methodology”",
		"Sol asked for changes to the deliverable “Methodology”",
	}
	reader := humanToken(t, e.st, "mel", "melh", []string{"user"})
	var got, all []string
	for deadline := time.Now().Add(20 * time.Second); len(got) < len(want) && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		got, all = nil, nil
		for _, entry := range projectActivity(t, e.h, reader, "heat", "").Entries {
			all = append(all, sentence(entry))
			if slices.Contains(want, sentence(entry)) {
				got = append(got, sentence(entry))
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(all, "\n"), strings.Join(want, "\n"))
	}
}

// TestFlowTakesOverForgedLanes: rows filed before the flow was applied answer
// nothing the flow asks, approved or not, at any revision they guessed.
func TestFlowTakesOverForgedLanes(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	createProject(t, e.st, "early")
	e.want(http.StatusCreated, "POST", "/api/v1/projects/early/participants", e.admin,
		map[string]any{"actor": "cora", "role": "member"}, nil)
	var d model.Deliverable
	e.want(http.StatusCreated, "POST", "/api/v1/projects/early/deliverables", e.admin, model.CreateDeliverableInput{Name: "Brief"}, &d)
	var forged model.Approval
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: d.ID, Lane: "brief/editor", Revision: "v1"}, &forged)
	e.want(http.StatusOK, "POST", decidePath(forged.ID), e.crew, model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}, nil)
	seedEvent(t, e.st, "brief-flow", func(tx *sql.Tx, _ int64) error {
		snap := model.ApprovalFlowSnapshot{Flow: model.ApprovalFlow{Name: "brief", Rev: "1", Requirements: []model.ApprovalRequirement{
			{Lane: "brief/editor", EntityKind: "deliverable", Target: "Brief", Role: "editors"}}}}
		if err := store.SetProjectApprovalFlow(tx, "early", snap); err != nil {
			return err
		}
		_, err := store.MaterializeForProject(tx, e.st.Now(), "early", snap)
		return err
	})
	e.id["Brief"] = d.ID
	e.submit("Brief", "b1")
	if a := e.row("Brief", "brief/editor", "v1"); a.ID == forged.ID || a.State != "awaiting" {
		t.Errorf("after a forged approval the flow's sign-off = %+v", a)
	}
	e.approve("Brief", "brief/editor", "v1")
	// Applying the same flow again reopens nothing.
	seedEvent(t, e.st, "brief-flow-again", func(tx *sql.Tx, _ int64) error {
		snap, err := store.ProjectApprovalFlow(tx, "early")
		if err != nil {
			return err
		}
		n, err := store.MaterializeForProject(tx, e.st.Now(), "early", *snap)
		if err == nil && n != 0 {
			err = fmt.Errorf("a second apply inserted %d rows", n)
		}
		return err
	})
	if a := e.row("Brief", "brief/editor", "v1"); a.State != "approved" {
		t.Errorf("after applying the flow again = %+v", a)
	}
}

// TestApprovalListFilters covers project, entity and every-state reads.
func TestApprovalListFilters(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()
	list := func(query string) []model.AwaitingApproval {
		t.Helper()
		var out model.ApprovalListResponse
		e.want(http.StatusOK, "GET", "/api/v1/approvals?"+query, e.admin, nil, &out)
		return out.Approvals
	}
	if n := len(list("project=heat")); n != 7 {
		t.Errorf("%d awaiting in the project, want the report's three and the story's four", n)
	}
	if n := len(list("project=heat&state=approved")); n != 3 {
		t.Errorf("%d approved, want 3", n)
	}
	if n := len(list("project=heat&state=all")); n != 10 {
		t.Errorf("%d in every state, want 10", n)
	}
	if n := len(list("project=nowhere&state=all")); n != 0 {
		t.Errorf("%d in an unknown project", n)
	}
	if n := len(list("entity_kind=deliverable&entity_id=" + e.id[methodology] + "&state=approved")); n != 2 {
		t.Errorf("%d on the methodology, want 2", n)
	}
	e.refused(http.StatusUnprocessableEntity, "GET", "/api/v1/approvals?state=everything", e.admin, nil, "all")
	e.refused(http.StatusUnprocessableEntity, "GET", "/api/v1/approvals?entity_kind=dossier", e.admin, nil, "entity_kind")
}

// TestRenameKeepsVersionReferences: moving a deliverable to another id takes
// along what other deliverables' versions say about it.
func TestRenameKeepsVersionReferences(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()
	e.submit(analysis, commit(2))
	old, moved := e.id[analysis], "HEAT-DEL-50"
	e.want(http.StatusOK, "POST", "/api/v1/refs/rename", e.admin, model.RefRenameInput{From: old, To: moved}, nil)

	var list model.DeliverableVersionListResponse
	e.want(http.StatusOK, "GET", e.versionsPath(methodology), e.admin, nil, &list)
	if got := list.Versions[0].BuiltOn; len(got) != 1 || got[0] != (model.VersionRef{Deliverable: moved, Name: analysis, Revision: "v1"}) {
		t.Errorf("built on %+v", got)
	}
	e.want(http.StatusOK, "GET", e.versionsPath(analysis), e.admin, nil, &list) // the old id still answers
	if len(list.Versions) != 2 || !slices.Equal(list.Versions[0].BuiltOn, []model.VersionRef{{Deliverable: e.id[dataset], Name: dataset, Revision: "v1"}}) {
		t.Errorf("the renamed deliverable's versions = %+v", list.Versions)
	}
}

// TestDecideVersionFromTheWebApp decides as the web app does, from a signed-in
// browser: what the page reads names the revision and says who may decide, and
// the decision is held to the same rules as one made with a token.
func TestDecideVersionFromTheWebApp(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	id := e.row(analysis, "analysis/peer", "v1").ID
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "rana", "name": "Rana",
		"groups": []string{"user", "analysis-reviewers"}, "githubUsername": "ranah",
	})
	decide := func(id int64, in model.DecideApprovalInput) *httptest.ResponseRecorder {
		t.Helper()
		return sessionAPI(t, h, session, "POST", decidePath(id), in)
	}
	read := func(id int64) (d model.ApprovalDetail) {
		t.Helper()
		decodeInto(t, sessionAPI(t, h, session, "GET", fmt.Sprintf("/api/v1/approvals/%d", id), nil), &d)
		return d
	}
	if d := read(id); d.SubjectRevision != "v1" || d.Decide == nil || !d.Decide.Allowed {
		t.Errorf("the page reads revision %q, decide %+v", d.SubjectRevision, d.Decide)
	}
	if rr := decide(id, model.DecideApprovalInput{Verdict: "reject", Revision: "v1"}); rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "say why") {
		t.Errorf("a rejection without a reason = %d %s", rr.Code, rr.Body.String())
	}
	e.submit(analysis, commit(2))
	reject := model.DecideApprovalInput{Verdict: "reject", Revision: "v1", Note: "The model leaks."}
	if rr := decide(id, reject); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "changed after you read it") {
		t.Errorf("a decision on the old version = %d %s", rr.Code, rr.Body.String())
	}
	reject.Revision = "v2"
	if rr := decide(id, reject); rr.Code != http.StatusOK {
		t.Fatalf("decide = %d %s", rr.Code, rr.Body.String())
	}
	if a := e.row(analysis, "analysis/peer", "v2"); a.State != "rejected" || a.DecisionNote == nil || *a.DecisionNote != "The model leaks." {
		t.Errorf("after the decision: %+v", a)
	}
}

// TestSignoffMetrics pins the outcomes of the version counter.
func TestSignoffMetrics(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	e := newSignoffEnvOn(t, st, h, token)
	e.refused(http.StatusConflict, "POST", e.versionsPath(analysis), e.crew, aVersion(commit(1)))
	e.submit(dataset, "d1")
	e.refused(http.StatusForbidden, "POST", e.versionsPath(dataset), e.person["editors"], aVersion("d2"))
	e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew, model.SubmitVersionInput{})
	e.refused(http.StatusBadRequest, "POST", e.versionsPath(dataset), e.crew, []string{"not an object"})
	e.submit(analysis, commit(1))
	a := e.row(analysis, "analysis/peer", "v1")
	e.refused(http.StatusConflict, "POST", decidePath(a.ID), e.person["analysis-reviewers"], model.DecideApprovalInput{Verdict: "approve", Revision: "v0"})
	e.close()
	e.refused(http.StatusConflict, "POST", e.versionsPath(dataset), e.crew, aVersion("d2"))
	e.refused(http.StatusConflict, "POST", decidePath(a.ID), e.person["analysis-reviewers"], model.DecideApprovalInput{Verdict: "approve", Revision: "v1"})

	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_deliverable_versions_total{outcome="submitted"} 2`,
		`worklode_deliverable_versions_total{outcome="refused"} 1`,
		`worklode_deliverable_versions_total{outcome="forbidden"} 1`,
		`worklode_deliverable_versions_total{outcome="invalid"} 2`,
		`worklode_deliverable_versions_total{outcome="closed"} 1`,
		`worklode_deliverable_versions_total{outcome="error"} 0`,
		`worklode_approval_decisions_total{decision="approve",outcome="conflict"} 1`,
		`worklode_approval_decisions_total{decision="approve",outcome="refused_process"} 1`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// raceCodes runs the calls at once and returns their status codes, sorted.
func raceCodes(calls ...func() int) []int {
	codes := make([]int, len(calls))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			<-start
			codes[i] = call()
		})
	}
	close(start)
	wg.Wait()
	slices.Sort(codes)
	return codes
}

func (e *signoffEnv) post(path, token string, body any) func() int {
	return func() int { return doReq(e.t, e.h, "POST", path, token, body).Code }
}

// signoffRaces is how often each race below runs.
const signoffRaces = 20

// TestSignoffRaces: two submits of one version record it once; a decision
// racing a new version either lands on the old one or is refused, never on
// what its approver did not read; two decisions on one row record one; and
// two last sign-offs both land.
func TestSignoffRaces(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.submit(dataset, "d0")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m0")
	ana := e.person["analysis-reviewers"]
	for i := range signoffRaces {
		// Double submit.
		ref := aVersion(commit(1000 + i))
		if got := raceCodes(e.post(e.versionsPath(analysis), e.crew, ref), e.post(e.versionsPath(analysis), e.crew, ref)); !slices.Equal(got, []int{201, 409}) {
			t.Fatalf("round %d: double submit = %v", i, got)
		}

		// A sign-off racing a new version.
		at := e.deliverable(analysis).Version
		row := e.row(analysis, "analysis/peer", at)
		var decided int
		raceCodes(
			func() int {
				decided = e.post(decidePath(row.ID), ana, model.DecideApprovalInput{Verdict: "approve", Revision: at})()
				return decided
			},
			e.post(e.versionsPath(analysis), e.crew, aVersion(commit(2000+i))))
		now := e.deliverable(analysis).Version
		if now == at {
			t.Fatalf("round %d: the submit was lost", i)
		}
		if a := e.row(analysis, "analysis/peer", now); a.State != "awaiting" {
			t.Fatalf("round %d: %s is %s, though nobody read it", i, now, a.State)
		}
		switch decided {
		case http.StatusOK:
			if a := e.row(analysis, "analysis/peer", at); a.State != "approved" {
				t.Fatalf("round %d: the recorded sign-off is %+v", i, a)
			}
		case http.StatusConflict:
		default:
			t.Fatalf("round %d: decision = %d", i, decided)
		}

		// Two decisions on one row.
		row = e.row(analysis, "analysis/peer", now)
		approve := e.post(decidePath(row.ID), ana, model.DecideApprovalInput{Verdict: "approve", Revision: now})
		reject := e.post(decidePath(row.ID), ana, model.DecideApprovalInput{Verdict: "reject", Revision: now, Note: "no"})
		if got := raceCodes(approve, reject); !slices.Equal(got, []int{200, 409}) {
			t.Fatalf("round %d: two decisions = %v", i, got)
		}

		// The last two sign-offs at once, while the analysis changes too.
		m := e.submit(methodology, fmt.Sprintf("m%d", i+1)).Revision
		lead, expert := e.row(methodology, "methodology/science-lead", m), e.row(methodology, "methodology/domain-expert", m)
		in := model.DecideApprovalInput{Verdict: "approve", Revision: m}
		if got := raceCodes(e.post(decidePath(lead.ID), e.person["science-leads"], in),
			e.post(decidePath(expert.ID), e.person["domain-experts"], in),
			e.post(e.versionsPath(analysis), e.crew, aVersion(commit(3000+i)))); !slices.Equal(got, []int{200, 200, 201}) {
			t.Fatalf("round %d: two last sign-offs and a submit = %v", i, got)
		}
	}
}
