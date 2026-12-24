package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// specProgressPlan is a plan covering one section of progressSpecBody. Its
// first task is plain; a second, when asked for, waits on the first.
func specProgressPlan(anchor string, second bool) model.Markdown {
	body := "---\nstatus: draft\ncovers:\n  - 066-progress.md#" + anchor + "\n---\n\n# Plan\n\n## Tasks\n\n" +
		"### Task 1 — First\n\n```yaml\nkind: feature\npriority: high\n```\n\nDo it.\n"
	if second {
		body += "\n### Task 2 — Second\n\n```yaml\nkind: feature\npriority: high\nblockedBy: [1]\n```\n\nThen this.\n"
	}
	return model.Markdown(body)
}

func acceptPlanViaAPI(t *testing.T, h http.Handler, token string, id int64) []string {
	t.Helper()
	rr := doReq(t, h, "POST", docPath(id, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan %d status = %d, body %s", id, rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	var ids []string
	for _, task := range accepted.Tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

// TestSpecProgress is WL-REQ-1963 over HTTP. Plan B is created first but is
// blockedBy plan A, so A comes first. A's second task waits on its first, B's
// task waits on plan A, and section 3 has no plan. A task-scoped token reads
// only its own task, so the other tasks drop out of the plans but stay in
// the counts (WL-RULE-1918).
func TestSpecProgress(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	planB := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-b", Body: specProgressPlan("sec-2", false),
	})
	planA := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-a", Body: specProgressPlan("sec-1", true),
	})
	if rr := doReq(t, h, "POST", docPath(planB.ID, "/edges"), token,
		model.DocEdgeInput{Type: "blockedBy", To: "066-a"}); rr.Code >= 300 {
		t.Fatalf("link blockedBy status = %d, body %s", rr.Code, rr.Body.String())
	}
	tasksA := acceptPlanViaAPI(t, h, token, planA.ID)
	tasksB := acceptPlanViaAPI(t, h, token, planB.ID)

	read := func(tok string) model.SpecProgress {
		t.Helper()
		rr := doReq(t, h, "GET", docPath(spec.ID, "/progress"), tok, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET progress status = %d, body %s", rr.Code, rr.Body.String())
		}
		var sp model.SpecProgress
		decodeInto(t, rr, &sp)
		return sp
	}
	type row struct{ ID, Stall, BlockedBy string }
	rows := func(p model.ProgressPlan) []row {
		var out []row
		for _, task := range p.Tasks {
			out = append(out, row{task.ID, task.Stall, task.BlockedBy})
		}
		return out
	}
	wantCounts := []model.ProgressSlice{
		{State: "blocked", Count: 2}, {State: "idle", Count: 1}, {State: "unplanned", Count: 1},
	}

	sp := read(token)
	if sp.Ref != "WL-SPEC-66" || sp.Status != "draft" {
		t.Errorf("spec = %s %s, want WL-SPEC-66 draft", sp.Ref, sp.Status)
	}
	if len(sp.Sections) != 3 || sp.Sections[0].Rule == "" || sp.Sections[2].State != "unplanned" {
		t.Errorf("sections = %+v", sp.Sections)
	}
	if len(sp.Plans) != 2 || sp.Plans[0].Doc != planA.ID || sp.Plans[1].Doc != planB.ID {
		t.Fatalf("plans = %+v, want A then B", sp.Plans)
	}
	if got := sp.Plans[1].BlockedBy; len(got) != 1 || got[0] != sp.Plans[0].Ref {
		t.Errorf("B blocked by %v, want [%s]", got, sp.Plans[0].Ref)
	}
	if got, want := rows(sp.Plans[0]), []row{{tasksA[0], "idle", ""}, {tasksA[1], "blocked", tasksA[0]}}; !reflect.DeepEqual(got, want) {
		t.Errorf("A tasks = %+v, want %+v", got, want)
	}
	if got, want := rows(sp.Plans[1]), []row{{tasksB[0], "blocked", ""}}; !reflect.DeepEqual(got, want) {
		t.Errorf("B tasks = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(sp.Counts, wantCounts) {
		t.Errorf("counts = %+v, want %+v", sp.Counts, wantCounts)
	}

	// A token bound to A's first task may read no other task.
	scoped := read(mintTaskToken(t, h, token, tasksA[0], nil).Token)
	if got, want := rows(scoped.Plans[0]), []row{{tasksA[0], "idle", ""}}; !reflect.DeepEqual(got, want) {
		t.Errorf("scoped A tasks = %+v, want %+v", got, want)
	}
	if len(scoped.Plans[1].Tasks) != 0 {
		t.Errorf("scoped B tasks = %+v, want none", scoped.Plans[1].Tasks)
	}
	if !reflect.DeepEqual(scoped.Counts, wantCounts) {
		t.Errorf("scoped counts = %+v, want %+v", scoped.Counts, wantCounts)
	}
	if scoped.Plans[0].Open != 2 {
		t.Errorf("scoped A open = %d, want 2", scoped.Plans[0].Open)
	}

	// A plan is not a spec, and an unknown id is no document.
	for _, id := range []int64{planA.ID, 999999} {
		if rr := doReq(t, h, "GET", docPath(id, "/progress"), token, nil); rr.Code != http.StatusNotFound {
			t.Errorf("GET progress of %d = %d, want 404", id, rr.Code)
		}
	}

	scrape := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	if want := `route="/api/v1/docs/{id}/progress"`; !strings.Contains(scrape, want) {
		t.Errorf("metrics carry no %s", want)
	}
}

