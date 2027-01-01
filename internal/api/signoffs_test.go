package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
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

// These tests drive a deliverable from its first version to publication
// through the API, on the flow the instance ships (WL-REQ-124,
// WL-REQ-1607, WL-REQ-1608).

const (
	dataset     = "Dataset / data product"
	analysis    = "Reproducible analysis"
	methodology = "Methodology"
	report      = "Scientific report"
	story       = "Story + social"

	signoffHookSecret = "signoff-hook-secret"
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
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, CatalogWebhookSecret: signoffHookSecret})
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

// enter takes the project into a stage as its lead.
func (e *signoffEnv) enter(stage string) {
	e.t.Helper()
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/stage", e.crew,
		model.EnterStageInput{Stage: stage, Notes: "moving on"}, nil)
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

// impact lists a deliverable's impact questions in one state.
func (e *signoffEnv) impact(name, state string) []model.AwaitingApproval {
	e.t.Helper()
	return slices.DeleteFunc(e.rows(name), func(a model.AwaitingApproval) bool {
		return a.ReviewKind != "impact" || a.State != state
	})
}

// explain writes the note on an impact question as the project's lead.
func (e *signoffEnv) explain(id int64) {
	e.t.Helper()
	seedEvent(e.t, e.st, fmt.Sprintf("explain-%d-%d", id, e.st.Now().UnixNano()), func(tx *sql.Tx, _ int64) error {
		return store.SetImpactNote(tx, id, "cora", "it reaches one table")
	})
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

func (e *signoffEnv) gate(name, version string) model.PublishGate {
	e.t.Helper()
	path := "/api/v1/deliverables/" + e.id[name] + "/publish-gate"
	if version != "" {
		path += "?version=" + version
	}
	var g model.PublishGate
	e.want(http.StatusOK, "GET", path, e.admin, nil, &g)
	if g.Allowed != (len(g.Reasons) == 0) {
		e.t.Errorf("gate of %s: allowed %v with reasons %q", name, g.Allowed, g.Reasons)
	}
	return g
}

func (e *signoffEnv) reportPath(name string) string {
	return "/api/v1/deliverables/" + e.id[name] + "/report"
}

func (e *signoffEnv) publish(name, version string) model.Deliverable {
	e.t.Helper()
	var d model.Deliverable
	e.want(http.StatusOK, "POST", e.reportPath(name), e.crew,
		model.ReportDeliverableInput{State: "published", Version: version}, &d)
	return d
}

// webhook posts a signed catalog delivery saying a deliverable is live.
func (e *signoffEnv) webhook(name, state, version string) {
	e.t.Helper()
	e.webhookAt(name, state, version, e.st.Now())
}

// webhookAt is webhook for something that happened at another moment.
func (e *signoffEnv) webhookAt(name, state, version string, at time.Time) {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{
		"artifact": "cms://" + strings.ReplaceAll(name, " ", "-"), "state": state, "version": version,
		"occurred_at": at.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(signoffHookSecret))
	mac.Write(body)
	req := httptest.NewRequest("POST", "/hooks/catalog", strings.NewReader(string(body)))
	req.Header.Set("X-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-Catalog-Delivery", fmt.Sprintf("%s-%s-%s-%d", name, state, version, e.st.Now().UnixNano()))
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		e.t.Fatalf("webhook = %d, body %s", rr.Code, rr.Body.String())
	}
}

// probeAt posts the prober's report that a deliverable is live, dated at.
func (e *signoffEnv) probeAt(name, state, version string, at time.Time) {
	e.t.Helper()
	e.want(http.StatusOK, "POST", "/api/v1/artifact-reports", e.admin, model.ArtifactReportInput{
		Artifact: "cms://" + strings.ReplaceAll(name, " ", "-"), State: state, Version: version,
		DedupeKey: fmt.Sprintf("%s-%s-%d", name, version, e.st.Now().UnixNano()), OccurredAt: at.UTC().Format(time.RFC3339Nano),
	}, nil)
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
	e.enter("research")
	e.submit(dataset, "2026-01")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	e.signOff(methodology, "v1")
}

