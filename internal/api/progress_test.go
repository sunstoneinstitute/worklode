package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// progressSpecBody is a spec with three anchored sections, the ones
// progressPlanBody covers.
const progressSpecBody = `---
status: draft
---

# Progress

## 1. Why {#sec-1}

Why body.

## 2. Scope {#sec-2}

Scope body.

## 3. Model {#sec-3}

Model body.
`

// progressPlanBody covers those three sections and mints two tasks, so
// accepting it puts the plan in not_started (§1.1) and every section in
// "Accepted, not started" (§1.2).
const progressPlanBody = `---
status: draft
covers:
  - 066-progress.md#sec-1
  - 066-progress.md#sec-2
  - 066-progress.md#sec-3
---

# Progress plan

## Tasks

### Task 1 — First task

` + "```yaml" + `
kind: feature
priority: high
` + "```" + `

Do the first thing.

### Task 2 — Second task

` + "```yaml" + `
kind: feature
priority: medium
` + "```" + `

Do the second thing.
`

// seedProgressProject creates the project, its spec, and an accepted plan
// covering the spec. It returns the spec document, for tests that need its
// id.
func seedProgressProject(t *testing.T, h http.Handler, token, project string) model.Doc {
	t.Helper()
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: project, Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody,
	})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: project, Kind: "plan", Slug: "066-progress-plan",
		Body: progressPlanBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	if len(accepted.Tasks) != 2 {
		t.Fatalf("accepting the plan minted %d tasks, want 2", len(accepted.Tasks))
	}
	return spec
}

// progressOf reads GET /api/v1/projects/{id}/progress as a session, or as the
// open subject when session is "".
func progressOf(t *testing.T, h http.Handler, project, session string) model.ProjectProgress {
	t.Helper()
	rr := withSession(t, h, "GET", "/api/v1/projects/"+project+"/progress", session, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET progress = %d, body %s", rr.Code, rr.Body)
	}
	var p model.ProjectProgress
	decodeInto(t, rr, &p)
	return p
}

// specIn finds one spec by ref in a progress answer, with its group's key.
func specIn(t *testing.T, p model.ProjectProgress, ref string) (model.ProgressSpec, string) {
	t.Helper()
	for _, g := range p.Groups {
		for _, s := range g.Specs {
			if s.Ref == ref {
				return s, g.Key
			}
		}
	}
	t.Fatalf("%s is in no group: %+v", ref, p.Groups)
	return model.ProgressSpec{}, ""
}

// TestProjectProgress: the page's data over real rows. One spec covered by
// one accepted plan whose tasks are all unstarted lands in Active, with one
// entry per section, the documents' own URLs, no rally, and the cursor to
// follow from.
func TestProjectProgress(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedProgressProject(t, h, token, "proj")

	p := progressOf(t, h, "proj", "")
	spec, group := specIn(t, p, "WL-SPEC-66")
	if group != "active" || p.Counts.Active != 1 {
		t.Errorf("group = %q, counts = %+v; want the spec active", group, p.Counts)
	}
	if spec.URL != "/projects/proj/spec/66" {
		t.Errorf("spec url = %q", spec.URL)
	}
	if len(spec.Sections) != 3 {
		t.Fatalf("sections = %+v; want 3", spec.Sections)
	}
	for _, sec := range spec.Sections {
		if sec.State != "not_started" {
			t.Errorf("section %s is %q; want not_started", sec.Anchor, sec.State)
		}
	}
	if len(spec.Plans) != 1 {
		t.Fatalf("plans = %+v; want 1", spec.Plans)
	}
	plan := spec.Plans[0]
	if plan.URL != "/projects/proj/plan/1" {
		t.Errorf("plan url = %q", plan.URL)
	}
	if plan.Landed != 0 || plan.Open != 2 || len(plan.Tasks) != 2 {
		t.Errorf("plan = %+v; want two open tasks", plan)
	}
	for _, task := range plan.Tasks {
		if task.ID == "" || task.Title == "" || task.Position == "" {
			t.Errorf("task %+v lacks what its cell shows", task)
		}
	}
	if p.Rally != nil || p.Draft != nil {
		t.Errorf("rally = %+v, draft = %+v; want neither", p.Rally, p.Draft)
	}
	if head, err := st.EventLogHorizonID(context.Background()); err != nil || p.EventCursor > head {
		t.Errorf("event cursor = %d, head = %d (%v); want a cursor at or before the head", p.EventCursor, head, err)
	}
}