// TestSpecProgressTaskFacts covers the per-task facts the task pane reads
// from WL-REQ-1963: who holds a live lease (WL-REQ-1934), the open PR's URL
// (WL-REQ-1964), and which kind of turn awaits the subject (WL-REQ-1935).
func TestSpecProgressTaskFacts(t *testing.T) {
	t.Parallel()
	st, h, _, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	store.SeedCrewForTests(t, st, "proj", "alice")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 66, Slug: "066-progress", Body: progressSpecBody,
	})
	body := "---\nstatus: draft\ncovers:\n  - 066-progress.md#sec-1\n---\n\n# Plan\n\n## Tasks\n"
	for i, name := range []string{"Leased", "With PR", "Awaiting approval", "Awaiting decision"} {
		body += fmt.Sprintf("\n### Task %d — %s", i+1, name) + "\n\n```yaml\nkind: feature\npriority: high\n```\n\nDo it.\n"
	}
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "066-a", Body: model.Markdown(body),
	})
	ids := acceptPlanViaAPI(t, h, token, plan.ID)
	leased, withPR, approval, decision := ids[0], ids[1], ids[2], ids[3]

	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+leased+"/claim", token,
		map[string]any{"worktree": "host:/wt-leased"}); rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	const prURL = "https://github.com/org/repo/pull/7"
	seedEvent(t, st, "spec-progress-facts-pr", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "org/repo", Number: 7, Title: "work", State: "open",
			HeadRef: withPR + "-work", HeadSHA: "sha7", URL: prURL, OpenedAt: st.Now(),
		}, "")
		return err
	})
	alice := "alice"
	seedEvent(t, st, "spec-progress-facts-approval", func(tx *sql.Tx, _ int64) error {
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "task", approval, "r1", "", nil, &alice, nil)
		return err
	})
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+decision+"/decisions", token,
		poseBody("scope", "yes_no")); rr.Code != http.StatusCreated {
		t.Fatalf("pose decision status = %d, body %s", rr.Code, rr.Body.String())
	}

	rr := doReq(t, h, "GET", docPath(spec.ID, "/progress"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET progress status = %d, body %s", rr.Code, rr.Body.String())
	}
	var sp model.SpecProgress
	decodeInto(t, rr, &sp)
	if len(sp.Plans) != 1 {
		t.Fatalf("plans = %+v, want one", sp.Plans)
	}
	type facts struct{ LeaseHolder, PRURL, Stall, Turn string }
	got := map[string]facts{}
	for _, task := range sp.Plans[0].Tasks {
		got[task.ID] = facts{task.LeaseHolder, task.PRURL, task.Stall, task.Turn}
	}
	want := map[string]facts{
		leased:   {LeaseHolder: "alice", Stall: "working"},
		withPR:   {PRURL: prURL, Stall: "idle"},
		approval: {Stall: "your_turn", Turn: "approval"},
		decision: {Stall: "your_turn", Turn: "decision"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("task facts = %+v, want %+v", got, want)
	}
}
