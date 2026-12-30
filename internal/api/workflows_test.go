package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

const workflowsPath = "/api/v1/projects/proj/workflows"

// datasetWorkflows is a project whose default workflow has no review and no
// deployment, with one automation over it.
func datasetWorkflows() model.ProjectWorkflows {
	return model.ProjectWorkflows{
		Default: "dataset",
		Workflows: map[string]model.Workflow{
			"dataset": {
				Description: "Data work",
				States:      []string{"draft", "ready", "in_progress", "merged", "released", "completed", "abandoned"},
				Transitions: []model.WorkflowTransition{{"merged", "released"}},
			},
		},
		Automations: []model.Automation{{
			Name: "publish", On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: "released"},
		}},
	}
}

func decodeWorkflows(t *testing.T, h http.Handler, method, token string, body any, want int) (model.ProjectWorkflowsResponse, string) {
	t.Helper()
	rr := doReq(t, h, method, workflowsPath, token, body)
	if rr.Code != want {
		t.Fatalf("%s %s = %d, want %d; body %s", method, workflowsPath, rr.Code, want, rr.Body.String())
	}
	var resp model.ProjectWorkflowsResponse
	if want == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s: %v", rr.Body.String(), err)
		}
	}
	return resp, rr.Body.String()
}

// TestProjectWorkflowsRoundTrip: what GET answers is what PUT accepts, byte for
// byte, both for a project that chose nothing and for one that chose and has a
// warning (WL-REQ-151).
func TestProjectWorkflowsRoundTrip(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	putBack := func(raw string) string {
		t.Helper()
		_, got := decodeWorkflows(t, h, "PUT", token, json.RawMessage(raw), http.StatusOK)
		return got
	}

	implied, raw := decodeWorkflows(t, h, "GET", token, nil, http.StatusOK)
	want := model.ProjectWorkflows{
		Default:   "default",
		Workflows: map[string]model.Workflow{"default": workflow.BuiltinWorkflow()},
	}
	if !reflect.DeepEqual(implied.ProjectWorkflows, want) {
		t.Fatalf("a project that chose nothing reads as %+v, want %+v", implied.ProjectWorkflows, want)
	}
	if got := putBack(raw); got != raw {
		t.Errorf("PUT of the implied workflows answered %s, want %s", got, raw)
	}
	if stored, err := st.ProjectWorkflows(t.Context(), "proj"); err != nil || stored != nil {
		t.Errorf("stored after putting the implied workflows back = %+v, %v; want none", stored, err)
	}

	// The built-in workflow is not a project's to change under its own name.
	altered := want
	altered.Workflows = map[string]model.Workflow{"default": datasetWorkflows().Workflows["dataset"]}
	if _, body := decodeWorkflows(t, h, "PUT", token, altered, http.StatusUnprocessableEntity); !strings.Contains(body, "reserved for the built-in workflow") {
		t.Errorf("an altered default was refused with %s", body)
	}

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/repos", token,
		map[string]any{"repo": "acme/widgets", "done_state": "deployed_prod"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("map repo = %d: %s", rr.Code, rr.Body.String())
	}
	chosen, _ := decodeWorkflows(t, h, "PUT", token, datasetWorkflows(), http.StatusOK)
	if !reflect.DeepEqual(chosen.ProjectWorkflows, datasetWorkflows()) {
		t.Fatalf("PUT answered %+v, want what was sent", chosen.ProjectWorkflows)
	}
	if len(chosen.Warnings) != 1 || !strings.Contains(chosen.Warnings[0], "acme/widgets") {
		t.Fatalf("warnings = %q, want one naming the repo whose done_state the default workflow lacks", chosen.Warnings)
	}
	_, raw = decodeWorkflows(t, h, "GET", token, nil, http.StatusOK)
	if !strings.Contains(raw, `"warnings"`) {
		t.Fatalf("GET answered no warnings: %s", raw)
	}
	if got := putBack(raw); got != raw {
		t.Errorf("PUT of the stored workflows answered %s, want %s", got, raw)
	}

	for _, line := range []string{
		`worklode_workflow_writes_total{outcome="ok"} 3`,
		`worklode_workflow_writes_total{outcome="invalid"} 1`,
		`worklode_workflow_writes_total{outcome="error"} 0`,
	} {
		if metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String(); !strings.Contains(metrics, line) {
			t.Errorf("metrics missing %s", line)
		}
	}
}