// TestDeliverableLife takes one deliverable from its first version, through
// a request for changes, a new version and three sign-offs, to live.
func TestDeliverableLife(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()

	g := e.gate(report, "")
	if g.Allowed || g.Version != "" || len(g.SignOffs) != 3 || !strings.Contains(g.Reasons[0], "No version") {
		t.Errorf("gate before the first version = %+v", g)
	}
	e.enter("report")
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
	g = e.gate(report, "")
	if g.Allowed || len(g.Reasons) != 2 || !strings.Contains(strings.Join(g.Reasons, " "), "Changes were asked for by the journalists") {
		t.Errorf("gate after a request for changes = %+v", g)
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
	e.refused(http.StatusConflict, "POST", e.reportPath(report), e.crew,
		model.ReportDeliverableInput{State: "published"}, "Waiting for the journalists", "Waiting for the domain experts")
	e.signOff(report, "v2")

	g = e.gate(report, "")
	if !g.Allowed || g.Version != "v2" || g.Published || len(g.SignOffs) != 3 {
		t.Errorf("gate after every sign-off = %+v", g)
	}
	if old := e.gate(report, "v1"); old.Allowed || !strings.Contains(old.Reasons[0], "not the current version") {
		t.Errorf("gate of v1 = %+v", old)
	}
	if byRef := e.gate(report, "draft-2"); !byRef.Allowed || byRef.Version != "v2" {
		t.Errorf("gate by ref = %+v", byRef)
	}
	if none := e.gate(report, "draft-9"); none.Allowed || none.Version != "draft-9" {
		t.Errorf("gate of an unknown version = %+v", none)
	}
	d := e.publish(report, "v2")
	if d.ReportedState != "published" || d.Version != "v2" || d.ReportedVersion != "v2" {
		t.Errorf("after publishing: %+v", d)
	}
	if g := e.gate(report, ""); !g.Published || !g.Allowed {
		t.Errorf("gate after publishing = %+v", g)
	}

	// A third version is not live, whatever the second one was.
	e.submit(report, "draft-3")
	if g := e.gate(report, ""); g.Published || g.Allowed || g.Version != "v3" {
		t.Errorf("gate after v3 = %+v", g)
	}
	if d := e.deliverable(report); d.Version != "v3" || d.ReportedVersion != "v2" {
		t.Errorf("after v3: %+v", d)
	}

	var list model.DeliverableVersionListResponse
	e.want(http.StatusOK, "GET", e.versionsPath(report), e.admin, nil, &list)
	if len(list.Versions) != 3 || list.Versions[0].Revision != "v3" || list.Versions[2].Ref != "draft-1" ||
		!slices.Equal(list.Versions[2].BuiltOn, wantBuiltOn) || list.Versions[1].Note != "what changed" {
		t.Errorf("versions = %+v", list.Versions)
	}
}

// TestNoSignOffRequired: a dataset has no lanes, so a version alone is
// enough, and the gate shows that none is required.
func TestNoSignOffRequired(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew,
		model.ReportDeliverableInput{State: "published"}, "No version has been submitted")
	e.submit(dataset, "2026-01")
	g := e.gate(dataset, "")
	if !g.Allowed || g.SignOffs == nil || len(g.SignOffs) != 0 {
		t.Errorf("gate = %+v, want allowed with no sign-off required", g)
	}
	e.publish(dataset, "")
	if !e.gate(dataset, "").Published {
		t.Error("the dataset does not count as published")
	}
}

func TestSubmitVersionRefusals(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)

	e.refused(http.StatusConflict, "POST", e.versionsPath(dataset), e.crew, aVersion("d1"), "research stage", "lead")
	e.enter("research")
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
	e.refused(http.StatusConflict, "POST", e.versionsPath(report), e.crew, aVersion("r1"), "report stage")
	e.enter("report")
	e.submit(report, "r1")
	e.submit(dataset, "d2") // later stages are fine
	e.enter("research")
	e.refused(http.StatusConflict, "POST", e.versionsPath(report), e.crew, aVersion("r2"), "report stage")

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
	e.enter("research")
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
	if g := e.gate(analysis, ""); g.Allowed || !strings.Contains(g.Reasons[0], "Turned down by the analysis reviewers") {
		t.Errorf("gate after a rejection = %+v", g)
	}

	e.submit(analysis, commit(3))
	a := e.row(analysis, "analysis/peer", "v3")
	e.close()
	e.refused(http.StatusConflict, "POST", decidePath(a.ID), ana, verdict("approve", "v3", ""), "closed")
	if g := e.gate(analysis, ""); g.Allowed || !strings.Contains(g.Reasons[0], "closed") {
		t.Errorf("gate of a closed project = %+v", g)
	}
}

// TestNamedReviewerDecides: a lane the project gave to one person takes no
// one else's decision, whatever role they hold.
func TestNamedReviewerDecides(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	noor := humanToken(t, e.st, "noor", "noorh", []string{"user"})
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/approval-flow", e.admin,
		model.ApplyApprovalFlowInput{Name: "story", Reviewers: map[string]string{"analysis/peer": "noor"}}, nil)
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	a := e.row(analysis, "analysis/peer", "v1")
	if g := e.gate(analysis, ""); !strings.Contains(g.Reasons[0], "Waiting for noor") {
		t.Errorf("gate = %+v", g)
	}
	in := model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}
	e.refused(http.StatusForbidden, "POST", decidePath(a.ID), e.person["analysis-reviewers"], in, "waits for the reviewer it names")
	e.want(http.StatusOK, "POST", decidePath(a.ID), noor, in, nil)
	if g := e.gate(analysis, ""); !g.Allowed {
		t.Errorf("gate = %+v", g)
	}
}