// TestProjectProgressWithoutASpec: the API answers a project with no spec with
// nothing in any group, and 404s a project that does not exist. The page draws its
// not-found view for both (WL-REQ-1334).
func TestProjectProgressWithoutASpec(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "bare")

	if p := progressOf(t, h, "bare", ""); p.Counts != (model.ProgressCounts{}) {
		t.Errorf("counts = %+v; want none", p.Counts)
	}
	for _, path := range []string{"", "/summary", "/spec/1", "/events"} {
		if rr := doReq(t, h, "GET", "/api/v1/projects/nope/progress"+path, "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("GET progress%s of an unknown project = %d; want 404", path, rr.Code)
		}
	}
}

// TestProgressNavEntry: the project's own record says whether it has a spec,
// which is what the project's navigation links Progress by (WL-REQ-332), and
// the page's address serves the SPA.
func TestProgressNavEntry(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "bare")
	seedProgressProject(t, h, token, "proj")

	for project, want := range map[string]bool{"proj": true, "bare": false} {
		rr := doReq(t, h, "GET", "/api/v1/projects/"+project, token, nil)
		var got model.ProjectDetail
		decodeInto(t, rr, &got)
		if got.HasSpecs != want {
			t.Errorf("project %s: has_specs = %v; want %v", project, got.HasSpecs, want)
		}
	}
	if rr := getPage(t, h, "/projects/proj/progress"); !strings.Contains(rr.Body.String(), "<title>Worklode</title>") {
		t.Errorf("GET /projects/proj/progress is not the SPA shell: %s", rr.Body)
	}
}

// TestProgressSpecRow: GET .../progress/spec/{doc} is exactly the row the full
// answer holds, and 404s a doc that is not a live spec of this project: a
// plan's own id, a spec of another project, and an id naming no document
// (WL-REQ-1787).
func TestProgressSpecRow(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	spec := seedProgressProject(t, h, token, "proj")
	otherSpec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "other", Kind: "spec", Number: 1, Slug: "001-other", Body: progressSpecBody,
	})

	rr := doReq(t, h, "GET", fmt.Sprintf("/api/v1/projects/proj/progress/spec/%d", spec.ID), "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET progress/spec/%d = %d, body %s", spec.ID, rr.Code, rr.Body)
	}
	var row model.ProgressSpec
	decodeInto(t, rr, &row)
	want, _ := specIn(t, progressOf(t, h, "proj", ""), "WL-SPEC-66")
	if fmt.Sprintf("%+v", row) != fmt.Sprintf("%+v", want) {
		t.Errorf("row = %+v\nwant the full answer's %+v", row, want)
	}

	for name, doc := range map[string]int64{
		"a plan's own id":           want.Plans[0].Doc,
		"a spec of another project": otherSpec.ID,
		"an id naming nothing":      spec.ID + 10000,
	} {
		if rr := doReq(t, h, "GET", fmt.Sprintf("/api/v1/projects/proj/progress/spec/%d", doc), "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("%s: GET progress/spec/%d = %d, want 404", name, doc, rr.Code)
		}
	}
}

// TestProgressSummary: GET .../progress/summary is the full answer without its
// spec rows (WL-REQ-1787).
func TestProgressSummary(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedProgressProject(t, h, token, "proj")

	rr := doReq(t, h, "GET", "/api/v1/projects/proj/progress/summary", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET progress/summary = %d, body %s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), `"groups"`) {
		t.Errorf("the summary carries spec rows, which the row route owns: %s", rr.Body)
	}
	var sum model.ProgressSummary
	decodeInto(t, rr, &sum)
	full := progressOf(t, h, "proj", "")
	if sum.Counts != full.Counts || !slices.Equal(sum.Bar, full.Bar) || sum.Rally != nil {
		t.Errorf("summary = %+v; want counts %+v and bar %+v", sum, full.Counts, full.Bar)
	}
}

// offered renders the acts on something as "act" or "act: reason", so a test
// can compare a whole slot at once.
func offered(acts []model.ProgressOffer) string {
	var out []string
	for _, a := range acts {
		if a.Reason != "" {
			out = append(out, a.Act+": "+a.Reason)
		} else {
			out = append(out, a.Act)
		}
	}
	return strings.Join(out, " | ")
}