// TestPutProjectWorkflowsRefusals: what is refused, and that a refused write
// stores nothing.
func TestPutProjectWorkflowsRefusals(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	unknownDefault := datasetWorkflows()
	unknownDefault.Default = "nope"

	for _, tc := range []struct {
		name string
		body any
		code int
		says string
	}{
		{"unknown default", unknownDefault, http.StatusUnprocessableEntity, "nope"},
		{"wrong shape", json.RawMessage(`{"default":"default","automations":[{"on":"merged"}]}`), http.StatusBadRequest, `automation 1: \"on\" must look like {\"to\": \"merged\"}`},
		{"unknown filter", json.RawMessage(`{"default":"default","automations":[{"name":"u","when":{"priority":"high"}}]}`), http.StatusBadRequest, `it can filter by \"kind\" and \"workflow\"`},
		{"edge that is not a pair", json.RawMessage(`{"default":"w","workflows":{"w":{"states":[],"transitions":[["merged"]]}}}`), http.StatusBadRequest, "pair of states"},
		{"unknown field", json.RawMessage(`{"default":"default","workflows":{},"defaults":"x"}`), http.StatusBadRequest, "defaults"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, body := decodeWorkflows(t, h, "PUT", token, tc.body, tc.code); !strings.Contains(body, tc.says) {
				t.Errorf("refused with %s, want it to say %q", body, tc.says)
			}
		})
	}
	for _, tail := range []string{` {"default":"default","workflows":{}}`, " trailing"} {
		req := httptest.NewRequest("PUT", workflowsPath, strings.NewReader(`{"default":"default","automations":[{"name":"a","on":{"to":"merged"},"then":{"to":"released"}}]}`+tail))
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "text follows the JSON object") {
			t.Errorf("an object followed by %q = %d %s, want 400", tail, rr.Code, rr.Body.String())
		}
	}
	if stored, err := st.ProjectWorkflows(t.Context(), "proj"); err != nil || stored != nil {
		t.Errorf("stored = %+v, %v after refused writes; want none", stored, err)
	}
	for _, method := range []string{"GET", "PUT"} {
		if rr := doReq(t, h, method, "/api/v1/projects/nope/workflows", token, datasetWorkflows()); rr.Code != http.StatusNotFound {
			t.Errorf("%s on an unknown project = %d, want 404", method, rr.Code)
		}
	}
}

// TestProjectWorkflowsBefore: the version before a change reads back and undoes
// it when written, down to a project that chose nothing.
func TestProjectWorkflowsBefore(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	event := func() int64 {
		t.Helper()
		var id int64
		if err := st.DBForTests().QueryRow(`SELECT max(id) FROM events WHERE type = $1`, store.TypeProjectWorkflowsSet).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	before := func(id int64) string { return fmt.Sprintf("%s?before=%d", workflowsPath, id) }
	_, nothing := decodeWorkflows(t, h, "GET", token, nil, http.StatusOK)
	_, first := decodeWorkflows(t, h, "PUT", token, datasetWorkflows(), http.StatusOK)
	one := event()
	next := datasetWorkflows()
	next.Automations = nil
	decodeWorkflows(t, h, "PUT", token, next, http.StatusOK)
	two := event()

	for id, want := range map[int64]string{one: nothing, two: first} {
		if rr := doReq(t, h, "GET", before(id), token, nil); rr.Code != http.StatusOK || rr.Body.String() != want {
			t.Errorf("before event %d = %d %s, want %s", id, rr.Code, rr.Body.String(), want)
		}
	}
	decodeWorkflows(t, h, "PUT", token, json.RawMessage(doReq(t, h, "GET", before(one), token, nil).Body.String()), http.StatusOK)
	if stored, err := st.ProjectWorkflows(t.Context(), "proj"); err != nil || stored != nil {
		t.Errorf("after undoing the first change the project stores %+v, %v; want nothing", stored, err)
	}

	for path, want := range map[string]int{
		before(999_999): http.StatusUnprocessableEntity,
		fmt.Sprintf("/api/v1/projects/other/workflows?before=%d", one): http.StatusUnprocessableEntity,
		"/api/v1/projects/nope/workflows?before=1":                     http.StatusNotFound,
		workflowsPath + "?before=x":                                    http.StatusBadRequest,
	} {
		if rr := doReq(t, h, "GET", path, token, nil); rr.Code != want {
			t.Errorf("GET %s = %d %s, want %d", path, rr.Code, rr.Body.String(), want)
		}
	}
}

// TestProjectWorkflowsWarnings: a write and a dry run both say when an
// automation cannot act on this server, and the dry run writes nothing.
func TestProjectWorkflowsWarnings(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedActor(t, st, "ada", "human", "Ada", false)
	to := func(name, actor string) model.Automation {
		return model.Automation{Name: name, On: model.AutomationTrigger{To: "merged", Actor: actor}, Then: model.AutomationThen{To: "released"}}
	}
	asks := to("asks", "")
	asks.Prompt = "It is finished."
	pw := model.ProjectWorkflows{Default: "default", Automations: []model.Automation{
		asks, to("known", "ada"), to("webhook", "github"), to("typo", "bne"), to("chain", "automations")}}
	put := func(path string) []string {
		t.Helper()
		rr := doReq(t, h, "PUT", path, token, pw)
		var resp model.ProjectWorkflowsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); rr.Code != http.StatusOK || err != nil {
			t.Fatalf("PUT %s = %d %s", path, rr.Code, rr.Body.String())
		}
		return resp.Warnings
	}
	dry := put(workflowsPath + "?dry_run=true")
	if len(dry) != 3 || !strings.Contains(dry[0], `"asks" has a prompt, and this server has no model`) ||
		!strings.Contains(dry[1], `"typo" acts only on moves by "bne", and nobody here has that actor id`) ||
		!strings.Contains(dry[2], `"chain" waits for moves that automations make`) {
		t.Errorf("warnings = %q, want one each about asks, typo and chain", dry)
	}
	if stored, err := st.ProjectWorkflows(t.Context(), "proj"); err != nil || stored != nil {
		t.Errorf("the dry run stored %+v, %v", stored, err)
	}
	if wet := put(workflowsPath); !reflect.DeepEqual(wet, dry) {
		t.Errorf("the write warns %q, the dry run warned %q", wet, dry)
	}
}

