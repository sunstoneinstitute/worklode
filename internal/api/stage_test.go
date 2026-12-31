package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests hold an investigation to what its approval fixed, and to who may
// change it (WL-REQ-1602, WL-REQ-1605).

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

func (v *investigation) task(title string) string {
	v.t.Helper()
	rr := doReq(v.t, v.h, "POST", "/api/v1/tasks", v.alice, map[string]any{
		"project": "proj", "title": title, "priority": "medium", "kind": "feature"})
	if rr.Code != http.StatusCreated {
		v.t.Fatalf("create task = %d: %s", rr.Code, rr.Body.String())
	}
	return decodeMap(v.t, rr)["id"].(string)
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

// TestInvestigationSideDoors: the generic routes cannot give a project another
// origin, and cannot loosen what it has to deliver.
func TestInvestigationSideDoors(t *testing.T) {
	t.Parallel()
	v := newInvestigation(t)
	lena := v.tokens["lena"]
	work := v.task("Write the report")
	api := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return doReq(t, v.h, method, "/api/v1"+path, lena, body)
	}
	for _, door := range []struct {
		name, method, path string
		body               any
	}{
		{"take a second origin", "POST", "/references", model.EntityEdge{FromKind: "project", From: "proj", ToKind: "task", To: work, Rel: "seeded_by"}},
		{"claim the idea for another project", "POST", "/references", model.EntityEdge{FromKind: "project", From: "intake", ToKind: "task", To: "IN-1", Rel: "seeded_by"}},
	} {
		if rr := api(door.method, door.path, door.body); rr.Code != http.StatusConflict {
			t.Errorf("%s = %d, want 409: %s", door.name, rr.Code, rr.Body.String())
		}
	}

	// The sign-offs, the labels and the horizon are the approval's.
	v.refused(http.StatusConflict, "POST", "/approval-flow", v.alice, model.ApplyApprovalFlowInput{Name: "solo"}, "approved idea")
	for _, body := range []map[string]any{{"labels": map[string]string{}}, {"horizon": "standing"}, {"approval_flow": nil}} {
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

// webReq sends an API request the way the web app does: signed by a browser
// session, with the headers a write needs (WL-REQ-1770).
func webReq(t *testing.T, h http.Handler, session, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Requested-With": "lode-web",
		"Sec-Fetch-Site": "same-origin", "Cookie": "wl_session=" + session} {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}