// TestProgressActsByViewer: who is offered what, and why not (WL-REQ-1337,
// WL-REQ-1783). Accept is on a draft spec and a draft plan and is the
// owner's alone; Plan is on a spec with an unplanned section; Rally and
// Review are on every row, Review refused while nobody is set to review the
// document or a review of it is open. A token is offered none, since the acts
// are a browser session's (WL-REQ-1771).
func TestProgressActsByViewer(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj")
	dana := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	erin := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "erin", "name": "Erin", "groups": []string{"user"},
	})
	token, err := st.CreateToken(context.Background(), "dana", "acts token", nil)
	if err != nil {
		t.Fatalf("create token for dana: %v", err)
	}
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 67, Slug: "067-unplanned", Body: progressSpecBody,
	})
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan", Body: progressPlanBody,
	})

	reviewed, _ := specIn(t, progressOf(t, h, "proj", dana), "WL-SPEC-66")
	setReviewers := fmt.Sprintf("/api/v1/docs/%d/reviewers", reviewed.Doc)
	if rr := doReq(t, h, "POST", setReviewers, token, model.SetDocReviewersInput{Reviewers: []string{"erin"}}); rr.Code != http.StatusOK {
		t.Fatalf("set reviewers = %d: %s", rr.Code, rr.Body)
	}

	for _, tc := range []struct{ name, session, planned, unplanned, plan string }{
		{name: "the owner", session: dana,
			planned:   "accept | rally | review",
			unplanned: "accept | plan | rally | review: WL-SPEC-67 has no reviewers yet",
			plan:      "accept | review: WL-PLAN-1 has no reviewers yet"},
		{name: "another reader", session: erin,
			planned:   "accept: WL-SPEC-66 is owned by Dana | rally | review",
			unplanned: "accept: WL-SPEC-67 is owned by Dana | plan | rally | review: WL-SPEC-67 has no reviewers yet",
			plan:      "accept: WL-PLAN-1 is owned by Dana | review: WL-PLAN-1 has no reviewers yet"},
	} {
		p := progressOf(t, h, "proj", tc.session)
		spec, _ := specIn(t, p, "WL-SPEC-66")
		if got := offered(spec.Acts); got != tc.planned {
			t.Errorf("%s: a planned spec offers %q; want %q", tc.name, got, tc.planned)
		}
		if got := offered(spec.Plans[0].Acts); got != tc.plan {
			t.Errorf("%s: a draft plan offers %q; want %q", tc.name, got, tc.plan)
		}
		bare, _ := specIn(t, p, "WL-SPEC-67")
		if got := offered(bare.Acts); got != tc.unplanned {
			t.Errorf("%s: an unplanned spec offers %q; want %q", tc.name, got, tc.unplanned)
		}
	}

	// The reason names its page: the document with no reviewers, the open review
	link := func(ref string) model.SentencePart {
		t.Helper()
		spec, _ := specIn(t, progressOf(t, h, "proj", dana), ref)
		if act := spec.Acts[len(spec.Acts)-1]; act.Link != nil {
			return *act.Link
		}
		return model.SentencePart{}
	}
	if got, want := link("WL-SPEC-67"), (model.SentencePart{Text: "No reviewers", URL: "/projects/proj/spec/67"}); got != want {
		t.Errorf("a spec with no reviewers links %+v; want %+v", got, want)
	}
	var opened model.Review
	rr := doReq(t, h, "POST", "/api/v1/reviews", token, model.OpenReviewInput{Doc: reviewed.Doc})
	if err := json.Unmarshal(rr.Body.Bytes(), &opened); err != nil || opened.ID == 0 {
		t.Fatalf("open review = %d: %s", rr.Code, rr.Body)
	}
	if got, want := link("WL-SPEC-66"), (model.SentencePart{Text: fmt.Sprintf("Review %d is open", opened.ID), URL: fmt.Sprintf("/projects/proj/reviews/%d", opened.ID)}); got != want {
		t.Errorf("a spec under review links %+v; want %+v", got, want)
	}

	rr = doReq(t, h, "GET", "/api/v1/projects/proj/progress", token, nil)
	if strings.Contains(rr.Body.String(), `"acts"`) {
		t.Errorf("a token is offered acts it cannot take: %s", rr.Body)
	}
}

// TestProgressActsWhenNotSignedIn: a reader of an open instance who is not
// signed in sees every act, each refused with its reason (WL-REQ-1337), and
// the routes refuse them too.
func TestProgressActsWhenNotSignedIn(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan",
		Body: model.Markdown(strings.Replace(string(progressPlanBody), "  - 066-progress.md#sec-3\n", "", 1)),
	})

	spec, _ := specIn(t, progressOf(t, h, "proj", ""), "WL-SPEC-66")
	if got, want := offered(spec.Acts), "accept: sign in to accept | plan: sign in to create a planning task | "+
		"rally: sign in to assemble a rally | review: sign in to request a review"; got != want {
		t.Errorf("spec acts = %q; want %q", got, want)
	}
	if got, want := offered(spec.Plans[0].Acts), "accept: sign in to accept | review: sign in to request a review"; got != want {
		t.Errorf("plan acts = %q; want %q", got, want)
	}
	for _, act := range progressActs {
		if rr := jsonPost(t, h, "/api/v1/projects/proj/progress/"+act, "", `{}`); rr.Code != http.StatusForbidden {
			t.Errorf("%s with no session = %d; want 403", act, rr.Code)
		}
	}
}