// TestUpstreamChangeAsksOnlyDependents: a new analysis asks everything built
// directly on it whether its sign-offs hold, once, and touches nothing else.
func TestUpstreamChangeAsksOnlyDependents(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	e.research()
	e.enter("report")
	e.submit(report, "r1")
	e.signOff(report, "v1")
	e.enter("story")
	e.submit(story, "s1")
	e.approve(story, "story/editor", "v1")
	before := map[string][]model.AwaitingApproval{}
	for _, name := range []string{dataset, methodology, report, story} {
		before[name] = e.rows(name)
	}

	e.submit(analysis, commit(2))

	for _, name := range []string{dataset, story} {
		if got := e.rows(name); !slices.EqualFunc(got, before[name], sameRow) {
			t.Errorf("%s changed: %+v, was %+v", name, got, before[name])
		}
	}
	for _, name := range []string{methodology, report} {
		reviews := slices.DeleteFunc(e.rows(name), func(a model.AwaitingApproval) bool { return a.ReviewKind == "impact" })
		if !slices.EqualFunc(reviews, before[name], sameRow) {
			t.Errorf("%s's sign-offs changed: %+v", name, reviews)
		}
		if qs := e.impact(name, "awaiting"); len(qs) != 1 || qs[0].SubjectRevision != "v1+"+e.id[analysis]+"@v2" {
			t.Errorf("%s's questions = %+v, want one", name, qs)
		}
		if g := e.gate(name, ""); g.Allowed || len(g.Impact) != 1 || !strings.Contains(g.Reasons[0], analysis) {
			t.Errorf("gate of %s = %+v", name, g)
		}
	}
	// The peer's sign-off is on v1; v2 waits for its own.
	if a := e.row(analysis, "analysis/peer", "v2"); a.State != "awaiting" {
		t.Errorf("analysis v2 = %+v", a)
	}

	// Another analysis before anybody answered moves the question along.
	e.submit(analysis, commit(3))
	q := e.impact(methodology, "awaiting")
	if len(q) != 1 || q[0].SubjectRevision != "v1+"+e.id[analysis]+"@v3" {
		t.Fatalf("methodology's questions after v3 = %+v", q)
	}

	// The Crew says what it means; a prior approver of the methodology
	// confirms. Nobody else may, and not on what they did not read.
	cora := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "cora", "name": "Cora", "groups": []string{"user"}, "githubUsername": "corah",
	})
	note := func(id int64, text string, code int, words string) {
		t.Helper()
		path := fmt.Sprintf("/api/v1/approvals/%d/note", id)
		if rr := sessionAPI(t, h, cora, "POST", path, model.ApprovalNoteInput{Note: model.Markdown(text)}); rr.Code != code ||
			!strings.Contains(rr.Body.String(), words) {
			t.Errorf("note %q on %d = %d %s, want %d and %q", text, id, rr.Code, rr.Body, code, words)
		}
	}
	note(q[0].ID, "Same estimator, more cities.", http.StatusOK, "Same estimator, more cities.")
	note(q[0].ID, " ", http.StatusUnprocessableEntity, "needs text")
	note(e.row(methodology, "methodology/science-lead", "v1").ID, "x", http.StatusUnprocessableEntity, "not an impact review")
	hold := model.DecideApprovalInput{Verdict: "approve", Revision: q[0].SubjectRevision}
	e.refused(http.StatusForbidden, "POST", decidePath(q[0].ID), e.person["journalists"], hold, "still holds")
	e.refused(http.StatusConflict, "POST", decidePath(q[0].ID), e.person["science-leads"],
		model.DecideApprovalInput{Verdict: "approve", Revision: "v1+" + e.id[analysis] + "@v2"}, "changed after you read it")
	hold.NoteSHA256 = store.TextSHA256("Same estimator.")
	e.refused(http.StatusConflict, "POST", decidePath(q[0].ID), e.person["science-leads"], hold, "changed the note")
	hold.NoteSHA256 = e.gate(methodology, "").Impact[0].NoteSHA256
	e.want(http.StatusOK, "POST", decidePath(q[0].ID), e.person["science-leads"], hold, nil)
	if g := e.gate(methodology, ""); !g.Allowed {
		t.Errorf("gate of the methodology after confirming = %+v", g)
	}
	note(q[0].ID, "late", http.StatusConflict, "already been decided")

	// The buddy says the report does not hold: its own three open again.
	q = e.impact(report, "awaiting")
	note(q[0].ID, "Table 2 needs the new cities.", http.StatusOK, "Table 2")
	e.refused(http.StatusUnprocessableEntity, "POST", decidePath(q[0].ID), e.person["report-buddies"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: q[0].SubjectRevision}, "say why")
	e.want(http.StatusOK, "POST", decidePath(q[0].ID), e.person["report-buddies"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: q[0].SubjectRevision, Note: "Table 2 is wrong now."}, nil)
	for _, lane := range []string{"report/buddy", "report/expert", "report/journalist"} {
		if a := e.row(report, lane, "v1"); a.State != "awaiting" || a.ResolvingActor != nil {
			t.Errorf("%s after reopening = %+v", lane, a)
		}
	}
	e.refused(http.StatusConflict, "POST", decidePath(q[0].ID), e.person["report-buddies"],
		model.DecideApprovalInput{Verdict: "approve", Revision: q[0].SubjectRevision}, "already been decided")
	if !slices.EqualFunc(e.rows(story), before[story], sameRow) {
		t.Errorf("reopening the report changed the story: %+v", e.rows(story))
	}
	if g := e.gate(report, ""); g.Allowed || len(g.Impact) != 0 || len(g.Reasons) != 3 {
		t.Errorf("gate of the report after reopening = %+v", g)
	}
	// Everyone signs again on the same version, and it can be published.
	e.signOff(report, "v1")
	if g := e.gate(report, ""); !g.Allowed {
		t.Errorf("gate of the report after signing again = %+v", g)
	}
}

func sameRow(a, b model.AwaitingApproval) bool {
	return a.ID == b.ID && a.State == b.State && a.SubjectRevision == b.SubjectRevision
}

