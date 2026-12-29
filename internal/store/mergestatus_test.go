package store

import (
	"database/sql"
	"fmt"
	"maps"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// mergeStatusFixture has project horndb over acme/app and acme/infra, both with
// a dev environment, and a dependent task whose edge waits for a prerequisite.
type mergeStatusFixture struct {
	t        *testing.T
	s        *Store
	dep, pre *model.Task
}

func newMergeStatusFixture(t *testing.T) *mergeStatusFixture {
	t.Helper()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/app", "merged")
	mapRepo(t, s, "horndb", "acme/infra", "merged")
	f := &mergeStatusFixture{t: t, s: s,
		dep: createTask(t, s, taskTestNow, defaultTaskInput()),
		pre: createTask(t, s, taskTestNow, defaultTaskInput())}
	if err := addEdge(t, s, f.dep.ID, f.pre.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	f.land("", "acme/app", "app-0")
	f.land("", "acme/infra", "infra-0")
	f.deploy("acme/app", "dev", "app-0")
	f.deploy("acme/infra", "dev", "infra-0")
	return f
}

func (f *mergeStatusFixture) tx(fn func(tx *sql.Tx) error) {
	f.t.Helper()
	if err := f.s.Tx(f.t.Context(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *mergeStatusFixture) pr(task *model.Task, repo string, number int64, state, sha string) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		_, _, err := UpsertPR(tx, PullRequest{Repo: repo, Number: number, State: state, HeadRef: task.ID + "-x", HeadSHA: sha}, "")
		return err
	})
}

// land appends sha to repo's main, as work of taskID when it is set.
func (f *mergeStatusFixture) land(taskID, repo, sha string) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		if _, err := AppendMainCommit(tx, repo, sha, taskTestNow); err != nil {
			return err
		}
		return InsertTaskCommit(tx, TaskCommit{TaskID: taskID, Repo: repo, SHA: sha, Source: "marker", SeenAt: taskTestNow})
	})
}

func (f *mergeStatusFixture) deploy(repo, env, sha string) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		id, err := MainIDForSHA(tx, repo, sha)
		if err != nil {
			return err
		}
		return BumpEnvDeployGH(tx, taskTestNow, repo, env, *id)
	})
}

func (f *mergeStatusFixture) group(repo, head, base string, pr int64, ended bool) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		return RecordMergeGroup(tx, MergeGroup{Repo: repo, HeadSHA: head, BaseSHA: base, PRNumber: pr}, f.s.Now(), ended)
	})
}

