package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// mintedPlanTasks creates and accepts a mintable plan doc in project "proj"
// (which the caller must have created), returning the tasks it minted
// (WL-REQ-174) — the fixture the plan_doc task tests build on.
func mintedPlanTasks(t *testing.T, h http.Handler, token string) []model.Task {
	t.Helper()
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "mint-plan", Body: docPlanMintBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var resp model.AcceptDocResponse
	decodeInto(t, rr, &resp)
	return resp.Tasks
}

// taskAboutDoc creates a task directly through the store with AboutDoc set
// to docID. The API accepts no about_doc creation input yet — only the
// doc-lifecycle watcher (a later task in this plan) writes it (WL-RULE-179) —
// so tests exercising the read/filter surface seed it this way.
func taskAboutDoc(t *testing.T, st *store.Store, project, kind string, docID int64) *model.Task {
	t.Helper()
	var task *model.Task
	_, _, err := st.RecordEvent(context.Background(), "cli",
		fmt.Sprintf("about-doc-%d-%s-%s", docID, kind, project), "task.created", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			task, err = store.CreateTask(tx, st.Now(), store.TaskInput{
				ProjectID: project, Title: "About doc " + kind, Priority: "medium", Kind: kind,
				CreatedBy: "alice", AboutDoc: docID,
			}, eventID)
			return err
		})
	if err != nil {
		t.Fatalf("create task about doc %d: %v", docID, err)
	}
	return task
}

// createProject registers a project for tests. Most tests only create one
// project and rely on tasks getting "WL-<n>" ids (a holdover from the old
// global WL- counter, baked into many literal assertions across this
// package's tests); "proj" and "proj1" are the conventional ids for that
// project, so they always get key "WL". Any other id gets a key derived from
// itself, distinct from "WL", for tests that create a second project.
func createProject(t *testing.T, st *store.Store, id string) {
	t.Helper()
	key := strings.ToUpper(id)
	if id == "proj" || id == "proj1" {
		key = "WL"
	}
	if err := st.CreateProject(context.Background(), id, id, key); err != nil {
		t.Fatalf("create project %s: %v", id, err)
	}
}

func createTaskViaAPI(t *testing.T, h http.Handler, token string, body map[string]any) map[string]any {
	t.Helper()
	rr := doReq(t, h, "POST", "/api/v1/tasks", token, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create task status = %d, body %s", rr.Code, rr.Body.String())
	}
	return decodeMap(t, rr)
}

func TestCreateTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	rr := doReq(t, h, "POST", "/api/v1/tasks", token, map[string]any{
		"project":  "proj",
		"title":    "First task",
		"body":     "do the thing",
		"priority": "high",
		"kind":     "feature",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	want := map[string]any{
		"id": "WL-1", "project": "proj", "title": "First task",
		"body": "do the thing\n", "priority": "high", "kind": "feature",
		"state": "ready", "created_by": "alice",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	for _, k := range []string{"created_at", "updated_at"} {
		if s, _ := got[k].(string); s == "" {
			t.Errorf("%s missing or empty", k)
		}
	}
}

func TestCreateTaskDraft(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	got := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Draft", "priority": "low", "kind": "chore", "draft": true,
	})
	if got["state"] != "draft" {
		t.Fatalf("state = %v, want draft", got["state"])
	}
}

// TestCreateTaskWithConcern verifies the concern field round-trips into the
// store and back out through model.Task.
func TestCreateTaskWithConcern(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	got := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Concerned", "priority": "high", "kind": "bug", "concern": "security",
	})
	if got["concern"] != "security" {
		t.Errorf("response concern = %v, want security", got["concern"])
	}
	if got["needs_decomposition"] != false {
		t.Errorf("response needs_decomposition = %v, want false", got["needs_decomposition"])
	}
	task, err := st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Concern != "security" {
		t.Fatalf("stored concern = %q, want security", task.Concern)
	}

	rr := doReq(t, h, "POST", "/api/v1/tasks", token, map[string]any{
		"project": "proj", "title": "Bad concern", "priority": "high", "kind": "bug", "concern": "nonsense",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid concern status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

func TestCreateTaskValidation(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"unknown project", map[string]any{"project": "nope", "title": "t", "priority": "high", "kind": "bug"}, 404},
		{"bad priority", map[string]any{"project": "proj", "title": "t", "priority": "urgent", "kind": "bug"}, 422},
		{"bad kind", map[string]any{"project": "proj", "title": "t", "priority": "high", "kind": "task"}, 422},
		{"missing title", map[string]any{"project": "proj", "priority": "high", "kind": "bug"}, 422},
		{"unknown field", map[string]any{"project": "proj", "title": "t", "priority": "high", "kind": "bug", "bogus": 1}, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/tasks", token, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

func TestGetTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "One", "priority": "medium", "kind": "feature",
	})

	rr := doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["id"] != "WL-1" || got["title"] != "One" {
		t.Fatalf("unexpected task: %v", got)
	}
	if got["blocked"] != false {
		t.Fatalf("blocked = %v, want false", got["blocked"])
	}
	edges, ok := got["edges"].(map[string]any)
	if !ok {
		t.Fatalf("edges missing: %v", got)
	}
	// Empty edge lists must be JSON arrays, not null.
	if _, ok := edges["out"].([]any); !ok {
		t.Fatalf("edges.out = %v, want []", edges["out"])
	}
	if _, ok := edges["in"].([]any); !ok {
		t.Fatalf("edges.in = %v, want []", edges["in"])
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-99", token, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, want 404", rr.Code)
	}
}

// TestGetTaskIncludesAgentSessions checks a leased task's sessions ride along
// on the task-detail response, so `lode task show` can render them without a
// second request.
func TestGetTaskIncludesAgentSessions(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	id := claimedTask(t, st, h, token)

	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "claude-code", "agent_version": "2.0.1", "session_id": "sess-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("touch: got %d, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/"+id, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	sessions, ok := got["agent_sessions"].([]any)
	if !ok || len(sessions) != 1 {
		t.Fatalf("agent_sessions: got %v, want one session", got["agent_sessions"])
	}
	sess, ok := sessions[0].(map[string]any)
	if !ok || sess["agent"] != "claude-code" || sess["session_id"] != "sess-1" {
		t.Fatalf("unexpected session: %v", sess)
	}
}

// TestGetTaskUnleasedHasNoAgentSessions checks a task with no active lease
// carries no agent_sessions field at all, not an empty array.
func TestGetTaskUnleasedHasNoAgentSessions(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Unclaimed", "priority": "medium", "kind": "feature",
	})

	rr := doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if _, present := got["agent_sessions"]; present {
		t.Fatalf("agent_sessions present on an unleased task: %v", got["agent_sessions"])
	}
}

func TestListTasksFilters(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "proj2")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "A", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "B", "priority": "low", "kind": "bug", "draft": true})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj2", "title": "C", "priority": "medium", "kind": "chore"})

	list := func(path string) []any {
		t.Helper()
		rr := doReq(t, h, "GET", path, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body %s", path, rr.Code, rr.Body.String())
		}
		tasks, ok := decodeMap(t, rr)["tasks"].([]any)
		if !ok {
			t.Fatalf("GET %s: tasks not an array: %s", path, rr.Body.String())
		}
		return tasks
	}

	cases := []struct {
		path string
		want int
	}{
		{"/api/v1/tasks", 3},
		{"/api/v1/tasks?project=proj", 2},
		{"/api/v1/tasks?state=draft", 1},
		{"/api/v1/tasks?state=draft,ready", 3},
		{"/api/v1/tasks?state=draft&state=ready", 3},
		{"/api/v1/tasks?priority=high", 1},
		{"/api/v1/tasks?project=proj&priority=low", 1},
		{"/api/v1/tasks?project=proj2&state=draft", 0},
	}
	for _, tc := range cases {
		if got := len(list(tc.path)); got != tc.want {
			t.Errorf("%s: %d tasks, want %d", tc.path, got, tc.want)
		}
	}
}

