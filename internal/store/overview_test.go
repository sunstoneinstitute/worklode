// Store reads for the server-side drift derivers and the read-only overview
// frontier (docs/plans/2026-07-30-drift-and-overview-2-server-derivers.md,
// task 7). These compose the same fixture helpers tasks_test.go,
// changes_test.go, artifacts_test.go and delivery_test.go already use.

package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestTaskPRs(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())

	// Bound: head ref carries the task id, so UpsertPR correlates it.
	if _, err := upsertPR(t, s, defaultPR(task.ID), ""); err != nil {
		t.Fatalf("upsertPR bound: %v", err)
	}
	// Unbound: head ref matches no task, and there is no body trailer either.
	unbound := defaultPR(task.ID)
	unbound.Number = 2
	unbound.HeadRef = "unrelated-branch"
	if _, err := upsertPR(t, s, unbound, ""); err != nil {
		t.Fatalf("upsertPR unbound: %v", err)
	}
	// Bound but abandoned: its files never landed, so WL-SPEC-82 keeps it out.
	closed := defaultPR(task.ID)
	closed.Number = 3
	closed.State = "closed"
	if _, err := upsertPR(t, s, closed, ""); err != nil {
		t.Fatalf("upsertPR closed: %v", err)
	}

	prs, err := s.TaskPRs(context.Background())
	if err != nil {
		t.Fatalf("TaskPRs: %v", err)
	}
	if len(prs) != 1 || prs[0].Repo != "sunstoneinstitute/demo" || prs[0].Number != 1 || prs[0].TaskID != task.ID {
		t.Fatalf("TaskPRs = %+v; want the one open task-bound PR", prs)
	}
}

func TestAllDependsOnEdges(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, b.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("addEdge blocks: %v", err)
	}
	if err := addEdge(t, s, b.ID, a.ID, "childOf"); err != nil {
		t.Fatalf("addEdge childOf: %v", err)
	}

	edges, err := s.AllDependsOnEdges(context.Background())
	if err != nil {
		t.Fatalf("AllDependsOnEdges: %v", err)
	}
	if len(edges) != 1 || edges[0].FromTask != b.ID || edges[0].ToTask != a.ID || edges[0].Type != "buildDependsOn" || edges[0].Source != "manual" {
		t.Fatalf("AllDependsOnEdges = %+v; want exactly %s buildDependsOn %s", edges, b.ID, a.ID)
	}
}

// TestAllDependsOnEdgesExcludesDeletedEndpoints: soft delete leaves task_edges
// alone (WL-REQ-117), so the filter has to be in the read. Otherwise a deleted
// task enters the overview's critical path, and AllDependsOnEdges disagrees with
// BlockingFanOut on the same screen.
func TestAllDependsOnEdgesExcludesDeletedEndpoints(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := context.Background()
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())

	for _, e := range [][2]string{{a.ID, b.ID}, {b.ID, c.ID}} {
		if err := addEdge(t, s, e[1], e[0], "buildDependsOn"); err != nil {
			t.Fatalf("addEdge blocks %s->%s: %v", e[0], e[1], err)
		}
	}
	// Deleting b takes out both the edge it blocks (a->b, deleted head) and
	// the edge it blocks with (b->c, deleted tail).
	if err := deleteTask(t, s, b.ID, "stig", "no longer needed"); err != nil {
		t.Fatalf("deleteTask: %v", err)
	}

	edges, err := s.AllDependsOnEdges(ctx)
	if err != nil {
		t.Fatalf("AllDependsOnEdges: %v", err)
	}
	if len(edges) != 0 {
		t.Fatalf("AllDependsOnEdges = %+v; want no edge touching the deleted task", edges)
	}
}

// TestFrontierMirrorsClaimNextOrder checks Frontier's own contract — rank
// order out, fan-out map populated — and guards the sharing that makes the
// mirror hold: both surfaces run rankedFrontier, so a change that gives one
// of them a private pipeline again shows up here. It is not an independent
// check of the ranking; rankTasks' own tests are that.
func TestFrontierMirrorsClaimNextOrder(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := context.Background()

	lowIn := defaultTaskInput()
	lowIn.Priority = "low"
	low := createTask(t, s, claimNextTestNow, lowIn)

	critIn := defaultTaskInput()
	critIn.Priority = "critical"
	crit := createTask(t, s, claimNextTestNow, critIn)

	// Give low a blocking fan-out so the fan-out map has something to assert on.
	filler := createTask(t, s, claimNextTestNow, defaultTaskInput())
	if err := addEdge(t, s, filler.ID, low.ID, "buildDependsOn"); err != nil {
		t.Fatalf("addEdge: %v", err)
	}

	tasks, fanOut, err := s.Frontier(ctx, "")
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}
	if len(tasks) != 2 || tasks[0].ID != crit.ID {
		t.Fatalf("Frontier order = %v; critical priority must sort first", taskIDs(tasks))
	}
	if fanOut == nil {
		t.Fatalf("Frontier fan-out map is nil")
	}
	if fanOut[low.ID] != 1 {
		t.Fatalf("Frontier fan-out[%s] = %d, want 1", low.ID, fanOut[low.ID])
	}

	// The mirror contract: Frontier's head equals ClaimNext's dry-run pick.
	res, err := s.ClaimNext(ctx, ClaimNextOpts{DryRun: true})
	if err != nil || res.Task == nil {
		t.Fatalf("ClaimNext dry run: %+v, %v", res, err)
	}
	if res.Task.ID != tasks[0].ID {
		t.Fatalf("frontier head %s != claim-next pick %s", tasks[0].ID, res.Task.ID)
	}
}