// due asserts the statuses due as sha to waits-for, and records them as posted.
func (f *mergeStatusFixture) due(when string, want map[string]string) {
	f.t.Helper()
	due, err := f.s.DueMergeStatuses(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range due {
		got[m.SHA] = m.WaitsFor
		if err := f.s.RecordMergeStatus(f.t.Context(), m); err != nil {
			f.t.Fatal(err)
		}
	}
	if !maps.Equal(got, want) {
		f.t.Errorf("%s: due = %v, want %v", when, got, want)
	}
}

// TestDueMergeStatuses follows the status of an open pull request through what
// can change it (WL-REQ-1901).
func TestDueMergeStatuses(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	other := createTask(t, f.s, taskTestNow, defaultTaskInput())
	f.pr(f.dep, "acme/app", 1, "open", "dep-1")
	f.pr(other, "acme/app", 2, "open", "other-1")
	f.pr(&model.Task{ID: "no-task"}, "acme/app", 3, "open", "none-1")
	f.pr(other, "acme/unmapped", 4, "open", "unmapped-1")
	f.pr(&model.Task{ID: "no-task"}, "acme/app", 5, "closed", "none-closed")
	f.pr(&model.Task{ID: "no-task"}, "acme/app", 6, "merged", "none-merged")
	f.pr(&model.Task{ID: "no-task"}, "acme/unmapped", 7, "open", "unmapped-none")
	f.due("opened", map[string]string{"dep-1": f.pre.ID, "other-1": "", "none-1": ""})
	f.due("nothing changed", map[string]string{})

	f.pr(f.dep, "acme/app", 1, "open", "dep-2")
	f.due("new commit", map[string]string{"dep-2": f.pre.ID})
	var n int
	if err := f.s.db.QueryRow(`SELECT count(*) FROM merge_statuses`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d statuses kept (%v), want the 3 that are in force", n, err)
	}

	if err := addEdge(t, f.s, other.ID, f.pre.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	f.due("edge added", map[string]string{"other-1": f.pre.ID})
	f.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM task_edges WHERE from_task = $1`, other.ID)
		return err
	})
	f.due("edge removed", map[string]string{"other-1": ""})

	// Another repo's prerequisite holds until it is deployed.
	f.land(f.pre.ID, "acme/infra", "infra-1")
	walkTo(t, f.s, f.pre.ID, "merged")
	f.due("prerequisite merged elsewhere", map[string]string{})
	f.deploy("acme/infra", "dev", "infra-1")
	f.due("prerequisite deployed", map[string]string{"dep-2": ""})
}

// A pull request that belongs to no task waits for none, on its head and in the
// queue, until it is linked to one that waits. A queue entry for an unknown pull
// request has no status (WL-REQ-1901).
func TestDueMergeStatusesWithoutTask(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	none := &model.Task{ID: "no-task"}
	f.pr(none, "acme/app", 1, "open", "none-1")
	f.pr(none, "acme/unmapped", 2, "open", "unmapped-1")
	f.group("acme/app", "q-none", "app-0", 1, false)
	f.group("acme/app", "q-unknown", "q-none", 99, false)
	f.group("acme/unmapped", "q-unmapped", "x-0", 2, false)
	f.due("opened", map[string]string{"none-1": "", "q-none": ""})
	f.due("nothing changed", map[string]string{})

	f.pr(f.dep, "acme/app", 1, "open", "none-1")
	f.due("linked to a task", map[string]string{"none-1": f.pre.ID, "q-none": f.pre.ID})

	f.pr(f.dep, "acme/app", 99, "open", "late-1")
	f.due("unknown pull request arrived", map[string]string{"late-1": f.pre.ID, "q-unknown": f.pre.ID})

	f.group("acme/app", "q-none", "app-0", 1, true)
	f.group("acme/app", "q-unknown", "q-none", 99, true)
	f.pr(none, "acme/app", 3, "open", "none-3")
	f.pr(none, "acme/app", 3, "closed", "none-4")
	f.due("closed before its status", map[string]string{})
}

// Pending statuses come first, so successes cannot use up a pass before them.
func TestDueMergeStatusesPendingFirst(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	for i := range int64(3) {
		f.pr(&model.Task{ID: "no-task"}, "acme/app", 10+i, "open", fmt.Sprintf("a-%d", i))
	}
	f.pr(f.dep, "acme/infra", 1, "open", "z-dep")
	due, err := f.s.DueMergeStatuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 4 || due[0].SHA != "z-dep" {
		t.Errorf("due = %v, want 4 with z-dep first", due)
	}
}

// A deleted prerequisite, an abandoned one, and a deleted dependent release the
// merge, although the edge row stays.
func TestDueMergeStatusesReleased(t *testing.T) {
	t.Parallel()
	for name, release := range map[string]func(f *mergeStatusFixture){
		"abandoned": func(f *mergeStatusFixture) { walkTo(f.t, f.s, f.pre.ID, "abandoned") },
		"deleted":   func(f *mergeStatusFixture) { f.delete(f.pre.ID) },
		"dependent": func(f *mergeStatusFixture) { f.delete(f.dep.ID) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMergeStatusFixture(t)
			f.pr(f.dep, "acme/app", 1, "open", "dep-1")
			f.due("opened", map[string]string{"dep-1": f.pre.ID})
			release(f)
			f.due(name, map[string]string{"dep-1": ""})
		})
	}
}

func (f *mergeStatusFixture) delete(id string) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, id)
		return err
	})
}

// TestDueMergeStatusesInTheQueue: a prerequisite of the same repo counts as
// merged for a queue entry behind it, and for no other commit (WL-REQ-1901).
func TestDueMergeStatusesInTheQueue(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	third := createTask(t, f.s, taskTestNow, defaultTaskInput())
	f.pr(f.pre, "acme/app", 1, "open", "pre-1")
	f.pr(f.dep, "acme/app", 2, "open", "dep-1")
	f.pr(third, "acme/app", 3, "open", "third-1")
	f.due("opened", map[string]string{"pre-1": "", "dep-1": f.pre.ID, "third-1": ""})

	f.group("acme/app", "q-pre", "app-0", 1, false)
	f.group("acme/app", "q-third", "q-pre", 3, false)
	f.group("acme/app", "q-dep", "q-third", 2, false)
	f.due("prerequisite two ahead", map[string]string{"q-pre": "", "q-third": "", "q-dep": ""})

	// The queue rebuilt in the other order.
	f.group("acme/app", "q-pre", "app-0", 1, true)
	f.group("acme/app", "q-third", "q-pre", 3, true)
	f.group("acme/app", "q-dep", "q-third", 2, true)
	f.group("acme/app", "r-dep", "app-0", 2, false)
	f.group("acme/app", "r-pre", "r-dep", 1, false)
	f.due("prerequisite behind", map[string]string{"r-dep": f.pre.ID, "r-pre": ""})

	// The entry ahead has left the queue by merging, and the push that lands it
	// has not arrived.
	f.group("acme/app", "s-pre", "app-0", 1, false)
	f.group("acme/app", "s-dep", "s-pre", 2, false)
	f.group("acme/app", "s-pre", "app-0", 1, true)
	f.due("prerequisite just merged", map[string]string{"s-dep": ""})

	// Landed, then reopened: the entry on main no longer speaks for it.
	f.land(f.pre.ID, "acme/app", "s-pre")
	f.pr(f.pre, "acme/app", 1, "merged", "pre-1")
	walkTo(t, f.s, f.pre.ID, "merged")
	f.due("prerequisite landed", map[string]string{"dep-1": "", "r-dep": ""})
	f.tx(func(tx *sql.Tx) error {
		if err := ClearTaskCommits(tx, f.pre.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE tasks SET state = 'ready' WHERE id = $1`, f.pre.ID)
		return err
	})
	f.due("prerequisite reopened", map[string]string{"dep-1": f.pre.ID, "r-dep": f.pre.ID, "s-dep": f.pre.ID})
}