// TestListTasksOmitsBody: the flat list, detail included, leaves body out
// unless include=body names it; an unknown include field is a 400
// (WL-REQ-1846).
func TestListTasksOmitsBody(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "A", "body": "the body", "priority": "high", "kind": "feature"})

	for path, want := range map[string]bool{
		"/api/v1/tasks":                          false,
		"/api/v1/tasks?detail=true":              false,
		"/api/v1/tasks?include=body":             true,
		"/api/v1/tasks?detail=true&include=body": true,
	} {
		rr := doReq(t, h, "GET", path, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body %s", path, rr.Code, rr.Body.String())
		}
		task := decodeMap(t, rr)["tasks"].([]any)[0].(map[string]any)
		if got, _ := task["body"].(string); (got == "the body\n") != want {
			t.Errorf("GET %s: body = %q, want present=%v", path, got, want)
		}
	}
	if rr := doReq(t, h, "GET", "/api/v1/tasks?include=bodyy", token, nil); rr.Code != http.StatusBadRequest {
		t.Errorf("include=bodyy status = %d, want 400", rr.Code)
	}
}

// TestGetTaskShowsPlanDoc: a task minted from a plan carries "plan_doc"
// (WL-REQ-174); an ordinary task no plan authored omits the key entirely —
// its absence is the correct answer, not a zero value.
func TestGetTaskShowsPlanDoc(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	minted := mintedPlanTasks(t, h, token)
	if len(minted) == 0 {
		t.Fatalf("no tasks minted")
	}

	rr := doReq(t, h, "GET", "/api/v1/tasks/"+minted[0].ID, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if int64(got["plan_doc"].(float64)) != minted[0].PlanDoc {
		t.Errorf("plan_doc = %v, want %d", got["plan_doc"], minted[0].PlanDoc)
	}

	ordinary := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Ordinary", "priority": "medium", "kind": "feature",
	})
	rr = doReq(t, h, "GET", "/api/v1/tasks/"+ordinary["id"].(string), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	if _, present := decodeMap(t, rr)["plan_doc"]; present {
		t.Errorf(`ordinary task carries a "plan_doc" key, want none`)
	}
}

// TestListTasksFilterByPlanDoc: GET /tasks?plan_doc=<id> returns exactly the
// plan's minted task set — the query that is the plan's task set (§1). A
// non-numeric plan_doc is a named 400, not a silently empty result.
func TestListTasksFilterByPlanDoc(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	minted := mintedPlanTasks(t, h, token)
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Ordinary", "priority": "medium", "kind": "feature",
	})

	rr := doReq(t, h, "GET", fmt.Sprintf("/api/v1/tasks?plan_doc=%d", minted[0].PlanDoc), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	tasks, ok := decodeMap(t, rr)["tasks"].([]any)
	if !ok || len(tasks) != len(minted) {
		t.Fatalf("got %d tasks, want %d minted tasks: %v", len(tasks), len(minted), tasks)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks?plan_doc=not-a-number", token, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("non-numeric plan_doc status = %d, want 400, body %s", rr.Code, rr.Body.String())
	}

	// An explicit 0 is refused rather than silently read as "unfiltered": a
	// caller that sent it meant something, and PlanDoc's *int64 lets the
	// handler tell "0 was sent" apart from "the parameter was absent".
	rr = doReq(t, h, "GET", "/api/v1/tasks?plan_doc=0", token, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("plan_doc=0 status = %d, want 400, body %s", rr.Code, rr.Body.String())
	}
}

// TestGetTaskShowsAboutDoc: a task referencing a document carries
// "about_doc" (WL-RULE-179); an ordinary task with none omits the key
// entirely — its absence is the correct answer, not a zero value.
func TestGetTaskShowsAboutDoc(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "about-doc-fixture",
		Body: "---\nstatus: draft\n---\n\nNo heading here.\n",
	})
	task := taskAboutDoc(t, st, "proj", "review", doc.ID)

	rr := doReq(t, h, "GET", "/api/v1/tasks/"+task.ID, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if int64(got["about_doc"].(float64)) != doc.ID {
		t.Errorf("about_doc = %v, want %d", got["about_doc"], doc.ID)
	}

	ordinary := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Ordinary", "priority": "medium", "kind": "feature",
	})
	rr = doReq(t, h, "GET", "/api/v1/tasks/"+ordinary["id"].(string), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	if _, present := decodeMap(t, rr)["about_doc"]; present {
		t.Errorf(`ordinary task carries an "about_doc" key, want none`)
	}
}

// TestListTasksFilterByAboutDoc: GET /tasks?about_doc=<id> returns exactly
// the tasks referencing that document; a non-numeric about_doc is a named
// 400, not a silently empty result — mirroring TestListTasksFilterByPlanDoc.
func TestListTasksFilterByAboutDoc(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "about-doc-fixture",
		Body: "---\nstatus: draft\n---\n\nNo heading here.\n",
	})
	review := taskAboutDoc(t, st, "proj", "review", doc.ID)
	design := taskAboutDoc(t, st, "proj", "design", doc.ID)
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Ordinary", "priority": "medium", "kind": "feature",
	})

	rr := doReq(t, h, "GET", fmt.Sprintf("/api/v1/tasks?about_doc=%d", doc.ID), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	tasks, ok := decodeMap(t, rr)["tasks"].([]any)
	if !ok || len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 about the doc: %v", len(tasks), tasks)
	}
	var ids []string
	for _, raw := range tasks {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	sort.Strings(ids)
	want := []string{review.ID, design.ID}
	sort.Strings(want)
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("about_doc filter ids = %v, want %v", ids, want)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks?about_doc=not-a-number", token, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("non-numeric about_doc status = %d, want 400, body %s", rr.Code, rr.Body.String())
	}

	// Same stance as plan_doc=0 (TestListTasksFilterByPlanDoc): refused, not
	// silently read as unfiltered.
	rr = doReq(t, h, "GET", "/api/v1/tasks?about_doc=0", token, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("about_doc=0 status = %d, want 400, body %s", rr.Code, rr.Body.String())
	}
}

func TestPatchTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Orig", "body": "orig body", "priority": "high", "kind": "feature",
	})

	// Patch title only: other fields unchanged.
	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"title": "New title"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["title"] != "New title" || got["body"] != "orig body\n" || got["priority"] != "high" {
		t.Fatalf("after title patch: %v", got)
	}

	// Patch body + priority: title stays.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"body": "new body", "priority": "low"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got = decodeMap(t, rr)
	if got["title"] != "New title" || got["body"] != "new body\n" || got["priority"] != "low" {
		t.Fatalf("after body/priority patch: %v", got)
	}

	// Invalid priority.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"priority": "bogus"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad priority status = %d, want 422", rr.Code)
	}
	// Blank title: createTask requires one, so PATCH must not be able to take
	// it away again. The stored title survives the rejected patch.
	for _, blank := range []string{"", "   "} {
		rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"title": blank})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("blank title %q status = %d, want 422; body %s", blank, rr.Code, rr.Body.String())
		}
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got = decodeMap(t, rr); got["title"] != "New title" {
		t.Fatalf("title after rejected blank patch = %v, want %q", got["title"], "New title")
	}
	// Empty patch.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty patch status = %d, want 422", rr.Code)
	}
	// Unknown task.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-99", token, map[string]any{"title": "x"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, want 404", rr.Code)
	}
	// Unknown field. kind stopped being one when WL-101 made it editable,
	// so the probe uses a field nothing accepts.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"nonsense": "x"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", rr.Code)
	}
}