func TestAllArtifactsByID(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	a := defaultArtifact()

	id, err := createArtifact(t, s, a)
	if err != nil {
		t.Fatalf("createArtifact: %v", err)
	}

	byID, err := s.AllArtifactsByID(context.Background())
	if err != nil {
		t.Fatalf("AllArtifactsByID: %v", err)
	}
	got, ok := byID[id]
	if !ok {
		t.Fatalf("AllArtifactsByID missing id %d: %v", id, byID)
	}
	if got.Kind != a.Kind || got.Name != a.Name || got.Version != a.Version || got.Repo != a.Repo || got.SourceSHA != a.SourceSHA {
		t.Fatalf("AllArtifactsByID[%d] = %+v; want round-trip of %+v", id, got, a)
	}
}

func TestAllReleaseFrontiersAndHasMainCommit(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	mainID, err := AppendMainCommit(tx, "acme/app", "deadbeef1", artifactsTestNow)
	if err != nil {
		t.Fatalf("AppendMainCommit: %v", err)
	}
	if err := SetReleaseFrontier(tx, "acme/app", "v1.0.0", mainID, artifactsTestNow); err != nil {
		t.Fatalf("SetReleaseFrontier: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	frontiers, err := s.AllReleaseFrontiers(context.Background())
	if err != nil {
		t.Fatalf("AllReleaseFrontiers: %v", err)
	}
	if len(frontiers) != 1 || frontiers[0].Repo != "acme/app" || frontiers[0].Tag != "v1.0.0" || frontiers[0].SHA != "deadbeef1" {
		t.Fatalf("AllReleaseFrontiers = %+v; want one row for acme/app v1.0.0 @ deadbeef1", frontiers)
	}

	ok, err := s.HasMainCommit(context.Background(), "acme/app", "deadbeef1")
	if err != nil || !ok {
		t.Fatalf("HasMainCommit(known) = %v, %v; want true, nil", ok, err)
	}
	ok, err = s.HasMainCommit(context.Background(), "acme/app", "unknown-sha")
	if err != nil || ok {
		t.Fatalf("HasMainCommit(unknown) = %v, %v; want false, nil", ok, err)
	}
}

// TestKnownMainCommits covers the bulk commit guard the deploy deriver
// prefetches through: one query answers every pair, a pair whose sha belongs
// to a different repo is not a match (main_commits is UNIQUE (repo, sha), so
// a sha alone is not a key), and empty input issues no query at all.
func TestKnownMainCommits(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	ctx := context.Background()

	err := s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := AppendMainCommit(tx, "acme/app", "sha-a", artifactsTestNow); err != nil {
			return err
		}
		_, err := AppendMainCommit(tx, "acme/other", "sha-b", artifactsTestNow)
		return err
	})
	if err != nil {
		t.Fatalf("seed main commits: %v", err)
	}

	got, err := s.KnownMainCommits(ctx, []RepoSHA{
		{Repo: "acme/app", SHA: "sha-a"},
		{Repo: "acme/other", SHA: "sha-b"},
		{Repo: "acme/app", SHA: "sha-b"}, // right sha, wrong repo
		{Repo: "acme/app", SHA: "never-seen"},
	})
	if err != nil {
		t.Fatalf("KnownMainCommits: %v", err)
	}
	for _, k := range []RepoSHA{{Repo: "acme/app", SHA: "sha-a"}, {Repo: "acme/other", SHA: "sha-b"}} {
		if !got[k] {
			t.Errorf("KnownMainCommits missing %+v", k)
		}
	}
	for _, k := range []RepoSHA{{Repo: "acme/app", SHA: "sha-b"}, {Repo: "acme/app", SHA: "never-seen"}} {
		if got[k] {
			t.Errorf("KnownMainCommits reported %+v as known", k)
		}
	}
	if len(got) != 2 {
		t.Errorf("KnownMainCommits = %v; want only the two present pairs keyed", got)
	}

	empty, err := s.KnownMainCommits(ctx, nil)
	if err != nil {
		t.Fatalf("KnownMainCommits(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("KnownMainCommits(nil) = %v; want an empty non-nil map and no query", empty)
	}
}