// TestCloseWithAnOpenQuestion: whether a sign-off still holds is unfinished
// work like an open task. The lead takes the project on, and closes it, by
// saying what happens to it (WL-REQ-1602). Afterwards the question can be read
// as it stood, and nobody can answer it.
func TestCloseWithAnOpenQuestion(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{WebOpen: true, CatalogWebhookSecret: signoffHookSecret})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	live := func(name, revision string) {
		t.Helper()
		e.signOff(name, revision)
		e.publish(name, "")
	}
	e.enter("research")
	e.submit(dataset, "d1")
	live(dataset, "v1")
	e.submit(analysis, commit(1))
	live(analysis, "v1")
	e.submit(methodology, "m1")
	live(methodology, "v1")
	e.enter("report")
	e.submit(report, "r1")
	live(report, "v1")
	e.enter("story")
	e.submit(story, "s1")
	live(story, "v1")

	// The report is signed off and live, and then changes under the story.
	e.submit(report, "r2")
	live(report, "v2")
	const asks = "Story + social has an open question: do its sign-offs still hold now that Scientific report has a new version (v2)? "
	first := asks + "First, cora writes what that changes, then "
	stage := func() model.ProjectStage {
		t.Helper()
		var ps model.ProjectStage
		e.want(http.StatusOK, "GET", "/api/v1/projects/heat/stage", e.crew, nil, &ps)
		return ps
	}
	at := stage()
	if !at.Published || at.NextBlocked != "" || !at.NeedsReason || len(at.Unfinished) != 1 || !strings.HasPrefix(at.Unfinished[0], first) {
		t.Fatalf("before External Distribution = %+v", at)
	}
	go4it := model.EnterStageInput{Stage: "distribution"}
	e.refused(http.StatusUnprocessableEntity, "POST", "/api/v1/projects/heat/stage", e.crew, go4it, "say why", asks)
	go4it.Notes = "The newsletter goes out today."
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/stage", e.crew, go4it, nil)

	const shut = "/api/v1/projects/heat/close"
	if at := stage(); at.RecommendClosure || at.CloseBlocked != "" || !at.NeedsReason || len(at.Unfinished) != 1 || !strings.HasPrefix(at.Unfinished[0], first) {
		t.Errorf("in External Distribution = %+v", at)
	}
	e.refused(http.StatusUnprocessableEntity, "POST", shut, e.crew, model.CloseProjectInput{Notes: "  "},
		"questions about sign-offs are still open, so say what happens to them", first)
	q := e.impact(story, "awaiting")[0]
	e.explain(q.ID)
	e.refused(http.StatusUnprocessableEntity, "POST", shut, e.crew, model.CloseProjectInput{}, asks)
	if at := stage(); len(at.Unfinished) != 1 || strings.Contains(at.Unfinished[0], "First") {
		t.Errorf("after the note = %+v", at.Unfinished)
	}
	task := createTaskViaAPI(t, e.h, e.admin, map[string]any{"project": "heat", "title": "Send the newsletter", "priority": "low", "kind": "chore"})["id"].(string)
	e.refused(http.StatusUnprocessableEntity, "POST", shut, e.crew, model.CloseProjectInput{},
		"questions about sign-offs and tasks are still open", task, asks)
	e.want(http.StatusOK, "POST", shut, e.crew, model.CloseProjectInput{Notes: "The story keeps to v1 of the report."}, nil)

	// It stays readable as it was left, on nobody's desk.
	left := e.impact(story, "awaiting")
	if len(left) != 1 || left[0].ID != q.ID || left[0].Note == nil || left[0].WaitingOn != "nobody" {
		t.Fatalf("the question after the close = %+v", left)
	}
	listed := func(query string) bool {
		var list model.ApprovalListResponse
		e.want(http.StatusOK, "GET", "/api/v1/approvals"+query, e.crew, nil, &list)
		return slices.ContainsFunc(list.Approvals, func(a model.AwaitingApproval) bool { return a.ID == q.ID })
	}
	if listed("") || !listed("?project=heat") || !listed("?state=all") {
		t.Error("the queue of all projects asks for an answer nobody can give, or the project's own list lost the question")
	}
	g := e.gate(story, "")
	if len(g.Impact) != 1 || g.Impact[0].ID != q.ID || !strings.Contains(strings.Join(g.Reasons, " "),
		"Nobody had said whether the sign-offs of v1 still hold when the project closed.") {
		t.Errorf("gate after the close = %+v", g)
	}
	if at := stage(); at.ClosedAt == nil || at.NeedsReason || !at.Published {
		t.Errorf("after the close = %+v", at)
	}
	const closed = "this project is closed"
	note := fmt.Sprintf("/api/v1/approvals/%d/note", q.ID)
	cora := sessionFor(t, h, iss, map[string]any{"preferred_username": "cora", "name": "cora", "groups": []string{"user"}, "githubUsername": "corah"})
	if rr := sessionAPI(t, h, cora, "POST", note, model.ApprovalNoteInput{Note: "It changes a table."}); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), closed) {
		t.Errorf("a note after the close = %d: %s", rr.Code, rr.Body)
	}
	for _, who := range []string{e.crew, e.person["publishers"], e.person["editors"]} {
		for _, verdict := range []string{"approve", "request_changes"} {
			e.refused(http.StatusConflict, "POST", decidePath(q.ID), who,
				model.DecideApprovalInput{Verdict: verdict, Revision: q.SubjectRevision, Note: "x"}, closed)
		}
	}
	if now := e.impact(story, "awaiting"); len(now) != 1 || *now[0].Note != *left[0].Note {
		t.Errorf("the refusals changed the question: %+v", now)
	}
}