// TestPatchTaskDeclaresArtifacts covers WL-255's task surface: a PATCH with
// "artifacts" declares each catalog address for the task (additively and
// idempotently), an invalid list is refused, and a declaration for an
// unknown task rolls back with the 404.
func TestPatchTaskDeclaresArtifacts(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Dataset task", "priority": "high", "kind": "feature",
	})

	const addr = "bigquery://sunstone-prod/cow/casualties"
	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"artifacts": []string{addr}})
	if rr.Code != http.StatusOK {
		t.Fatalf("declare status = %d, body %s", rr.Code, rr.Body.String())
	}
	// Re-declaring plus a second address: both present, no duplicate.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token,
		map[string]any{"artifacts": []string{addr, "gs://sunstone-prod/cow/exports"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("second declare status = %d, body %s", rr.Code, rr.Body.String())
	}
	countDecls := func() int {
		var n int
		if err := st.DBForTests().QueryRow(
			`SELECT COUNT(*) FROM artifact_declarations WHERE entity_kind = 'task' AND entity_id = 'WL-1'`,
		).Scan(&n); err != nil {
			t.Fatalf("count declarations: %v", err)
		}
		return n
	}
	if n := countDecls(); n != 2 {
		t.Fatalf("declarations = %d, want 2", n)
	}

	for name, body := range map[string]map[string]any{
		"empty list":  {"artifacts": []string{}},
		"blank entry": {"artifacts": []string{"  "}},
		"over-long":   {"artifacts": []string{strings.Repeat("x", 2001)}},
	} {
		rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, body)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s status = %d, want 422; body %s", name, rr.Code, rr.Body.String())
		}
	}
	if n := countDecls(); n != 2 {
		t.Fatalf("declarations after rejected patches = %d, want 2", n)
	}

	// Unknown task: the 404 must not leave a dangling declaration behind.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-99", token, map[string]any{"artifacts": []string{addr}})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, want 404", rr.Code)
	}
	var n int
	if err := st.DBForTests().QueryRow(
		`SELECT COUNT(*) FROM artifact_declarations WHERE entity_id = 'WL-99'`).Scan(&n); err != nil {
		t.Fatalf("count WL-99 declarations: %v", err)
	}
	if n != 0 {
		t.Fatalf("dangling declarations for unknown task = %d, want 0", n)
	}
}

// TestPatchTaskConcern covers the concern/needs_decomposition PATCH
// extension, checking both the response body and the stored row.
func TestPatchTaskConcern(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Concern target", "priority": "high", "kind": "feature",
	})

	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"concern": "nonsense"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid concern status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{
		"concern": "usability", "needs_decomposition": true,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("valid patch status = %d, body %s", rr.Code, rr.Body.String())
	}
	patched := decodeMap(t, rr)
	if patched["concern"] != "usability" || patched["needs_decomposition"] != true {
		t.Errorf("patch response concern/needs_decomposition = %v/%v, want usability/true",
			patched["concern"], patched["needs_decomposition"])
	}
	task, err := st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Concern != "usability" {
		t.Fatalf("stored concern = %q, want usability", task.Concern)
	}
	if !task.NeedsDecomposition {
		t.Fatalf("stored needs_decomposition = false, want true")
	}

	// human_only alone is a real edit: it must not trip the "no fields to
	// update" guard (WL-466).
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"human_only": true})
	if rr.Code != http.StatusOK {
		t.Fatalf("human_only-only patch status = %d, body %s", rr.Code, rr.Body.String())
	}
	if patched = decodeMap(t, rr); patched["human_only"] != true {
		t.Errorf("patch response human_only = %v, want true", patched["human_only"])
	}
	task, err = st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if !task.HumanOnly {
		t.Fatalf("stored human_only = false, want true")
	}

	// Clearing concern with "" or "none".
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"concern": "none"})
	if rr.Code != http.StatusOK {
		t.Fatalf("clear concern status = %d, body %s", rr.Code, rr.Body.String())
	}
	if cleared := decodeMap(t, rr); cleared["concern"] != "" {
		t.Errorf("patch response concern after clear = %v, want empty", cleared["concern"])
	}
	task, err = st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Concern != "" {
		t.Fatalf("stored concern after clear = %q, want empty", task.Concern)
	}
}

// TestPatchTaskMilestone covers PATCH /api/v1/tasks/{id}'s milestone field
// (WL-REQ-120): a same-project attach is 200 and stored, a cross-project
// attach is refused (422), "none" clears it, and the task_attach counter is
// observed for every attempt including the refused one.
func TestPatchTaskMilestone(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	createProject(t, st, "proj2")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Attach target", "priority": "high", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj2", "title": "Other project task", "priority": "high", "kind": "feature",
	})

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/milestones", token,
		model.CreateMilestoneInput{Title: "Internal review"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create milestone status = %d, body %s", rr.Code, rr.Body.String())
	}
	milestoneID := decodeMap(t, rr)["id"].(string)

	// Unknown milestone is a bad reference in the body, not a missing URL
	// target.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"milestone": "WL-MILE-9"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown milestone status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Same-project attach.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"milestone": milestoneID})
	if rr.Code != http.StatusOK {
		t.Fatalf("attach status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["milestone"]; got != milestoneID {
		t.Fatalf("patch response milestone = %v, want %s", got, milestoneID)
	}
	task, err := st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Milestone != milestoneID {
		t.Fatalf("stored milestone = %q, want %s", task.Milestone, milestoneID)
	}

	// Cross-project attach: WL-REQ-122, containment never crosses a project
	// boundary.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/PROJ2-1", token, map[string]any{"milestone": milestoneID})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-project attach status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// "none" clears it.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"milestone": "none"})
	if rr.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body %s", rr.Code, rr.Body.String())
	}
	if cleared := decodeMap(t, rr)["milestone"]; cleared != nil && cleared != "" {
		t.Errorf("patch response milestone after clear = %v, want empty", cleared)
	}
	task, err = st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Milestone != "" {
		t.Fatalf("stored milestone after clear = %q, want empty", task.Milestone)
	}

	// Four attempts above: unknown (rejected), attach (ok), cross-project
	// (rejected), clear (ok).
	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, `worklode_milestone_changes_total{action="task_attach",outcome="ok"} 2`) {
		t.Errorf("metrics missing two ok task_attach counts:\n%s", metrics)
	}
	if !strings.Contains(metrics, `worklode_milestone_changes_total{action="task_attach",outcome="rejected"} 2`) {
		t.Errorf("metrics missing two rejected task_attach counts:\n%s", metrics)
	}
}