// progressActs are the page's write routes under .../progress/.
var progressActs = []string{"accept", "plan", "rally/add", "rally/confirm", "rally/discard", "merge"}

// TestProgressSpecWithAPlanningTask: a spec with a section no plan covers
// offers Plan until its planning task is open, and then names the task
// instead of offering a second one (WL-REQ-1783).
func TestProgressSpecWithAPlanningTask(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj")
	dana := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	token, err := st.CreateToken(context.Background(), "dana", "plan token", nil)
	if err != nil {
		t.Fatalf("create token for dana: %v", err)
	}
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	rr := jsonPost(t, h, "/api/v1/projects/proj/progress/plan", dana, fmt.Sprintf(`{"doc":%d}`, spec.ID))
	if rr.Code != http.StatusOK {
		t.Fatalf("plan = %d, body %s", rr.Code, rr.Body)
	}
	var planned model.ProgressPlanResponse
	decodeInto(t, rr, &planned)
	row, _ := specIn(t, progressOf(t, h, "proj", dana), "WL-SPEC-66")
	if row.PlanningTask == "" || row.PlanningTask != planned.Task {
		t.Errorf("planning task = %q; want %q", row.PlanningTask, planned.Task)
	}
	if got := offered(row.Acts); got != "accept | rally | review: WL-SPEC-66 has no reviewers yet" {
		t.Errorf("acts = %q; want no Plan beside an open planning task", got)
	}
}

// TestProgressWritesNeedABrowserSession: every act is a signed-in browser
// session's alone (WL-REQ-1771, WL-REQ-1338): a token, no session, and a post
// without the page's headers are each refused, and a body naming an actor is
// a 422.
func TestProgressWritesNeedABrowserSession(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj")
	dana := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	token, err := st.CreateToken(context.Background(), "dana", "session token", nil)
	if err != nil {
		t.Fatalf("create token for dana: %v", err)
	}
	for _, act := range progressActs {
		path := "/api/v1/projects/proj/progress/" + act
		if rr := doReq(t, h, "POST", path, token, map[string]any{}); rr.Code != http.StatusForbidden {
			t.Errorf("%s with a token = %d; want 403", act, rr.Code)
		}
		if rr := jsonPost(t, h, path, "", `{}`); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s with no session = %d; want 401", act, rr.Code)
		}
		if rr := withSession(t, h, "POST", path, dana, `{}`); rr.Code != http.StatusForbidden {
			t.Errorf("%s without the page's headers = %d; want 403", act, rr.Code)
		}
		if rr := jsonPost(t, h, path, dana, `{"actor":"erin"}`); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s naming an actor = %d; want 422", act, rr.Code)
		}
		if rr := jsonPost(t, h, "/api/v1/projects/nope/progress/"+act, dana, `{}`); rr.Code != http.StatusNotFound {
			t.Errorf("%s on an unknown project = %d; want 404", act, rr.Code)
		}
	}
}

// TestProgressStallCountsForAReader is WL-REQ-1962 in the page's data: a
// signed-in reader gets a spec's open tasks counted per reason in the rule's
// order. One task waits on the reader's decision (your turn), the other has
// nobody on it (idle). A spec with no open task has no counts.
func TestProgressStallCountsForAReader(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	token := seedActor(t, st, "carol", "human", "Carol", true)
	createProject(t, st, "proj")
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 67, Slug: "067-unplanned", Body: progressSpecBody,
	})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-progress-plan", Body: progressPlanBody,
	})
	tasks := acceptPlanViaAPI(t, h, token, plan.ID)

	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	if rr := doReq(t, h, "POST", "/api/v1/projects/proj/participants", token,
		map[string]any{"actor": "dana", "role": "editor"}); rr.Code != http.StatusCreated {
		t.Fatalf("add crew status = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+tasks[1]+"/assign", token,
		map[string]any{"assignee": "dana"}); rr.Code != http.StatusOK {
		t.Fatalf("assign status = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+tasks[1]+"/decisions", token,
		poseBody("way", "yes_no")); rr.Code != http.StatusCreated {
		t.Fatalf("pose decision status = %d, body %s", rr.Code, rr.Body.String())
	}

	p := progressOf(t, h, "proj", session)
	spec, _ := specIn(t, p, "WL-SPEC-66")
	want := []model.ProgressSlice{{State: "your_turn", Count: 1}, {State: "idle", Count: 1}}
	if !slices.Equal(spec.Counts, want) {
		t.Errorf("WL-SPEC-66 counts = %+v; want %+v", spec.Counts, want)
	}
	if other, _ := specIn(t, p, "WL-SPEC-67"); len(other.Counts) != 0 {
		t.Errorf("WL-SPEC-67 has no open task but counts %+v", other.Counts)
	}
}