// TestQuestionEndsWithItsVersion: a dependent's new version is built on the
// new upstream, so the question about the old one goes.
func TestQuestionEndsWithItsVersion(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()
	e.submit(analysis, commit(2))
	if n := len(e.impact(methodology, "awaiting")); n != 1 {
		t.Fatalf("%d questions, want 1", n)
	}
	v := e.submit(methodology, "m2")
	if v.BuiltOn[0].Revision != "v2" {
		t.Errorf("built on %+v", v.BuiltOn)
	}
	if qs := e.impact(methodology, "awaiting"); len(qs) != 0 {
		t.Errorf("questions left = %+v", qs)
	}
	// Nobody signed the new methodology off yet, so nobody is asked.
	e.submit(analysis, commit(3))
	if qs := e.impact(methodology, "awaiting"); len(qs) != 0 {
		t.Errorf("questions about an unsigned version = %+v", qs)
	}
}

// TestWebhookPublishWithoutSignOffs: the CMS says what really happened. It
// is recorded and shown, and counts as published only once the sign-offs of
// that very version are there.
func TestWebhookPublishWithoutSignOffs(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.webhook(analysis, "published", "")
	if d := e.deliverable(analysis); d.ReportedState != "published" || d.ReportedVersion != "" {
		t.Errorf("live before any version: %+v", d)
	}
	if g := e.gate(analysis, ""); g.Published || !strings.Contains(strings.Join(g.Reasons, " "), "never submitted") {
		t.Errorf("gate = %+v", g)
	}

	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.webhook(analysis, "published", commit(1))
	if d := e.deliverable(analysis); d.ReportedVersion != "v1" || d.ReportedProvenance != "observed" {
		t.Errorf("live v1: %+v", d)
	}
	g := e.gate(analysis, "")
	if g.Published || g.Allowed || !strings.Contains(strings.Join(g.Reasons, " "), "already live without every sign-off") {
		t.Errorf("gate of a live version without its sign-off = %+v", g)
	}
	e.signOff(analysis, "v1")
	if g := e.gate(analysis, ""); !g.Published || !g.Allowed {
		t.Errorf("gate once it is signed off = %+v", g)
	}

	// v2 is submitted. The CMS says "updated" without saying to what: that
	// may still be v1, so v2 does not count as live, not even once signed.
	e.submit(analysis, commit(2))
	e.webhook(analysis, "updated", "")
	if d := e.deliverable(analysis); d.ReportedState != "updated" || d.ReportedVersion != "" {
		t.Errorf("an unnamed update: %+v", d)
	}
	e.signOff(analysis, "v2")
	if g := e.gate(analysis, ""); g.Published || !g.Allowed {
		t.Errorf("gate of v2, signed but not known live = %+v", g)
	}
	e.webhook(analysis, "updated", "")
	if g := e.gate(analysis, ""); !g.Published {
		t.Errorf("gate after an update of a signed v2 = %+v", g)
	}
	// A version Worklode never saw is shown by its own name.
	e.webhook(analysis, "updated", "hotfix")
	if d := e.deliverable(analysis); d.ReportedVersion != "hotfix" {
		t.Errorf("an unknown version live: %+v", d)
	}
	if e.gate(analysis, "").Published {
		t.Error("an unknown version counts as published")
	}
	e.webhook(analysis, "removed", "")
	if e.gate(analysis, "").Published {
		t.Error("a removed deliverable counts as published")
	}
}

// TestEmittersOwnVersionNumber: an emitter counts its versions too. Its "v2" is
// Worklode's v2 only when that existed as it was reported, whatever the date on
// the report.
func TestEmittersOwnVersionNumber(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	// A clock with whole seconds, as Worklode's own prober has, says when it was
	// to the second: v1 was there.
	e.webhookAt(dataset, "published", "v1", e.st.Now().Truncate(time.Second))
	if d := e.deliverable(dataset); d.ReportedVersion != "v1" || !e.gate(dataset, "").Published {
		t.Errorf("a report of v1 in whole seconds = %+v", d)
	}
	for i, report := range []func(own string){
		func(own string) { e.webhook(dataset, "published", own) },
		func(own string) { e.probeAt(dataset, "published", own, e.st.Now()) },
		func(own string) { e.probeAt(dataset, "published", own, e.st.Now().Add(48*time.Hour)) },
		// The report before this one said it was about a later day, and still
		// does not outrank it.
		func(own string) { e.webhookAt(dataset, "published", own, e.st.Now().Add(24*time.Hour)) },
	} {
		own := fmt.Sprintf("v%d", i+2)
		report(own)
		if d := e.deliverable(dataset); d.ReportedVersion != own {
			t.Errorf("report %d: %q is live, want the emitter's own %s", i, d.ReportedVersion, own)
		}
		e.submit(dataset, "d"+own)
		if d := e.deliverable(dataset); d.Version != own || d.ReportedVersion != "" || e.gate(dataset, "").Published {
			t.Errorf("report %d: the emitter's own %s counts as Worklode's: %+v", i, own, d)
		}
	}
}