// TestPatchTaskPlan is `lode task edit --plan` (WL-REQ-1340): PATCH
// resolves a "plan" ref the same way `--plan` on `task list` does (id or
// slug), then SetTaskPlan's own gates apply — a non-plan document, a plan in
// another project, and a task already linked to a different plan all refuse,
// while linking to the same plan twice is a no-op.
func TestPatchTaskPlan(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "proj2")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Historic task", "priority": "high", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj2", "title": "Other project task", "priority": "high", "kind": "feature",
	})

	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "a-plan", Body: docPlanBody,
	})
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Slug: "a-spec", Body: docSpecBody,
	})
	otherPlan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj2", Kind: "plan", Slug: "other-plan", Body: docPlanBody,
	})

	// Blank ref.
	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": "  "})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("blank plan status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Unresolvable ref.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": "no-such-slug"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown plan ref status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}

	// Resolves to a document that is not a plan.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": spec.Slug})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("non-plan doc status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Plan in a different project.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": otherPlan.Slug})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-project plan status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Same-project link, by slug.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": plan.Slug})
	if rr.Code != http.StatusOK {
		t.Fatalf("link status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["plan_doc"]; got != float64(plan.ID) {
		t.Fatalf("patch response plan_doc = %v, want %v", got, plan.ID)
	}
	task, err := st.GetTask(context.Background(), "WL-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.PlanDoc != plan.ID {
		t.Fatalf("stored plan_doc = %d, want %d", task.PlanDoc, plan.ID)
	}

	// Linking to the same plan again, this time by id, is a no-op success.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token,
		map[string]any{"plan": strconv.FormatInt(plan.ID, 10)})
	if rr.Code != http.StatusOK {
		t.Fatalf("re-link same plan status = %d, body %s", rr.Code, rr.Body.String())
	}

	// A task already linked to a different plan refuses.
	secondPlan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "second-plan", Body: docPlanBody,
	})
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": secondPlan.Slug})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("relink to a different plan status = %d, want 403; body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["fields"].(map[string]any)["plan"]; got != "plan cannot change once set" {
		t.Fatalf("fields.plan = %v", got)
	}
}

func TestPatchTaskState(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Draft task", "priority": "medium", "kind": "feature", "draft": true,
	})

	// draft -> ready.
	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": "ready"})
	if rr.Code != http.StatusOK {
		t.Fatalf("ready patch status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["state"]; got != "ready" {
		t.Fatalf("state after ready patch = %v, want ready", got)
	}

	// ready -> ready is not a legal transition (task is no longer draft).
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": "ready"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("ready->ready status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// in_review -> in_progress (rework: reviewer requested changes).
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	moveToReview(t, st, "WL-1")
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": "in_progress"})
	if rr.Code != http.StatusOK {
		t.Fatalf("rework patch status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["state"]; got != "in_progress" {
		t.Fatalf("state after rework patch = %v, want in_progress", got)
	}

	// States with dedicated endpoints are rejected with guidance.
	for _, state := range []string{"merged", "abandoned", "draft"} {
		rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": state})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("state=%s status = %d, want 422; body %s", state, rr.Code, rr.Body.String())
		}
		if msg, _ := decodeMap(t, rr)["error"].(string); !strings.Contains(msg, "claim, release, state, or abandon") {
			t.Fatalf("state=%s error = %q, want guidance to the dedicated endpoints", state, msg)
		}
	}
}

func TestPatchTaskStateCombinesWithFields(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Draft", "priority": "low", "kind": "chore", "draft": true,
	})

	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{
		"state": "ready", "title": "Published title", "priority": "high",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("combined patch status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["state"] != "ready" || got["title"] != "Published title" || got["priority"] != "high" {
		t.Fatalf("after combined patch: %v", got)
	}

	// An illegal transition rolls back the whole patch, field updates included.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{
		"state": "ready", "title": "Should not stick",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("illegal combined patch status = %d, want 422", rr.Code)
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got := decodeMap(t, rr); got["title"] != "Published title" {
		t.Fatalf("title after rolled-back patch = %v, want Published title", got["title"])
	}
}

func TestEdges(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocker", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocked", "priority": "high", "kind": "feature"})

	// WL-2 dependsOn WL-1, expressed via "to" on WL-2.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d, body %s", rr.Code, rr.Body.String())
	}

	// Adding the same edge again conflicts.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("duplicate edge status = %d, want 409; body %s", rr.Code, rr.Body.String())
	}

	// Blocked task shows blocked:true and the outgoing edge.
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	got := decodeMap(t, rr)
	if got["blocked"] != true {
		t.Fatalf("WL-2 blocked = %v, want true", got["blocked"])
	}
	out := got["edges"].(map[string]any)["out"].([]any)
	if len(out) != 1 {
		t.Fatalf("WL-2 edges.out = %v, want 1 edge", out)
	}
	e := out[0].(map[string]any)
	if e["to"] != "WL-1" || e["type"] != "buildDependsOn" || e["source"] != "manual" {
		t.Fatalf("WL-2 out edge = %v", e)
	}

	// The prerequisite shows the incoming edge and is not itself blocked.
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	got = decodeMap(t, rr)
	if got["blocked"] != false {
		t.Fatalf("WL-1 blocked = %v, want false", got["blocked"])
	}
	in := got["edges"].(map[string]any)["in"].([]any)
	if len(in) != 1 {
		t.Fatalf("WL-1 edges.in = %v, want 1 edge", in)
	}
	e = in[0].(map[string]any)
	if e["from"] != "WL-2" || e["type"] != "buildDependsOn" || e["source"] != "manual" {
		t.Fatalf("WL-1 in edge = %v", e)
	}

	// Remove the edge; WL-2 unblocks.
	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	if got := decodeMap(t, rr); got["blocked"] != false {
		t.Fatalf("WL-2 blocked after removal = %v, want false", got["blocked"])
	}
	// Removing again: gone.
	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("second remove status = %d, want 404", rr.Code)
	}
}

// TestEdgesLegacyBlocks: an older client still names the inverse, blocks.
// "A blocks B" is stored as "B buildDependsOn A" (WL-REQ-1655, WL-REQ-1901), whichever end the
// request names, and DELETE removes it the same way.
func TestEdgesLegacyBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocker", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocked", "priority": "high", "kind": "feature"})

	// WL-1 blocks WL-2, via "to" on WL-1.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/edges", token, map[string]any{"to": "WL-2", "type": "blocks"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add blocks edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	var edge model.Edge
	if err := json.Unmarshal(rr.Body.Bytes(), &edge); err != nil {
		t.Fatal(err)
	}
	if want := (model.Edge{From: "WL-2", To: "WL-1", Type: "buildDependsOn"}); edge != want {
		t.Fatalf("stored edge = %+v, want %+v", edge, want)
	}
	if got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)); got["blocked"] != true {
		t.Fatalf("WL-2 blocked = %v, want true", got["blocked"])
	}

	// The old `lode task block WL-2 --by WL-1` body: "from" on WL-2 names
	// the same edge.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"from": "WL-1", "type": "blocks"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("same edge via from: status = %d, want 409; body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token, map[string]any{"from": "WL-1", "type": "blocks"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove blocks edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)); got["blocked"] != false {
		t.Fatalf("WL-2 blocked after removal = %v, want false", got["blocked"])
	}
}