// A queue entry ahead with work elsewhere counts for its own repo only.
func TestDueMergeStatusesQueueOtherRepo(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	f.pr(f.pre, "acme/app", 1, "open", "pre-1")
	f.pr(f.pre, "acme/infra", 9, "open", "pre-9")
	f.pr(f.dep, "acme/app", 2, "open", "dep-1")
	f.group("acme/app", "q-pre", "app-0", 1, false)
	f.group("acme/app", "q-dep", "q-pre", 2, false)
	f.due("open elsewhere", map[string]string{"pre-1": "", "pre-9": "", "dep-1": f.pre.ID, "q-pre": "", "q-dep": f.pre.ID})
}

// An entry stays ended when its deliveries arrive in the wrong order, and a loop
// in what they claim ends the walk.
func TestRecordMergeGroupOrderAndLoop(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	f.pr(f.dep, "acme/app", 2, "closed", "dep-1")
	f.group("acme/app", "q-1", "app-0", 2, true)
	f.group("acme/app", "q-1", "app-0", 2, false)
	f.due("ended first", map[string]string{})
	f.group("acme/app", "q-2", "q-2", 2, false)
	f.due("its own base", map[string]string{"q-2": f.pre.ID})
}

// TestDeployWarnings: a task warns in each environment it reached before a
// prerequisite from another repo (WL-REQ-1901).
func TestDeployWarnings(t *testing.T) {
	t.Parallel()
	f := newMergeStatusFixture(t)
	warn := func(when string, want ...string) {
		t.Helper()
		got, err := f.s.DeployWarnings(t.Context(), f.dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		var envs []string
		for _, w := range got {
			if w.ID != f.pre.ID {
				t.Errorf("%s: warning names %s, want %s", when, w.ID, f.pre.ID)
			}
			envs = append(envs, w.Environment)
		}
		if len(envs) != len(want) || (len(want) > 0 && envs[0] != want[0]) {
			t.Errorf("%s: warnings on %v, want %v", when, envs, want)
		}
	}
	f.land(f.pre.ID, "acme/infra", "infra-1")
	walkTo(t, f.s, f.pre.ID, "merged")
	f.deploy("acme/infra", "prod", "infra-0")
	f.land(f.dep.ID, "acme/app", "app-1")
	f.deploy("acme/app", "prod", "app-0")
	warn("deployed nowhere")
	f.deploy("acme/infra", "dev", "infra-1")
	f.deploy("acme/app", "dev", "app-1")
	warn("both on dev")
	f.deploy("acme/app", "prod", "app-1")
	warn("ahead on prod", "prod")
	f.deploy("acme/infra", "prod", "infra-1")
	warn("both on prod")

	// A prerequisite of the same repo gives no warning.
	same := createTask(t, f.s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, f.s, f.dep.ID, same.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	f.pr(same, "acme/app", 7, "open", "same-1")
	warn("same repo, not merged")
}