// TestLateReportCountsWhatWasSignedThen: a report that names no version is
// judged by the sign-offs of its own moment, not by those given since.
func TestLateReportCountsWhatWasSignedThen(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.research()
	e.submit(analysis, commit(2))
	e.submit(methodology, "m2")
	then := e.st.Now()
	e.signOff(analysis, "v2")
	e.signOff(methodology, "v2")
	for name, late := range map[string]func(name, state, version string, at time.Time){
		analysis: e.webhookAt, methodology: e.probeAt,
	} {
		late(name, "updated", "", then)
		if d := e.deliverable(name); d.ReportedState != "updated" || d.ReportedVersion != "" || e.gate(name, "").Published {
			t.Errorf("%s: a report from before the sign-offs counts for v2: %+v", name, d)
		}
		late(name, "updated", "", e.st.Now())
		if d := e.deliverable(name); d.ReportedVersion != "v2" || !e.gate(name, "").Published {
			t.Errorf("%s: a report after the sign-offs does not count for v2: %+v", name, d)
		}
	}
}

// TestMilestoneCountsOnlyPublished: milestone progress and the publish gate
// agree about what is live.
func TestMilestoneCountsOnlyPublished(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	var m model.Milestone
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/milestones", e.admin,
		model.CreateMilestoneInput{Title: "Internal review"}, &m)
	for _, name := range []string{dataset, analysis} {
		e.want(http.StatusOK, "PATCH", "/api/v1/deliverables/"+e.id[name], e.admin,
			model.EditDeliverableInput{Milestone: &m.ID}, nil)
	}
	live := func(want int) {
		t.Helper()
		var one model.MilestoneDetail
		e.want(http.StatusOK, "GET", "/api/v1/milestones/"+m.ID, e.admin, nil, &one)
		var all model.MilestoneListResponse
		e.want(http.StatusOK, "GET", "/api/v1/projects/heat/milestones", e.admin, nil, &all)
		if one.Progress.DeliverablesLive != want || all.Milestones[0].Progress.DeliverablesLive != want {
			t.Errorf("live = %d alone and %d listed, want %d",
				one.Progress.DeliverablesLive, all.Milestones[0].Progress.DeliverablesLive, want)
		}
	}
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.webhook(analysis, "published", commit(1))
	live(0)
	e.publish(dataset, "")
	live(1)
	e.signOff(analysis, "v1")
	live(2)
}

// TestReportRefusals covers the person's report on a governed deliverable.
func TestReportRefusals(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(dataset, "d2")
	in := func(state, version string) model.ReportDeliverableInput {
		return model.ReportDeliverableInput{State: state, Version: version}
	}
	e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew, in("published", "v1"), "v1 is not the current version")
	e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew, in("updated", "nope"), "Nobody submitted")
	e.refused(http.StatusUnprocessableEntity, "POST", e.reportPath(dataset), e.crew, in("removed", "nope"), "Nobody submitted")
	if d := e.deliverable(dataset); d.ReportedState != "" {
		t.Errorf("a refused report was filed: %+v", d)
	}
	e.publish(dataset, "d2")
	// Anything but live needs no sign-off: a page that is down is down.
	e.want(http.StatusOK, "POST", e.reportPath(dataset), e.crew, in("failed", ""), nil)
	if d := e.deliverable(dataset); d.ReportedState != "failed" || d.ReportedVersion != "v2" {
		t.Errorf("after a failure: %+v", d)
	}
	e.close()
	e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew, in("published", ""), "closed")

	// Without a flow a person reports what they see, as before.
	createProject(t, e.st, "plain")
	var d model.Deliverable
	e.want(http.StatusCreated, "POST", "/api/v1/projects/plain/deliverables", e.admin, model.CreateDeliverableInput{Name: "Docs"}, &d)
	e.want(http.StatusOK, "POST", "/api/v1/deliverables/"+d.ID+"/report", e.admin, in("published", ""), &d)
	var g model.PublishGate
	e.want(http.StatusOK, "GET", "/api/v1/deliverables/"+d.ID+"/publish-gate", e.admin, nil, &g)
	if !g.Allowed || !g.Published {
		t.Errorf("gate without a flow = %+v", g)
	}
	e.refused(http.StatusNotFound, "GET", "/api/v1/deliverables/HEAT-DEL-99/publish-gate", e.admin, nil)
	e.refused(http.StatusNotFound, "GET", "/api/v1/deliverables/HEAT-DEL-99/versions", e.admin, nil)
}

// TestAmbiguousVersionName: a name that is one version's number and another
// version's own name is never guessed at.
func TestAmbiguousVersionName(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "v2")
	e.submit(dataset, "fixed")
	if g := e.gate(dataset, "v2"); g.Allowed || !strings.Contains(g.Reasons[0], "another") {
		t.Errorf("gate of an ambiguous name = %+v", g)
	}
	if d := e.publish(dataset, ""); d.ReportedVersion != "v2" || !e.gate(dataset, "").Published {
		t.Errorf("published without naming it: %+v", d)
	}
	e.webhook(dataset, "updated", "v2")
	if e.gate(dataset, "").Published {
		t.Error("an ambiguous webhook counts as published")
	}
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
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	legal := e.row(analysis, "legal", "v1")
	e.want(http.StatusOK, "POST", decidePath(legal.ID), e.admin, model.DecideApprovalInput{Verdict: "approve", Revision: "v1"}, nil)
	if g := e.gate(analysis, ""); g.Allowed || len(g.SignOffs) != 2 {
		t.Errorf("gate with only the extra lane approved = %+v", g)
	}
	e.submit(analysis, commit(2))
	if a := e.row(analysis, "legal", "v2"); a.State != "awaiting" {
		t.Errorf("the extra lane on v2 = %+v", a)
	}
}