// TestEdgesDependsOnMeetsLegacyRow: until the data migration, a pair may hold a
// stored dependsOn row (WL-REQ-1907). Asking for dependsOn again is a
// conflict; asking for buildDependsOn stands beside it; and DELETE dependsOn
// takes the legacy row first, so the migration's POST-then-DELETE keeps the
// new row.
func TestEdgesDependsOnMeetsLegacyRow(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"Blocker", "Blocked"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "high", "kind": "feature"})
	}
	if _, err := st.DBForTests().Exec(
		`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('WL-2', 'WL-1', 'dependsOn', now())`); err != nil {
		t.Fatal(err)
	}
	edge := func(method, typ string, want int) {
		t.Helper()
		rr := doReq(t, h, method, "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": typ})
		if rr.Code != want {
			t.Fatalf("%s %s: status = %d, want %d; body %s", method, typ, rr.Code, want, rr.Body.String())
		}
	}
	stored := func() []string {
		t.Helper()
		out, _, err := st.ListEdges(t.Context(), "WL-2")
		if err != nil {
			t.Fatal(err)
		}
		types := []string{}
		for _, e := range out {
			types = append(types, e.Type)
		}
		return types
	}
	edge("POST", "dependsOn", http.StatusConflict)
	edge("POST", "buildDependsOn", http.StatusCreated)
	edge("DELETE", "dependsOn", http.StatusNoContent)
	if got := stored(); !slices.Equal(got, []string{"buildDependsOn"}) {
		t.Fatalf("after first DELETE: %v, want the buildDependsOn row", got)
	}
	edge("DELETE", "dependsOn", http.StatusNoContent)
	if got := stored(); len(got) != 0 {
		t.Fatalf("after second DELETE: %v, want none", got)
	}

	// The event names the row removed, not the family asked for.
	var typ, source string
	if err := st.DBForTests().QueryRow(`SELECT payload->>'type', payload->>'source' FROM events
		 WHERE type = 'task.edge_removed' ORDER BY id DESC LIMIT 1`).Scan(&typ, &source); err != nil {
		t.Fatal(err)
	}
	if typ != "buildDependsOn" || source != "manual" {
		t.Errorf("edge_removed event = %s from %s, want buildDependsOn from manual", typ, source)
	}

	// buildDependsOn also removes a legacy row, which is a build dependency
	// (WL-REQ-1901).
	if _, err := st.DBForTests().Exec(
		`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('WL-2', 'WL-1', 'dependsOn', now())`); err != nil {
		t.Fatal(err)
	}
	edge("DELETE", "buildDependsOn", http.StatusNoContent)
	if got := stored(); len(got) != 0 {
		t.Fatalf("after DELETE buildDependsOn of a legacy row: %v, want none", got)
	}
}

func TestEdgesFromDirection(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Child", "priority": "low", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Parent", "priority": "low", "kind": "feature"})

	// "from" on WL-2 means WL-1 -> WL-2 (WL-1 childOf WL-2).
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"from": "WL-1", "type": "childOf"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	out := decodeMap(t, rr)["edges"].(map[string]any)["out"].([]any)
	if len(out) != 1 || out[0].(map[string]any)["to"] != "WL-2" {
		t.Fatalf("WL-1 edges.out = %v, want childOf edge to WL-2", out)
	}

	// childOf cycle: WL-2 childOf WL-1 would close the loop.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "childOf"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cycle status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	// Name the reason: the other checkHierarchy rules also return 422, so a
	// status-only assertion would pass without the cycle check ever running.
	if body := rr.Body.String(); !strings.Contains(body, "cycle") {
		t.Fatalf("cycle body = %s, want the cycle rule to be what rejects", body)
	}
}

func TestEdgeValidation(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "A", "priority": "low", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "B", "priority": "low", "kind": "chore"})

	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"both to and from", map[string]any{"to": "WL-2", "from": "WL-2", "type": "dependsOn"}, 422},
		{"neither to nor from", map[string]any{"type": "dependsOn"}, 422},
		{"self edge", map[string]any{"to": "WL-1", "type": "dependsOn"}, 422},
		{"bad type", map[string]any{"to": "WL-2", "type": "depends"}, 422},
		{"unknown target", map[string]any{"to": "WL-99", "type": "dependsOn"}, 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/edges", token, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

// TestCreateTaskWithSkills verifies "skills" on the create request persists
// and round-trips through the response and a subsequent GET.
func TestCreateTaskWithSkills(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	got := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Pinned", "priority": "high", "kind": "feature",
		"skills": []string{"tdd"},
	})
	skills, ok := got["skills"].([]any)
	if !ok || len(skills) != 1 || skills[0] != "tdd" {
		t.Fatalf("create response skills = %v", got["skills"])
	}

	task, err := st.GetTask(context.Background(), got["id"].(string))
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if len(task.Skills) != 1 || task.Skills[0] != "tdd" {
		t.Fatalf("stored skills = %v", task.Skills)
	}
}

