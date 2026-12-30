package api_test

import (
	"encoding/json"
	"net/http"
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
		{"edge that is not a pair", json.RawMessage(`{"default":"w","workflows":{"w":{"states":[],"transitions":[["merged"]]}}}`), http.StatusBadRequest, "pair of states"},
		{"unknown field", json.RawMessage(`{"default":"default","workflows":{},"defaults":"x"}`), http.StatusBadRequest, "defaults"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, body := decodeWorkflows(t, h, "PUT", token, tc.body, tc.code); !strings.Contains(body, tc.says) {
				t.Errorf("refused with %s, want it to say %q", body, tc.says)
			}
		})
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