// TestSignOffAddedByHand: a sign-off somebody on the Crew asks for beside the
// flow's holds up publishing until it is given on that version (WL-REQ-1607).
func TestSignOffAddedByHand(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	in := model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: "legal", Role: "editors"}
	e.refused(http.StatusForbidden, "POST", "/api/v1/approvals", e.person["editors"], in, "only somebody on this project's Crew")
	if g := e.gate(dataset, ""); !g.Allowed {
		t.Fatalf("gate before anybody asked = %+v", g)
	}

	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew, in, nil)
	g := e.gate(dataset, "")
	if g.Allowed || !slices.Equal(g.Reasons, []string{"Waiting for the editors to sign off (legal)."}) || len(g.SignOffs) != 1 {
		t.Errorf("gate with a sign-off added by hand = %+v", g)
	}
	e.refused(http.StatusConflict, "POST", e.reportPath(dataset), e.crew,
		model.ReportDeliverableInput{State: "published"}, "Waiting for the editors to sign off (legal)")
	e.approve(dataset, "legal", "v1")
	e.publish(dataset, "")
	if g := e.gate(dataset, ""); !g.Allowed || !g.Published {
		t.Errorf("gate once it is given = %+v", g)
	}

	// An administrator adds one that names nobody. It is open on what is live
	// already, so that no longer counts.
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.admin,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset]}, nil)
	if g := e.gate(dataset, ""); g.Published || g.Allowed || g.Reasons[0] != "Waiting for somebody to sign off (added by hand)." {
		t.Errorf("gate with one that names nobody = %+v", g)
	}
	open := e.row(dataset, "", "v1")
	e.want(http.StatusOK, "POST", decidePath(open.ID), e.person["editors"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: "v1", Note: "Name the source."}, nil)
	if g := e.gate(dataset, ""); g.Allowed || g.Reasons[0] != "Changes were asked for by somebody (added by hand)." {
		t.Errorf("gate after a request for changes = %+v", g)
	}

	// Both are asked again on the next version.
	e.submit(dataset, "d2")
	if g := e.gate(dataset, ""); g.Allowed || len(g.Reasons) != 2 {
		t.Errorf("gate of the next version = %+v", g)
	}
	for _, lane := range []string{"legal", ""} {
		e.want(http.StatusOK, "POST", decidePath(e.row(dataset, lane, "v2").ID), e.person["editors"],
			model.DecideApprovalInput{Verdict: "approve", Revision: "v2"}, nil)
	}
	if g := e.gate(dataset, ""); !g.Allowed {
		t.Errorf("gate of the next version, signed = %+v", g)
	}

	// What was asked for after a report changes nothing about which version the
	// report was of.
	e.submit(analysis, commit(1))
	e.submit(analysis, commit(2))
	e.signOff(analysis, "v2")
	then := e.st.Now()
	in.EntityID = e.id[analysis]
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew, in, nil)
	e.webhookAt(analysis, "updated", "", then)
	if d := e.deliverable(analysis); d.ReportedVersion != "v2" || e.gate(analysis, "").Published {
		t.Errorf("a late report of v2 = %+v", d)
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
	e.enter("research")
	const bad = "a\x00b"
	for _, c := range []struct {
		path  string
		body  any
		field string
	}{
		{e.versionsPath(dataset), model.SubmitVersionInput{Ref: bad}, "ref"},
		{e.versionsPath(dataset), model.SubmitVersionInput{Ref: "d1", Note: bad}, "note"},
		{"/api/v1/projects/heat/stage", model.EnterStageInput{Stage: "report", Notes: bad}, "notes"},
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
	for _, q := range []string{"%00", "a%00b", "%ff"} {
		e.field("GET", "/api/v1/deliverables/"+e.id[dataset]+"/publish-gate?version="+q, e.crew, nil, "version")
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
			{"GET", "/api/v1/projects/" + id + "/stage", nil},
			{"POST", "/api/v1/projects/" + id + "/deliverables", model.CreateDeliverableInput{Name: "x"}},
			{"GET", "/api/v1/deliverables/" + id + "/publish-gate", nil},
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

// TestSignOffsOnTheActivityPage: who approved what, and who said that it is
// live, is on the project's page for everybody who can read it.
func TestSignOffsOnTheActivityPage(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	e.enter("research")
	e.submit(dataset, "d1")
	e.publish(dataset, "")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	a := e.row(methodology, "methodology/science-lead", "v1")
	e.want(http.StatusOK, "POST", decidePath(a.ID), e.person["science-leads"],
		model.DecideApprovalInput{Verdict: "request_changes", Revision: "v1", Note: "Say why these cities."}, nil)
	e.signOff(methodology, "v1")
	e.approve(methodology, "methodology/science-lead", "v1")
	e.submit(analysis, commit(2))
	q := e.impact(methodology, "awaiting")[0]
	e.explain(q.ID)
	e.want(http.StatusOK, "POST", decidePath(q.ID), e.person["domain-experts"],
		model.DecideApprovalInput{Verdict: "approve", Revision: q.SubjectRevision}, nil)
	e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew,
		model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: "legal", Role: "editors"}, nil)

	want := []string{
		"Cora asked for a sign-off of the deliverable “Dataset / data product”",
		"Dora said that the sign-offs of the deliverable “Methodology” still hold",
		"Sol approved the deliverable “Methodology”",
		"Dora approved the deliverable “Methodology”",
		"Sol asked for changes to the deliverable “Methodology”",
		"Cora reported the deliverable “Dataset / data product” as published",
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
	if g := e.gate("Brief", ""); g.Allowed || len(g.SignOffs) != 1 || g.SignOffs[0].State != "awaiting" {
		t.Errorf("gate after a forged approval = %+v", g)
	}
	e.approve("Brief", "brief/editor", "v1")
	if g := e.gate("Brief", ""); !g.Allowed {
		t.Errorf("gate after the editor signed = %+v", g)
	}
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
	if g := e.gate("Brief", ""); !g.Allowed {
		t.Errorf("gate after applying the flow again = %+v", g)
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
// along what other deliverables' versions and open questions say about it.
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
	e.submit(analysis, commit(3))
	q := e.impact(methodology, "awaiting")
	if len(q) != 1 || q[0].SubjectRevision != "v1+"+moved+"@v3" {
		t.Fatalf("the question after the rename = %+v", q)
	}
	if g := e.gate(methodology, ""); len(g.Impact) != 1 || !strings.Contains(g.Reasons[0], analysis) {
		t.Errorf("gate = %+v", g)
	}
}

// TestDecideVersionFromTheWebApp decides as the web app does, from a signed-in
// browser: what the page reads names the revision and says who may decide, and
// the decision is held to the same rules as one made with a token.
func TestDecideVersionFromTheWebApp(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	e := newSignoffEnvOn(t, st, h, seedActor(t, st, "alice", "human", "Alice", true))
	e.enter("research")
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

	// An impact question names the pair it asks about, and waits for its note.
	e.submit(analysis, commit(3))
	if rr := decide(e.row(analysis, "analysis/peer", "v3").ID, model.DecideApprovalInput{Verdict: "approve", Revision: "v3"}); rr.Code != http.StatusOK {
		t.Fatalf("approve = %d %s", rr.Code, rr.Body.String())
	}
	e.submit(dataset, "d2")
	q := e.impact(analysis, "awaiting")
	if len(q) != 1 {
		t.Fatalf("questions = %+v", q)
	}
	d := read(q[0].ID)
	if d.SubjectRevision != q[0].SubjectRevision || d.Decide == nil || d.Decide.Allowed || !strings.Contains(d.Decide.Reason, "Nobody has written yet") {
		t.Errorf("before the note the page reads revision %q, decide %+v", d.SubjectRevision, d.Decide)
	}
	confirm := model.DecideApprovalInput{Verdict: "approve", Revision: q[0].SubjectRevision}
	if rr := decide(q[0].ID, confirm); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "once cora has done that") {
		t.Errorf("confirming before the note = %d %s", rr.Code, rr.Body.String())
	}
	e.explain(q[0].ID)
	if d := read(q[0].ID); !d.Decide.Allowed {
		t.Errorf("after the note, decide %+v", d.Decide)
	}
	if rr := decide(q[0].ID, confirm); rr.Code != http.StatusOK {
		t.Errorf("confirm = %d %s", rr.Code, rr.Body.String())
	}
	if g := e.gate(analysis, ""); !g.Allowed {
		t.Errorf("gate = %+v", g)
	}
}

// TestSignoffMetrics pins the outcomes of the version and gate counters.
func TestSignoffMetrics(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	e := newSignoffEnvOn(t, st, h, token)
	e.refused(http.StatusConflict, "POST", e.versionsPath(dataset), e.crew, aVersion("d1"))
	e.enter("research")
	e.gate(dataset, "")
	e.submit(dataset, "d1")
	e.gate(dataset, "")
	e.refused(http.StatusForbidden, "POST", e.versionsPath(dataset), e.person["editors"], aVersion("d2"))
	e.refused(http.StatusUnprocessableEntity, "POST", e.versionsPath(dataset), e.crew, model.SubmitVersionInput{})
	e.refused(http.StatusBadRequest, "POST", e.versionsPath(dataset), e.crew, []string{"not an object"})
	e.refused(http.StatusNotFound, "GET", "/api/v1/deliverables/HEAT-DEL-99/publish-gate", e.crew, nil)
	e.submit(analysis, commit(1))
	e.refused(http.StatusConflict, "POST", e.reportPath(analysis), e.crew, model.ReportDeliverableInput{State: "published"})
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
		`worklode_publish_gate_total{outcome="allowed"} 1`,
		`worklode_publish_gate_total{outcome="blocked"} 1`,
		`worklode_publish_gate_total{outcome="not_found"} 1`,
		`worklode_publish_gate_total{outcome="error"} 0`,
		`worklode_deliverable_reports_total{outcome="refused",source="cli"} 1`,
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
	e.enter("research")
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
		if e.gate(analysis, "").Allowed {
			t.Fatalf("round %d: %s may be published unread", i, now)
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
		if g := e.gate(methodology, ""); len(g.Impact) > 1 || g.Allowed != (len(g.Impact) == 0) {
			t.Fatalf("round %d: gate of the methodology = %+v", i, g)
		}
	}
}