// TestSetTaskSkills covers PUT /api/v1/tasks/{id}/skills: the 200 + echoed
// list, that the pins show up in a later GET (proving taskColumns/scanTask
// wiring, not just the write), that an empty list clears existing pins
// (rather than merging), and the 404 for an unknown task.
func TestSetTaskSkills(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	created := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "T", "priority": "medium", "kind": "feature",
	})
	id := created["id"].(string)
	updatedAt0, _ := created["updated_at"].(string)

	rr := doReq(t, h, "PUT", "/api/v1/tasks/"+id+"/skills", token,
		map[string]any{"skills": []string{"tdd", "debugging"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("set skills status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	skills, ok := got["skills"].([]any)
	if !ok || len(skills) != 2 || skills[0] != "tdd" || skills[1] != "debugging" {
		t.Fatalf("echoed skills = %v", got["skills"])
	}

	// The GET response reflects the write (taskColumns/scanTask wiring), and
	// updated_at advances — a consumer polling on it must not see stale pins.
	rr = doReq(t, h, "GET", "/api/v1/tasks/"+id, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get task status = %d, body %s", rr.Code, rr.Body.String())
	}
	got = decodeMap(t, rr)
	skills, ok = got["skills"].([]any)
	if !ok || len(skills) != 2 || skills[0] != "tdd" || skills[1] != "debugging" {
		t.Fatalf("task skills after set = %v", got["skills"])
	}
	if updatedAt1, _ := got["updated_at"].(string); updatedAt1 == "" || updatedAt1 == updatedAt0 {
		t.Fatalf("updated_at after set = %q, want it to advance from %q", updatedAt1, updatedAt0)
	}

	// Blank entries are dropped and duplicates removed: the response reflects
	// what was actually persisted, not the raw request.
	rr = doReq(t, h, "PUT", "/api/v1/tasks/"+id+"/skills", token,
		map[string]any{"skills": []string{"tdd", "", "  ", "tdd", "review"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("set skills with blanks/dupes status = %d, body %s", rr.Code, rr.Body.String())
	}
	got = decodeMap(t, rr)
	if skills, ok := got["skills"].([]any); !ok || len(skills) != 2 || skills[0] != "tdd" || skills[1] != "review" {
		t.Fatalf("echoed skills with blanks/dupes = %v", got["skills"])
	}

	// An empty list clears rather than merges. Sent as null: the JSON
	// round-trip through jsonb is where nil-vs-empty tends to break.
	rr = doReq(t, h, "PUT", "/api/v1/tasks/"+id+"/skills", token,
		map[string]any{"skills": nil})
	if rr.Code != http.StatusOK {
		t.Fatalf("clear skills status = %d, body %s", rr.Code, rr.Body.String())
	}
	got = decodeMap(t, rr)
	if skills, ok := got["skills"].([]any); !ok || len(skills) != 0 {
		t.Fatalf("echoed skills after clear = %v", got["skills"])
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/"+id, token, nil)
	got = decodeMap(t, rr)
	if skills, ok := got["skills"].([]any); !ok || len(skills) != 0 {
		t.Fatalf("task skills after clear = %v", got["skills"])
	}

	rr = doReq(t, h, "PUT", "/api/v1/tasks/WL-999/skills", token, map[string]any{"skills": []string{"tdd"}})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("set skills on unknown task status = %d, want 404", rr.Code)
	}
}

// TestTaskKindsAgreeAcrossSources proves the tasks.kind CHECK constraint and
// validKinds both admit every generated kind: validKinds derives from
// ns.TaskKinds, the handler rejects anything outside it, and the insert
// rejects anything outside the CHECK, so creating one task per kind fails
// here if either is missing one.
//
// That is containment, not equality. The two directions it cannot see are
// pinned elsewhere: a CHECK wider than ns.TaskKinds by internal/store's
// TestKindCheckConstraintMatchesGeneratedKinds, which reads the constraint
// back, and a stale internal/ns/gen.go by internal/ns's
// TestTaskKindsMatchTurtle, which re-reads ns/concept.ttl independently.
func TestTaskKindsAgreeAcrossSources(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	for _, k := range ns.TaskKinds {
		t.Run(k, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/tasks", token,
				map[string]any{"project": "proj", "title": "t", "priority": "high", "kind": k})
			if rr.Code != http.StatusCreated {
				t.Fatalf("create kind %q status = %d, want 201; body %s", k, rr.Code, rr.Body.String())
			}
		})
	}
}

// TestCreateTaskWithFollowUpTo checks the one-round-trip path: the edge lands in
// the same transaction as the insert, so there is no window where the follow-up
// exists without its origin.
func TestCreateTaskWithFollowUpTo(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Origin", "priority": "medium", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Loose end", "priority": "medium", "kind": "chore",
		"follow_up_to": "WL-1",
	})

	rr := doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get task status = %d, body %s", rr.Code, rr.Body.String())
	}
	var got struct {
		Edges struct {
			Out []struct{ To, Type string } `json:"out"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode task: %v", err)
	}
	if len(got.Edges.Out) != 1 ||
		got.Edges.Out[0].Type != "followUpTo" || got.Edges.Out[0].To != "WL-1" {
		t.Fatalf("out edges = %+v, want one followUpTo WL-1", got.Edges.Out)
	}
}

// TestCreateTaskUnknownFollowUpTo checks the named 404, so it cannot be
// confused with the project lookup's.
func TestCreateTaskUnknownFollowUpTo(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	rr := doReq(t, h, "POST", "/api/v1/tasks", token, map[string]any{
		"project": "proj", "title": "Loose end", "priority": "medium", "kind": "chore",
		"follow_up_to": "WL-99",
	})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "WL-99") {
		t.Fatalf("body %s, want it to name the missing origin", rr.Body.String())
	}
}

// TestEdgeEndpointAcceptsFollowUpTo checks the generic edge endpoint, both
// directions of the request shape and the delete.
func TestEdgeEndpointAcceptsFollowUpTo(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Origin", "priority": "medium", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Loose end", "priority": "medium", "kind": "chore",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "followUpTo"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "followUpTo"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove edge status = %d, body %s", rr.Code, rr.Body.String())
	}
}

// TestEdgeEndpointAcceptsDuplicateOf checks the generic edge endpoint carries
// the fourth type — there is no dedicated duplicate route — and that the
// second canonical is refused by the partial unique index.
func TestEdgeEndpointAcceptsDuplicateOf(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"Canonical", "Duplicate", "Other canonical"} {
		createTaskViaAPI(t, h, token, map[string]any{
			"project": "proj", "title": title, "priority": "medium", "kind": "bug",
		})
	}

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "duplicateOf"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d, body %s", rr.Code, rr.Body.String())
	}

	// A duplicate names exactly one canonical task (WL-REQ-87).
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-3", "type": "duplicateOf"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("second canonical status = %d, want 409; body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get task status = %d, body %s", rr.Code, rr.Body.String())
	}
	var got struct {
		Edges struct {
			Out []struct{ To, Type string } `json:"out"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode task: %v", err)
	}
	if len(got.Edges.Out) != 1 ||
		got.Edges.Out[0].Type != "duplicateOf" || got.Edges.Out[0].To != "WL-1" {
		t.Fatalf("out edges = %+v, want one duplicateOf WL-1", got.Edges.Out)
	}

	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "duplicateOf"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove edge status = %d, body %s", rr.Code, rr.Body.String())
	}
}

// TestEdgeEndpointRejectsUnknownType pins that the guard is a closed set and
// that its message names every accepted type, so the four spellings cannot
// drift apart.
func TestEdgeEndpointRejectsUnknownType(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"One", "Two"} {
		createTaskViaAPI(t, h, token, map[string]any{
			"project": "proj", "title": title, "priority": "medium", "kind": "bug",
		})
	}
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "duplicates"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	for _, typ := range []string{"dependsOn", "childOf", "followUpTo", "duplicateOf"} {
		if !strings.Contains(rr.Body.String(), typ) {
			t.Fatalf("body %s, want it to name %q", rr.Body.String(), typ)
		}
	}
}