// TestProjectWorkflowsAuthz: any authenticated actor may change workflows
// (WL-REQ-151), but a worker's token, bound to one task, may not.
func TestProjectWorkflowsAuthz(t *testing.T) {
	t.Parallel()
	st, h, admin := newTestServer(t)
	createProject(t, st, "proj")
	user := seedActor(t, st, "bob", "human", "Bob", false)
	decodeWorkflows(t, h, "PUT", user, datasetWorkflows(), http.StatusOK)

	createTaskViaAPI(t, h, admin, map[string]any{"project": "proj", "title": "Work", "priority": "medium", "kind": "feature"})
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/tokens", admin, map[string]any{})
	if rr.Code != http.StatusCreated {
		t.Fatalf("mint task token = %d: %s", rr.Code, rr.Body.String())
	}
	bound, _ := decodeMap(t, rr)["token"].(string)
	decodeWorkflows(t, h, "PUT", bound, datasetWorkflows(), http.StatusForbidden)
}

// TestTaskWorkflowOverride: a task names one of its project's workflows at
// create and by PATCH, reads it back, and clears it; a name the project does
// not have is refused and changes nothing (WL-REQ-147).
func TestTaskWorkflowOverride(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	store.SeedCrewForTests(t, st, "proj", "alice")
	pw := datasetWorkflows()
	pw.Default = "default"
	decodeWorkflows(t, h, "PUT", token, pw, http.StatusOK)

	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Import", "priority": "medium", "kind": "feature", "workflow": "dataset"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Code", "priority": "medium", "kind": "feature"})
	read := func(id string) any {
		t.Helper()
		return decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/"+id, token, nil))["workflow"]
	}
	if got := read("WL-1"); got != "dataset" {
		t.Errorf("workflow = %v, want dataset", got)
	}
	if got := read("WL-2"); got != nil {
		t.Errorf("workflow of a task that names none = %v, want it absent", got)
	}

	for _, req := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/api/v1/tasks", map[string]any{"project": "proj", "title": "Lost", "priority": "medium", "kind": "feature", "workflow": "nope"}},
		{"PATCH", "/api/v1/tasks/WL-2", map[string]any{"title": "Lost", "priority": "medium", "kind": "feature", "workflow": "nope"}},
	} {
		rr := doReq(t, h, req.method, req.path, token, req.body)
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), `no workflow \"nope\"`) {
			t.Errorf("%s with an unknown workflow = %d %s", req.method, rr.Code, rr.Body.String())
		}
	}
	if got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil))["title"]; got != "Code" {
		t.Errorf("title after the refused PATCH = %v, want Code", got)
	}

	for _, step := range []struct {
		set  string
		want any
	}{{"dataset", "dataset"}, {"", nil}} {
		if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-2", token, map[string]any{"workflow": step.set}); rr.Code != http.StatusOK {
			t.Fatalf("PATCH workflow %q = %d: %s", step.set, rr.Code, rr.Body.String())
		}
		if got := read("WL-2"); got != step.want {
			t.Errorf("workflow after setting %q = %v, want %v", step.set, got, step.want)
		}
	}

	// The refusal of a move the task's workflow lacks says which workflow.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/start", token, nil); rr.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rr.Code, rr.Body.String())
	}
	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": "in_review"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), `workflow \"dataset\"`) {
		t.Errorf("in_review under dataset = %d %s, want 422 naming the workflow", rr.Code, rr.Body.String())
	}
}