// TestListTasksByRepoAndBranch covers what the local merge reporter needs
// from the list endpoint: narrow to the repo the client is sitting in, and
// read back the server-authoritative branch name so the client never has to
// render one itself.
func TestListTasksByRepoAndBranch(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	if err := st.AddRepo(context.Background(), "proj", "acme/app"); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}
	if err := st.AddRepo(context.Background(), "other", "acme/other"); err != nil {
		t.Fatalf("AddRepo other: %v", err)
	}
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Fix the thing", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "other", "title": "Not mine", "priority": "high", "kind": "feature"})

	// A remote URL works as well as owner/name: the client has a remote.
	rr := doReq(t, h, "GET", "/api/v1/tasks?repo="+url.QueryEscape("git@github.com:acme/app.git"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	var got struct {
		Tasks []struct {
			ID     string `json:"id"`
			Branch string `json:"branch"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	if len(got.Tasks) != 1 {
		t.Fatalf("tasks = %+v, want only this repo's", got.Tasks)
	}
	if got.Tasks[0].Branch != "WL-1-fix-the-thing" {
		t.Fatalf("branch = %q, want WL-1-fix-the-thing", got.Tasks[0].Branch)
	}

	// A repo that is not a repo is a 422, not a silently unfiltered list.
	rr = doReq(t, h, "GET", "/api/v1/tasks?repo=nope", token, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad repo status = %d, want 422", rr.Code)
	}
}

// TestListTasksUpdatedSince covers the incremental sync path a client
// polls with: a watermark narrows the list, and a watermark that is
// not a timestamp is refused rather than silently ignored — an ignored one
// would look like a working incremental sync while returning everything.
func TestListTasksUpdatedSince(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Fix the thing", "priority": "high", "kind": "feature"})

	ids := func(rr *httptest.ResponseRecorder) []string {
		t.Helper()
		var got struct {
			Tasks []struct {
				ID string `json:"id"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode %s: %v", rr.Body.String(), err)
		}
		out := make([]string, 0, len(got.Tasks))
		for _, task := range got.Tasks {
			out = append(out, task.ID)
		}
		return out
	}

	past := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	rr := doReq(t, h, "GET", "/api/v1/tasks?updated_since="+past, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := ids(rr); len(got) != 1 {
		t.Fatalf("updated_since=past: got %v, want the one task", got)
	}

	future := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	rr = doReq(t, h, "GET", "/api/v1/tasks?updated_since="+future, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := ids(rr); len(got) != 0 {
		t.Fatalf("updated_since=future: got %v, want none", got)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks?updated_since=yesterday", token, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad updated_since status = %d, want 422", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "updated_since") {
		t.Fatalf("bad updated_since body = %s, want it to name the parameter", rr.Body.String())
	}
}

// listDetailRow is the subset of GET /api/v1/tasks?detail=true's row shape
// these tests care about. Edges is a pointer so its absence (unexpanded
// path) is distinguishable from an empty object.
type listDetailRow struct {
	ID      string `json:"id"`
	Blocked *bool  `json:"blocked"`
	Edges   *struct {
		Out []struct {
			To   string `json:"to"`
			Type string `json:"type"`
		} `json:"out"`
		In []struct {
			From string `json:"from"`
			Type string `json:"type"`
		} `json:"in"`
	} `json:"edges"`
}

// TestListTasksDetailExpansion proves the unexpanded task list is unchanged
// (no "blocked" or "edges" key on any row) while detail=true adds both per
// row, that empty edge lists serialize as [] rather than null, that row
// order is preserved, and that worklode_list_expansions_total{tasks,detail}
// increments only on the expanded request.
func TestListTasksDetailExpansion(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, admin, err := api.NewServer(st, api.Config{})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	createProject(t, st, "proj")
	for _, title := range []string{"One", "Two", "Three", "Four"} {
		createTaskViaAPI(t, h, token, map[string]any{
			"project": "proj", "title": title, "priority": "medium", "kind": "feature",
		})
	}
	// WL-2 dependsOn WL-1.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"}); rr.Code != http.StatusCreated {
		t.Fatalf("dependsOn edge: %d %s", rr.Code, rr.Body)
	}
	// WL-3 childOf WL-1.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/edges", token, map[string]any{"from": "WL-3", "type": "childOf"}); rr.Code != http.StatusCreated {
		t.Fatalf("childOf edge: %d %s", rr.Code, rr.Body)
	}

	list := func(qs string) []listDetailRow {
		t.Helper()
		rr := doReq(t, h, "GET", "/api/v1/tasks?project=proj"+qs, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("list %s: %d %s", qs, rr.Code, rr.Body)
		}
		var got struct {
			Tasks []listDetailRow `json:"tasks"`
		}
		decodeInto(t, rr, &got)
		return got.Tasks
	}

	unexpanded := list("")
	if len(unexpanded) != 4 {
		t.Fatalf("unexpanded: got %d tasks, want 4", len(unexpanded))
	}
	for _, row := range unexpanded {
		if row.Blocked != nil {
			t.Errorf("unexpanded %s: blocked present, want absent", row.ID)
		}
		if row.Edges != nil {
			t.Errorf("unexpanded %s: edges present, want absent", row.ID)
		}
	}

	metrics := func() string {
		t.Helper()
		return doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	}
	const detailMetric = `worklode_list_expansions_total{endpoint="tasks",expansion="detail"}`
	if strings.Contains(metrics(), detailMetric) {
		t.Errorf("unexpanded request touched %s", detailMetric)
	}

	expanded := list("&detail=true")
	if len(expanded) != 4 {
		t.Fatalf("expanded: got %d tasks, want 4", len(expanded))
	}
	for i, row := range expanded {
		if row.ID != unexpanded[i].ID {
			t.Fatalf("row order differs at %d: expanded %s, unexpanded %s", i, row.ID, unexpanded[i].ID)
		}
	}

	if got := metrics(); !strings.Contains(got, detailMetric+" 1") {
		t.Errorf("expanded request did not record %s = 1:\n%s", detailMetric, got)
	}

	byID := make(map[string]listDetailRow, len(expanded))
	for _, row := range expanded {
		byID[row.ID] = row
	}

	wl2 := byID["WL-2"]
	if wl2.Blocked == nil || !*wl2.Blocked {
		t.Errorf("WL-2 blocked = %v, want true", wl2.Blocked)
	}
	if wl2.Edges == nil || len(wl2.Edges.Out) != 1 || wl2.Edges.Out[0].To != "WL-1" || wl2.Edges.Out[0].Type != "buildDependsOn" {
		t.Errorf("WL-2 edges.out = %+v, want [{WL-1 buildDependsOn}]", wl2.Edges)
	}

	wl1 := byID["WL-1"]
	if wl1.Blocked == nil || *wl1.Blocked {
		t.Errorf("WL-1 blocked = %v, want false", wl1.Blocked)
	}
	if wl1.Edges == nil || len(wl1.Edges.Out) != 0 {
		t.Errorf("WL-1 edges.out = %+v, want []", wl1.Edges)
	}
	if wl1.Edges == nil || len(wl1.Edges.In) != 2 ||
		wl1.Edges.In[0].From != "WL-2" || wl1.Edges.In[0].Type != "buildDependsOn" ||
		wl1.Edges.In[1].From != "WL-3" || wl1.Edges.In[1].Type != "childOf" {
		t.Errorf("WL-1 edges.in = %+v, want [{WL-2 buildDependsOn} {WL-3 childOf}]", wl1.Edges)
	}

	wl4 := byID["WL-4"]
	if wl4.Edges == nil || wl4.Edges.Out == nil || len(wl4.Edges.Out) != 0 {
		t.Errorf("WL-4 edges.out = %#v, want [] (non-nil, empty)", wl4.Edges)
	}
	if wl4.Edges == nil || wl4.Edges.In == nil || len(wl4.Edges.In) != 0 {
		t.Errorf("WL-4 edges.in = %#v, want [] (non-nil, empty)", wl4.Edges)
	}
}

// TestListTasksDetailMatchesGetTask guards against the list-detail and
// get-task edge/blocked projections drifting apart: both read the same
// store facts and must agree.
func TestListTasksDetailMatchesGetTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocker", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocked", "priority": "high", "kind": "feature"})
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"}); rr.Code != http.StatusCreated {
		t.Fatalf("blocks edge: %d %s", rr.Code, rr.Body)
	}

	rr := doReq(t, h, "GET", "/api/v1/tasks?project=proj&detail=true", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rr.Code, rr.Body)
	}
	var list struct {
		Tasks []listDetailRow `json:"tasks"`
	}
	decodeInto(t, rr, &list)
	var row listDetailRow
	for _, r := range list.Tasks {
		if r.ID == "WL-2" {
			row = r
		}
	}
	if row.ID != "WL-2" {
		t.Fatalf("WL-2 missing from list: %+v", list.Tasks)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get: %d %s", rr.Code, rr.Body)
	}
	var single listDetailRow
	decodeInto(t, rr, &single)

	if row.Blocked == nil || single.Blocked == nil || *row.Blocked != *single.Blocked {
		t.Errorf("blocked: list %v, get %v", row.Blocked, single.Blocked)
	}
	if row.Edges == nil || single.Edges == nil || !reflect.DeepEqual(*row.Edges, *single.Edges) {
		t.Errorf("edges: list %+v, get %+v", row.Edges, single.Edges)
	}
}

func TestTaskSecretsOverAPI(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	rec := doReq(t, h, http.MethodPost, "/api/v1/projects", token,
		map[string]string{"id": "secapi", "name": "Sec", "key": "SA"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", rec.Code, rec.Body.String())
	}

	rec = doReq(t, h, http.MethodPost, "/api/v1/tasks", token, map[string]any{
		"project": "secapi", "title": "creds", "priority": "medium", "kind": "chore",
		"secrets": []string{"KUBECONFIG_HZDEV", "OPENALEX_API_KEY"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID      string   `json:"id"`
		Secrets []string `json:"secrets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(created.Secrets) != 2 || created.Secrets[0] != "KUBECONFIG_HZDEV" {
		t.Fatalf("secrets = %v; want the two declared names", created.Secrets)
	}

	// The brief shows the declaration (acceptance 1).
	rec = doReq(t, h, http.MethodGet, "/api/v1/tasks/"+created.ID+"/brief", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("brief: %d %s", rec.Code, rec.Body.String())
	}
	var brief struct {
		Task struct {
			Secrets []string `json:"secrets"`
		} `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &brief); err != nil {
		t.Fatalf("decode brief: %v", err)
	}
	if len(brief.Task.Secrets) != 2 {
		t.Fatalf("brief secrets = %v; want 2 names", brief.Task.Secrets)
	}

	// PATCH replaces the list.
	rec = doReq(t, h, http.MethodPatch, "/api/v1/tasks/"+created.ID, token,
		map[string]any{"secrets": []string{"GITHUB_TOKEN"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}
	var patched struct {
		Secrets []string `json:"secrets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(patched.Secrets) != 1 || patched.Secrets[0] != "GITHUB_TOKEN" {
		t.Fatalf("patched secrets = %v; want [GITHUB_TOKEN]", patched.Secrets)
	}
}

func TestTaskSecretsRejectsBadNames(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	rec := doReq(t, h, http.MethodPost, "/api/v1/projects", token,
		map[string]string{"id": "secbad", "name": "SecBad", "key": "SB"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", rec.Code, rec.Body.String())
	}
	// A value or ref smuggled into the name field, then names that satisfy the
	// grammar but redirect loading in a `lode secret exec` child (WL-REQ-68).
	for _, name := range []string{
		"op://Employee/GitHub token/credential",
		"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PATH", "IFS", "BASH_ENV",
	} {
		rec = doReq(t, h, http.MethodPost, "/api/v1/tasks", token, map[string]any{
			"project": "secbad", "title": "bad", "priority": "medium", "kind": "chore",
			"secrets": []string{name},
		})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("secret name %q: %d %s; want 422", name, rec.Code, rec.Body.String())
		}
	}
}

// TestPatchTaskKind covers WL-101: kind becomes editable through PATCH, with
// the creation gate's validation, alias normalisation, and a change-log
// entry through the normal event path.
func TestPatchTaskKind(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Retag me", "priority": "medium", "kind": "feature",
	})

	rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"kind": "design"})
	if rr.Code != http.StatusOK {
		t.Fatalf("retag status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["kind"] != "design" {
		t.Fatalf("kind after patch = %v, want design", got["kind"])
	}

	// The retired alias normalises exactly as creation does.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"kind": "spec"})
	if rr.Code != http.StatusOK {
		t.Fatalf("alias retag status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["kind"] != "design" {
		t.Fatalf("kind after alias patch = %v, want design", got["kind"])
	}

	// An unknown kind is refused with the shared message.
	rr = doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"kind": "epic"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown kind status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

// TestEdgeEndpointAcceptsLegacyTypeNames checks an older client's snake_case
// edge type is stored under its ontology name (WL-REQ-1655).
func TestEdgeEndpointAcceptsLegacyTypeNames(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Parent", "priority": "medium", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Child", "priority": "medium", "kind": "chore",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "child_of"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d, body %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"childOf"`) {
		t.Fatalf("edge not stored as childOf: %s", rr.Body.String())
	}
	rr = doReq(t, h, "DELETE", "/api/v1/tasks/WL-2/edges", token,
		map[string]any{"to": "WL-1", "type": "child_of"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove edge status = %d, body %s", rr.Code, rr.Body.String())
	}
}

// TestTaskReviewersRoute covers POST /api/v1/tasks/{id}/reviewers: replace
// semantics, the roster on the task detail read, and the 422 for an actor
// that does not exist.
func TestTaskReviewersRoute(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	docActor(t, st, "bob")
	docActor(t, st, "carol")
	created := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "T", "priority": "medium", "kind": "feature",
	})
	id := created["id"].(string)

	set := func(reviewers ...string) *httptest.ResponseRecorder {
		return doReq(t, h, "POST", "/api/v1/tasks/"+id+"/reviewers", token,
			model.SetTaskReviewersInput{Reviewers: reviewers})
	}
	roster := func() []string {
		t.Helper()
		rr := doReq(t, h, "GET", "/api/v1/tasks/"+id, token, nil)
		var d model.TaskDetail
		decodeInto(t, rr, &d)
		return d.Reviewers
	}

	rr := set("carol", "bob")
	if rr.Code != http.StatusOK {
		t.Fatalf("set status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := roster(); !slices.Equal(got, []string{"carol", "bob"}) {
		t.Fatalf("roster = %v, want [carol bob]", got)
	}
	if rr := set("stranger"); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown actor status = %d, want 422", rr.Code)
	}
	if rr := set("bob"); rr.Code != http.StatusOK {
		t.Fatalf("replace status = %d", rr.Code)
	}
	if got := roster(); !slices.Equal(got, []string{"bob"}) {
		t.Fatalf("roster = %v, want [bob]", got)
	}
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-99999/reviewers", token,
		model.SetTaskReviewersInput{}); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task status = %d, want 404", rr.Code)
	}
}

// TestDeployDependsOnEdgeRoute: the edges route stores and removes a
// deployDependsOn edge, refuses one that closes a loop with another kind, and
// the brief lists no blocker for the dependent (WL-REQ-1901).
func TestDeployDependsOnEdgeRoute(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"First", "Second"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "high", "kind": "feature"})
	}
	edge := func(method, on, to, typ string, want int) {
		t.Helper()
		if rr := doReq(t, h, method, "/api/v1/tasks/"+on+"/edges", token, map[string]any{"to": to, "type": typ}); rr.Code != want {
			t.Fatalf("%s %s %s %s: %d %s, want %d", method, on, typ, to, rr.Code, rr.Body, want)
		}
	}
	edge("POST", "WL-2", "WL-1", "deployDependsOn", http.StatusCreated)
	edge("POST", "WL-1", "WL-2", "buildDependsOn", http.StatusUnprocessableEntity)
	var brief model.Brief
	rr := doReq(t, h, "GET", "/api/v1/tasks/WL-2/brief", token, nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &brief); err != nil || len(brief.OpenBlockers) != 0 {
		t.Errorf("open blockers = %+v, %v, want none", brief.OpenBlockers, err)
	}
	edge("DELETE", "WL-2", "WL-1", "deployDependsOn", http.StatusNoContent)
	edge("DELETE", "WL-2", "WL-1", "deployDependsOn", http.StatusNotFound)
}

// TestTaskTextWithNUL: no column holds a NUL, so a request with one is the
// caller's mistake (422) and names the field.
func TestTaskTextWithNUL(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Work", "priority": "medium", "kind": "feature"})
	for _, tc := range []struct {
		method, path, field string
		value               any
	}{
		{"POST", "/api/v1/tasks", "title", "a\x00b"},
		{"POST", "/api/v1/tasks", "body", "a\x00b"},
		{"POST", "/api/v1/tasks", "workflow", "a\x00b"},
		{"PATCH", "/api/v1/tasks/WL-1", "title", "a\x00b"},
		{"PATCH", "/api/v1/tasks/WL-1", "body", "a\x00b"},
		{"PATCH", "/api/v1/tasks/WL-1", "workflow", "a\x00b"},
		{"PATCH", "/api/v1/tasks/WL-1", "deliverables", []string{"manual", "a\x00b"}},
		{"POST", "/api/v1/tasks/WL-1/complete", "message", "a\x00b"},
		{"POST", "/api/v1/projects/proj/deliverables", "name", "a\x00b"},
	} {
		body := map[string]any{tc.field: tc.value}
		if tc.method == "POST" {
			body = map[string]any{"project": "proj", "title": "New", "priority": "medium", "kind": "feature", tc.field: tc.value}
		}
		rr := doReq(t, h, tc.method, tc.path, token, body)
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), tc.field+" holds a NUL character") {
			t.Errorf("%s with a NUL in %s = %d %s", tc.method, tc.field, rr.Code, rr.Body.String())
		}
	}
	// The six characters that spell one are ordinary text.
	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"body": `write \u0000`}); rr.Code != http.StatusOK {
		t.Errorf("a body that writes \\u0000 out = %d %s", rr.Code, rr.Body.String())
	}
}
