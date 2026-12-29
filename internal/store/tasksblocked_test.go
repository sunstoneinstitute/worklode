package store

import (
	"cmp"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestBlocksEdgeAndBlockedTaskIDs(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	blocker := createTask(t, s, taskTestNow, defaultTaskInput()) // HDB-1
	blocked := createTask(t, s, taskTestNow, defaultTaskInput()) // HDB-2

	if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}

	// Blocked while the blocker is ready.
	ids, err := s.BlockedTaskIDs(ctx)
	if err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	}
	if !ids[blocked.ID] || ids[blocker.ID] {
		t.Fatalf("BlockedTaskIDs with blocker ready: got %v, want only %s", ids, blocked.ID)
	}
	if !isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked(%s): want true while blocker ready", blocked.ID)
	}

	// Still blocked while the blocker is in_progress.
	walkTo(t, s, blocker.ID, "in_progress")
	ids, err = s.BlockedTaskIDs(ctx)
	if err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	}
	if !ids[blocked.ID] {
		t.Fatalf("BlockedTaskIDs with blocker in_progress: %s missing from %v", blocked.ID, ids)
	}

	// Unblocked once the blocker is merged (legal walk: in_review then merged).
	if err := transition(t, s, taskTestNow, blocker.ID, "in_progress", "in_review"); err != nil {
		t.Fatalf("transition to in_review: %v", err)
	}
	if err := transition(t, s, taskTestNow, blocker.ID, "in_review", "merged"); err != nil {
		t.Fatalf("transition to merged: %v", err)
	}
	ids, err = s.BlockedTaskIDs(ctx)
	if err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	}
	if ids[blocked.ID] {
		t.Fatalf("BlockedTaskIDs with blocker merged: %s should be unblocked, got %v", blocked.ID, ids)
	}
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked(%s): want false after blocker merged", blocked.ID)
	}
}

// TestIsTaskBlockedAgreesWithBlockedTaskIDs pins the single-task reader the
// task page uses against the map form the lists use. Both render the same
// "blocked" chip, so a page and a list must never disagree about one task.
func TestIsTaskBlockedAgreesWithBlockedTaskIDs(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	blocker := createTask(t, s, taskTestNow, defaultTaskInput()) // HDB-1
	blocked := createTask(t, s, taskTestNow, defaultTaskInput()) // HDB-2
	loose := createTask(t, s, taskTestNow, defaultTaskInput())   // HDB-3

	if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}

	agree := func(when string) map[string]bool {
		t.Helper()
		ids, err := s.BlockedTaskIDs(ctx)
		if err != nil {
			t.Fatalf("BlockedTaskIDs %s: %v", when, err)
		}
		for _, id := range []string{blocker.ID, blocked.ID, loose.ID} {
			got, err := s.IsTaskBlocked(ctx, id)
			if err != nil {
				t.Fatalf("IsTaskBlocked(%s) %s: %v", id, when, err)
			}
			if got != ids[id] {
				t.Fatalf("IsTaskBlocked(%s) %s: got %v, BlockedTaskIDs says %v",
					id, when, got, ids[id])
			}
		}
		return ids
	}

	// With the blocker ready the edge bites — otherwise the agreement below
	// would hold vacuously, with nothing blocked either way.
	if ids := agree("with blocker ready"); !ids[blocked.ID] {
		t.Fatalf("fixture: %s should be blocked while %s is ready", blocked.ID, blocker.ID)
	}

	walkTo(t, s, blocker.ID, "merged")
	if ids := agree("with blocker merged"); ids[blocked.ID] {
		t.Fatalf("fixture: %s should be unblocked once %s merged", blocked.ID, blocker.ID)
	}
}

// TestBlockedTaskIDsDeliveredBlocker pins taskClosed for a blocker with no commit
// attribution: it gates on DefaultDoneState, so every state from merged onward
// leaves it unblocking. Narrowing that back to merged-or-abandoned would make
// these dependents block again.
func TestBlockedTaskIDsDeliveredBlocker(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"deployed_dev", "deployed_prod", "released"} {
		t.Run(state, func(t *testing.T) {
			s := openTaskStore(t)
			ctx := t.Context()

			blocker := createTask(t, s, taskTestNow, defaultTaskInput())
			blocked := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
				t.Fatalf("AddEdge blocks: %v", err)
			}
			walkTo(t, s, blocker.ID, state)

			ids, err := s.BlockedTaskIDs(ctx)
			if err != nil {
				t.Fatalf("BlockedTaskIDs: %v", err)
			}
			if ids[blocked.ID] {
				t.Fatalf("BlockedTaskIDs with blocker %s: %s should be unblocked, got %v",
					state, blocked.ID, ids)
			}
			if isBlocked(t, s, blocked.ID) {
				t.Fatalf("IsBlocked(%s): want false with blocker %s", blocked.ID, state)
			}
		})
	}
}

func TestBlockedTaskIDsAbandonedBlocker(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	if err := transition(t, s, taskTestNow, blocker.ID, "ready", "abandoned"); err != nil {
		t.Fatalf("abandon blocker: %v", err)
	}
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: abandoned blocker must not block")
	}
}

// TestBlockedTaskIDsPerRepoDoneState pins the per-repo closed predicate
// (WL-REQ-87): a blocker stops blocking at or past *its repo mapping's*
// done_state, not at one fixed tuple of states. The same merged blocker is
// closed in a repo that gates on merged and still open in one that gates on
// released. The edge is specDependsOn, which waits for closed; buildDependsOn
// is TestBuildDependsOnWaitsForMain's.
func TestBlockedTaskIDsPerRepoDoneState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		doneState string
		state     string
		want      bool // want blocked
	}{
		{"merged", "merged", false},
		{"merged", "deployed_prod", false},
		{"deployed_prod", "merged", true},
		{"deployed_prod", "deployed_dev", true},
		{"deployed_prod", "deployed_prod", false},
		{"released", "merged", true},
		{"released", "deployed_dev", true},
		{"released", "released", false},
		// The two terminals are peers, not ordered (deliveryRanks): WL-REQ-83's
		// branches never meet, and there is no legal transition between them,
		// so treating either as short of the other would leave a task that
		// reached the wrong one blocking forever with nowhere to advance.
		{"released", "deployed_prod", false},
		{"deployed_prod", "released", false},
		// Abandoned is closed everywhere: cancelled work blocks nothing.
		{"released", "abandoned", false},
	}
	for _, tc := range cases {
		t.Run(tc.doneState+"/"+tc.state, func(t *testing.T) {
			s := openTaskStore(t)
			repo := "acme/" + tc.doneState
			mapRepo(t, s, "horndb", repo, tc.doneState)

			blocker := createTask(t, s, taskTestNow, defaultTaskInput())
			blocked := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdge(t, s, blocked.ID, blocker.ID, "specDependsOn"); err != nil {
				t.Fatalf("AddEdge blocks: %v", err)
			}
			landCommit(t, s, blocker.ID, repo, "sha-"+blocker.ID)
			walkTo(t, s, blocker.ID, tc.state)

			ids, err := s.BlockedTaskIDs(t.Context())
			if err != nil {
				t.Fatalf("BlockedTaskIDs: %v", err)
			}
			if ids[blocked.ID] != tc.want {
				t.Errorf("BlockedTaskIDs[%s] = %v, want %v (repo done_state %s, blocker %s)",
					blocked.ID, ids[blocked.ID], tc.want, tc.doneState, tc.state)
			}
			if got := isBlocked(t, s, blocked.ID); got != tc.want {
				t.Errorf("IsBlocked(%s) = %v, want %v (repo done_state %s, blocker %s)",
					blocked.ID, got, tc.want, tc.doneState, tc.state)
			}
		})
	}
}

// TestBlockedTaskIDsMultiRepoBlocker pins the multi-repo reading: a task whose
// work landed in two repos is closed only once it satisfies the strictest of
// them. Landing in a merged-gated repo does not release the release-gated one.
func TestBlockedTaskIDsMultiRepoBlocker(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/lib", "merged")
	mapRepo(t, s, "horndb", "acme/app", "released")

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "specDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, blocker.ID, "acme/lib", "sha-lib")
	landCommit(t, s, blocker.ID, "acme/app", "sha-app")

	walkTo(t, s, blocker.ID, "merged")
	if !isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: merged blocker with a release-gated repo must still block")
	}
	if err := transition(t, s, taskTestNow, blocker.ID, "merged", "released"); err != nil {
		t.Fatalf("release blocker: %v", err)
	}
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: released blocker must not block")
	}
}

// TestBlockedTaskIDsContainerBlocker pins the one state-fixed case (WL-REQ-90):
// a task with children has no commit of its own, cannot advance past merged,
// and is therefore closed at merged in every repo — including one whose
// mapping gates on released.
func TestBlockedTaskIDsContainerBlocker(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/app", "released")

	parent := createTask(t, s, taskTestNow, defaultTaskInput())
	child := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, child.ID, parent.ID, "childOf"); err != nil {
		t.Fatalf("AddEdge childOf: %v", err)
	}
	if err := addEdge(t, s, blocked.ID, parent.ID, "specDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, child.ID, "acme/app", "sha-child")

	// The child closing rolls the parent up to merged (WL-REQ-90).
	walkTo(t, s, child.ID, "released")
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: a container at merged must not block, whatever its repo gates on")
	}
}

// TestBlockedTaskIDsUnmappedRepoBlocker pins the fallback: a commit in a repo
// no project maps takes DefaultDoneState, so the blocker closes at merged
// rather than blocking forever on a done_state nobody configured.
func TestBlockedTaskIDsUnmappedRepoBlocker(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, blocker.ID, "acme/unmapped", "sha-unmapped")
	walkTo(t, s, blocker.ID, "merged")

	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: merged blocker in an unmapped repo must not block")
	}
}

// TestBlockedTaskIDsUnlandedCommitBlocker pins that taskClosed gates on the
// *landed* repo set, not on attribution: a task branch pushed to a
// release-gated repo writes a task_commits row even when that approach is
// abandoned and the work lands elsewhere. Gating on it would block the
// blocker's dependents forever, since ResolveDelivery walks the same
// task_commits ⋈ main_commits join and would never advance the task either.
func TestBlockedTaskIDsUnlandedCommitBlocker(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/app", "released")
	mapRepo(t, s, "horndb", "acme/lib", "merged")

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	pushBranchCommit(t, s, blocker.ID, "acme/app", "sha-abandoned")
	landCommit(t, s, blocker.ID, "acme/lib", "sha-landed")
	walkTo(t, s, blocker.ID, "merged")

	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: a branch push that never landed must not gate the blocker on that repo")
	}
}

// TestBlockedTaskIDsContainerWithOwnCommits pins WL-REQ-90's state-fixed case
// against the case the "a container has no commits" reading misses: AddEdge
// happily gives children to a task that already landed some. Such a parent is
// barred from every state past merged (containerForbiddenStates), so gating it
// on a release-based repo would block its dependents forever.
func TestBlockedTaskIDsContainerWithOwnCommits(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/app", "released")

	parent := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, parent.ID, "specDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, parent.ID, "acme/app", "sha-parent")
	walkTo(t, s, parent.ID, "merged")

	child := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, child.ID, parent.ID, "childOf"); err != nil {
		t.Fatalf("AddEdge childOf: %v", err)
	}
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: a container at merged must not block, even carrying its own commits")
	}
}

// TestBlockedTaskIDsDoneStateFlipAfterDelivery pins that raising a repo's
// done_state after a task delivered cannot strand that task's dependents.
// Discovery runs only at repo-add time (WL-RULE-112), so `lode project repo edit
// --done-state` on a repo that started cutting releases is the expected path,
// and a task already at deployed_prod has no legal transition left.
func TestBlockedTaskIDsDoneStateFlipAfterDelivery(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "horndb", "acme/app", "deployed_prod")

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "specDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, blocker.ID, "acme/app", "sha-app")
	walkTo(t, s, blocker.ID, "deployed_prod")
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: a blocker at its repo's done_state must not block")
	}

	if err := s.SetRepoDoneState(t.Context(), "acme/app", "released"); err != nil {
		t.Fatalf("SetRepoDoneState: %v", err)
	}
	if isBlocked(t, s, blocked.ID) {
		t.Fatalf("IsBlocked: raising done_state must not strand an already-delivered blocker " +
			"(deployed_prod -> released is not a legal transition)")
	}
}

// TestOpenBlockersPerRepoDoneState covers the three other queries taskClosed
// is rendered into — each with a different set of enclosing aliases, so an
// alias collision or a mis-parenthesised predicate shows up here rather than
// only in IsBlocked. The blocker's repo belongs to a *second* project, which
// is what the deliberately project-unscoped repo join has to tolerate:
// dependency edges are not project-scoped.
func TestOpenBlockersPerRepoDoneState(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mapRepo(t, s, "otherproj", "acme/app", "released")

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	blocked := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, blocked.ID, blocker.ID, "specDependsOn"); err != nil {
		t.Fatalf("AddEdge blocks: %v", err)
	}
	landCommit(t, s, blocker.ID, "acme/app", "sha-app")
	walkTo(t, s, blocker.ID, "merged")

	// brief.go: openBlockers.
	got, err := s.openBlockers(t.Context(), blocked.ID)
	if err != nil {
		t.Fatalf("openBlockers: %v", err)
	}
	if len(got) != 1 || got[0].ID != blocker.ID {
		t.Fatalf("openBlockers = %+v, want [%s] (merged, repo gates on released)", got, blocker.ID)
	}

	// project_work.go: attachOpenBlockers.
	facts := map[string]*ProjectWorkFact{blocked.ID: {}}
	if err := s.attachOpenBlockers(t.Context(), "horndb", facts); err != nil {
		t.Fatalf("attachOpenBlockers: %v", err)
	}
	if n := len(facts[blocked.ID].OpenBlockers); n != 1 {
		t.Fatalf("attachOpenBlockers left %d open blockers, want 1", n)
	}

	// ranking.go: readyCandidates, which renders blockedCondition into a
	// different query again.
	ready, err := s.readyCandidates(t.Context(), "horndb", "")
	if err != nil {
		t.Fatalf("readyCandidates: %v", err)
	}
	for _, cand := range ready {
		if cand.ID == blocked.ID {
			t.Fatalf("readyCandidates offered %s, which an undelivered blocker still blocks", blocked.ID)
		}
	}

	// Releasing the blocker clears it from all three.
	if err := transition(t, s, taskTestNow, blocker.ID, "merged", "released"); err != nil {
		t.Fatalf("release blocker: %v", err)
	}
	got, err = s.openBlockers(t.Context(), blocked.ID)
	if err != nil {
		t.Fatalf("openBlockers after release: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("openBlockers after release = %+v, want none", got)
	}
	ready, err = s.readyCandidates(t.Context(), "horndb", "")
	if err != nil {
		t.Fatalf("readyCandidates after release: %v", err)
	}
	if !slices.ContainsFunc(ready, func(c model.Task) bool { return c.ID == blocked.ID }) {
		t.Fatalf("readyCandidates after release omitted %s", blocked.ID)
	}
}

// TestSpecDependsOnWaitsForClosed pins specSatisfied (WL-REQ-1901): a design
// prerequisite that merged in a repo gating on deployed_prod still blocks, and
// one that completed does not.
func TestSpecDependsOnWaitsForClosed(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]bool{"merged": true, "completed": false} {
		t.Run(state, func(t *testing.T) {
			s := openTaskStore(t)
			mapRepo(t, s, "horndb", "acme/app", "deployed_prod")
			in := defaultTaskInput()
			if state == "completed" {
				in.Kind = "design" // a design task closes when its document is submitted
			}
			blocker := createTask(t, s, taskTestNow, in)
			blocked := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdge(t, s, blocked.ID, blocker.ID, "specDependsOn"); err != nil {
				t.Fatalf("AddEdge: %v", err)
			}
			if state == "merged" {
				landCommit(t, s, blocker.ID, "acme/app", "sha-app")
			}
			walkTo(t, s, blocker.ID, state)
			if got := isBlocked(t, s, blocked.ID); got != want {
				t.Errorf("IsBlocked = %v, want %v with the prerequisite %s", got, want, state)
			}
		})
	}
}

// TestBuildDependsOnWaitsForMain pins buildSatisfied (WL-REQ-1901): a build
// prerequisite stops blocking once it merged and every commit attributed to it
// is on main, whatever its repo's done_state still waits for. A dependsOn row
// stored before the two kinds reads the same way.
func TestBuildDependsOnWaitsForMain(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"buildDependsOn", "dependsOn"} {
		for _, tc := range []struct {
			name, state string
			unlanded    bool
			want        bool
		}{
			{"in review", "in_review", false, true},
			{"merged, all on main", "merged", false, false},
			{"merged, one commit not on main", "merged", true, true},
			{"closed, one commit not on main", "deployed_prod", true, false},
		} {
			t.Run(typ+"/"+tc.name, func(t *testing.T) {
				s := openTaskStore(t)
				mapRepo(t, s, "horndb", "acme/app", "deployed_prod")
				blocker := createTask(t, s, taskTestNow, defaultTaskInput())
				blocked := createTask(t, s, taskTestNow, defaultTaskInput())
				insertEdgeRaw(t, s, blocked.ID, blocker.ID, typ)
				landCommit(t, s, blocker.ID, "acme/app", "sha-landed")
				if tc.unlanded {
					pushBranchCommit(t, s, blocker.ID, "acme/app", "sha-unlanded")
				}
				walkTo(t, s, blocker.ID, tc.state)
				if got := isBlocked(t, s, blocked.ID); got != tc.want {
					t.Errorf("IsBlocked = %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// TestDependencyReadersAgree holds every blocked reader to one answer on one
// fixture (WL-REQ-1901): a dependent per edge kind, plus one joined to the same
// prerequisite by both, against a prerequisite that merged in a deployed_prod
// repo. That satisfies the build edges and not the spec ones. Before the merge
// every edge blocks.
func TestDependencyReadersAgree(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	mapRepo(t, s, "horndb", "acme/app", "deployed_prod")

	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	spec := createTask(t, s, taskTestNow, defaultTaskInput())
	build := createTask(t, s, taskTestNow, defaultTaskInput())
	legacy := createTask(t, s, taskTestNow, defaultTaskInput())
	both := createTask(t, s, taskTestNow, defaultTaskInput())
	insertEdgeRaw(t, s, spec.ID, blocker.ID, "specDependsOn")
	insertEdgeRaw(t, s, build.ID, blocker.ID, "buildDependsOn")
	insertEdgeRaw(t, s, legacy.ID, blocker.ID, "dependsOn")
	insertEdgeRaw(t, s, both.ID, blocker.ID, "specDependsOn")
	insertEdgeRaw(t, s, both.ID, blocker.ID, "buildDependsOn")
	landCommit(t, s, blocker.ID, "acme/app", "sha-app")

	// want is each dependent's unsatisfied edges: the brief and the tree list
	// every one with its kind, and the other readers see one blocker.
	check := func(when string, want map[string][]string) {
		t.Helper()
		blocked, err := s.BlockedTaskIDs(ctx)
		if err != nil {
			t.Fatalf("BlockedTaskIDs %s: %v", when, err)
		}
		facts, err := s.ListProjectWorkFacts(ctx, "horndb")
		if err != nil {
			t.Fatalf("ListProjectWorkFacts %s: %v", when, err)
		}
		perFact := map[string]int{}
		for _, f := range facts {
			perFact[f.Task.ID] = len(f.OpenBlockers)
		}
		ready, err := s.readyCandidates(ctx, "horndb", "")
		if err != nil {
			t.Fatalf("readyCandidates %s: %v", when, err)
		}
		forest, err := s.BlockerForest(ctx, "horndb")
		if err != nil {
			t.Fatalf("BlockerForest %s: %v", when, err)
		}
		for id, kinds := range want {
			wantBlocked := len(kinds) > 0
			n := min(len(kinds), 1)
			if got := isBlocked(t, s, id); got != wantBlocked {
				t.Errorf("%s: IsBlocked(%s) = %v, want %v", when, id, got, wantBlocked)
			}
			if blocked[id] != wantBlocked {
				t.Errorf("%s: BlockedTaskIDs[%s] = %v, want %v", when, id, blocked[id], wantBlocked)
			}
			open, err := s.openBlockers(ctx, id)
			if err != nil {
				t.Fatalf("openBlockers(%s) %s: %v", id, when, err)
			}
			var got []string
			for _, b := range open {
				got = append(got, b.Kind)
			}
			if !slices.Equal(got, kinds) {
				t.Errorf("%s: openBlockers(%s) = %+v, want kinds %v", when, id, open, kinds)
			}
			tree, err := s.BlockerTree(ctx, id)
			if err != nil {
				t.Fatalf("BlockerTree(%s) %s: %v", id, when, err)
			}
			got = nil
			for _, b := range tree.Blockers {
				got = append(got, b.Kind)
			}
			if !slices.Equal(got, kinds) {
				t.Errorf("%s: BlockerTree(%s) = %+v, want kinds %v", when, id, tree.Blockers, kinds)
			}
			if perFact[id] != n {
				t.Errorf("%s: ListProjectWorkFacts gives %s %d open blockers, want %d", when, id, perFact[id], n)
			}
			if got := slices.ContainsFunc(ready, func(c model.Task) bool { return c.ID == id }); got == wantBlocked {
				t.Errorf("%s: readyCandidates offers %s = %v, want %v", when, id, got, !wantBlocked)
			}
			if got := slices.ContainsFunc(forest, func(b model.BlockerTree) bool { return b.Root == id }); got != wantBlocked {
				t.Errorf("%s: BlockerForest roots %s = %v, want %v", when, id, got, wantBlocked)
			}
		}
		// Fan-out counts open dependents over every kind, each once, whether
		// or not the edge is satisfied (WL-REQ-100).
		fan, err := s.BlockingFanOut(ctx)
		if err != nil {
			t.Fatalf("BlockingFanOut %s: %v", when, err)
		}
		if fan[blocker.ID] != len(want) {
			t.Errorf("%s: BlockingFanOut[%s] = %d, want %d", when, blocker.ID, fan[blocker.ID], len(want))
		}
	}

	const buildKind, specKind = "buildDependsOn", "specDependsOn"
	check("prerequisite ready", map[string][]string{
		spec.ID: {specKind}, build.ID: {buildKind}, legacy.ID: {buildKind}, both.ID: {buildKind, specKind}})
	walkTo(t, s, blocker.ID, "merged")
	check("prerequisite merged", map[string][]string{
		spec.ID: {specKind}, build.ID: nil, legacy.ID: nil, both.ID: {specKind}})
	for _, st := range []string{"deployed_dev", "deployed_prod"} {
		from := map[string]string{"deployed_dev": "merged", "deployed_prod": "deployed_dev"}[st]
		if err := transition(t, s, taskTestNow, blocker.ID, from, st); err != nil {
			t.Fatalf("transition to %s: %v", st, err)
		}
	}
	check("prerequisite deployed_prod", map[string][]string{
		spec.ID: nil, build.ID: nil, legacy.ID: nil, both.ID: nil})
}

// TestDeploySatisfied walks the Deploy order table of WL-REQ-1901. The
// dependent merges into acme/app unless repo says otherwise, and the
// prerequisite lands sha-b in each of its repos. A deploy reads "repo env", or
// "repo env old" for one that covers only the commit before sha-b, or
// "repo env flux-old" for one whose Flux signal does.
func TestDeploySatisfied(t *testing.T) {
	t.Parallel()
	const app, infra = "acme/app", "acme/infra"
	for _, tc := range []struct {
		name    string
		repo    string // default app
		state   string // default merged
		landed  []string
		prs     []string // "repo state", merged as sha-b; "repo merged unlanded" or "repo merged reopened" as a commit not on main
		pushed  []string // repos with a branch push that never landed
		deploys []string
		want    bool
	}{
		{name: "same repo, in review", state: "in_review", landed: []string{app}, want: false},
		{name: "same repo, merged", landed: []string{app}, deploys: []string{app + " dev old"}, want: true},
		{name: "other repo, not deployed", landed: []string{infra}, deploys: []string{app + " dev", infra + " dev old"}, want: false},
		{name: "other repo, deployed to dev", landed: []string{infra}, deploys: []string{app + " dev", app + " prod", infra + " dev", infra + " prod old"}, want: true},
		{name: "other repo, Flux not confirmed", landed: []string{infra}, deploys: []string{app + " dev", infra + " dev flux-old"}, want: false},
		{name: "other repo has only prod, not deployed", landed: []string{infra}, deploys: []string{app + " dev", infra + " prod old"}, want: false},
		{name: "other repo has only prod, deployed", landed: []string{infra}, deploys: []string{app + " dev", infra + " prod"}, want: true},
		{name: "dependent has only prod, other on dev", landed: []string{infra}, deploys: []string{app + " prod", infra + " dev", infra + " prod old"}, want: false},
		{name: "dependent deploys nowhere, other on dev only", landed: []string{infra}, deploys: []string{infra + " dev", infra + " prod old"}, want: false},
		{name: "dependent deploys nowhere, other on all", landed: []string{infra}, deploys: []string{infra + " dev", infra + " prod"}, want: true},
		{name: "dependent's repo unknown", repo: "NULL", landed: []string{app}, deploys: []string{app + " dev old"}, want: false},
		{name: "other repo deploys nowhere", landed: []string{infra}, deploys: []string{app + " dev"}, want: true},
		{name: "landed in both, other not deployed", landed: []string{app, infra}, deploys: []string{app + " dev", infra + " dev old"}, want: false},
		{name: "merged, no landed commit", want: false},
		{name: "landed in one repo, open in the other", landed: []string{app}, prs: []string{app + " merged", infra + " open"}, want: false},
		{name: "landed in one repo, closed in the other", landed: []string{app}, prs: []string{app + " merged", infra + " closed"}, want: true},
		{name: "landed in one repo, merge not on main in the other", landed: []string{app}, prs: []string{app + " merged", infra + " merged unlanded"}, want: false},
		{name: "second pull request in the repo not on main", landed: []string{infra}, prs: []string{infra + " merged", infra + " merged unlanded"}, deploys: []string{app + " dev", infra + " dev"}, want: false},
		{name: "old pull request voided by a reopen", landed: []string{app}, prs: []string{app + " merged", infra + " merged reopened"}, want: true},
		{name: "unlanded branch push in the other", landed: []string{app}, pushed: []string{infra}, deploys: []string{app + " dev", infra + " dev old"}, want: true},
		{name: "landed in both, other deployed", landed: []string{app, infra}, prs: []string{app + " merged", infra + " merged"}, deploys: []string{app + " dev", infra + " dev"}, want: true},
		{name: "completed", state: "completed", landed: []string{infra}, deploys: []string{infra + " dev old"}, want: true},
		{name: "abandoned", state: "abandoned", landed: []string{infra}, deploys: []string{infra + " dev old"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			in := defaultTaskInput()
			if tc.state == "completed" {
				in.Kind = "design"
			}
			b := createTask(t, s, taskTestNow, in)
			ids := map[string]int64{}
			err := s.Tx(t.Context(), func(tx *sql.Tx) error {
				for _, sha := range []string{"sha-old", "sha-b"} {
					for _, repo := range []string{app, infra} {
						id, err := AppendMainCommit(tx, repo, sha, taskTestNow)
						if err != nil {
							return err
						}
						ids[repo+sha] = id
					}
				}
				for _, repo := range tc.landed {
					if err := InsertTaskCommit(tx, TaskCommit{TaskID: b.ID, Repo: repo, SHA: "sha-b", Source: "pr", SeenAt: taskTestNow}); err != nil {
						return err
					}
				}
				for i, p := range tc.prs {
					f := append(strings.Fields(p), "")
					sha := "sha-b"
					if f[2] != "" {
						sha = "sha-pr"
					}
					if _, _, err := UpsertPR(tx, PullRequest{Repo: f[0], Number: int64(i + 1), State: f[1], HeadRef: b.ID + "-x", HeadSHA: "sha-head", MergeSHA: &sha}, ""); err != nil {
						return err
					}
					if f[1] == "merged" && f[2] != "reopened" {
						if err := InsertTaskCommit(tx, TaskCommit{TaskID: b.ID, Repo: f[0], SHA: sha, Source: "pr", SeenAt: taskTestNow}); err != nil {
							return err
						}
						// A squash merge: the head commit never lands.
						if err := InsertTaskCommit(tx, TaskCommit{TaskID: b.ID, Repo: f[0], SHA: "sha-head", Source: "pr", SeenAt: taskTestNow}); err != nil {
							return err
						}
					}
				}
				for _, repo := range tc.pushed {
					if err := InsertTaskCommit(tx, TaskCommit{TaskID: b.ID, Repo: repo, SHA: "sha-wip", Source: "branch_push", SeenAt: taskTestNow}); err != nil {
						return err
					}
				}
				for _, d := range tc.deploys {
					f := append(strings.Fields(d), "")
					sha := "sha-b"
					if f[2] == "old" {
						sha = "sha-old"
					}
					if err := BumpEnvDeployGH(tx, taskTestNow, f[0], f[1], ids[f[0]+sha]); err != nil {
						return err
					}
					if f[2] == "flux-old" {
						if _, err := BumpEnvDeployFlux(tx, taskTestNow, f[0], f[1], ids[f[0]+"sha-old"]); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			walkTo(t, s, b.ID, cmp.Or(tc.state, "merged"))
			repo := cmp.Or(tc.repo, "'"+app+"'")
			var got bool
			if err := s.db.QueryRow(`SELECT `+deploySatisfied("b", repo)+` FROM tasks b WHERE b.id = $1`, b.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("deploySatisfied = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDeploySatisfiedChildren covers a prerequisite with children: every live
// descendant has to satisfy the edge (WL-REQ-1901). The dependent merges into
// acme/app, and a child's work lands in acme/infra, deployed up to sha-old.
func TestDeploySatisfiedChildren(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	mk := func(parent, state, sha string) *model.Task {
		t.Helper()
		in := defaultTaskInput()
		if state == "completed" {
			in.Kind = "design"
		}
		task := createTask(t, s, taskTestNow, in)
		if parent != "" {
			if err := addEdge(t, s, task.ID, parent, "childOf"); err != nil {
				t.Fatal(err)
			}
		}
		if sha != "" {
			if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
				return InsertTaskCommit(tx, TaskCommit{TaskID: task.ID, Repo: "acme/infra", SHA: sha, Source: "marker", SeenAt: taskTestNow})
			}); err != nil {
				t.Fatal(err)
			}
		}
		walkTo(t, s, task.ID, state)
		return task
	}
	var newID int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		oldID, err := AppendMainCommit(tx, "acme/infra", "sha-old", taskTestNow)
		if err != nil {
			return err
		}
		if newID, err = AppendMainCommit(tx, "acme/infra", "sha-new", taskTestNow); err != nil {
			return err
		}
		appID, err := AppendMainCommit(tx, "acme/app", "sha-app", taskTestNow)
		if err != nil {
			return err
		}
		if err := BumpEnvDeployGH(tx, taskTestNow, "acme/app", "dev", appID); err != nil {
			return err
		}
		return BumpEnvDeployGH(tx, taskTestNow, "acme/infra", "dev", oldID)
	}); err != nil {
		t.Fatal(err)
	}
	check := func(when, id, state string, want bool) {
		t.Helper()
		var gotState string
		var got bool
		if err := s.db.QueryRow(`SELECT b.state, `+deploySatisfied("b", "'acme/app'")+` FROM tasks b WHERE b.id = $1`, id).Scan(&gotState, &got); err != nil {
			t.Fatal(err)
		}
		if gotState != state || got != want {
			t.Errorf("%s: state %s, deploySatisfied %v; want %s, %v", when, gotState, got, state, want)
		}
	}

	parent := mk("", "ready", "")
	mk(parent.ID, "merged", "sha-old")
	mk(parent.ID, "completed", "")
	mk(parent.ID, "abandoned", "sha-new")
	check("children deployed, completed and abandoned", parent.ID, "merged", true)
	mk(parent.ID, "merged", "sha-new")
	check("one child undeployed", parent.ID, "merged", false)

	top := mk("", "ready", "")
	mid := mk(top.ID, "ready", "")
	mk(mid.ID, "merged", "sha-new")
	check("grandchild undeployed", top.ID, "merged", false)
	// Set directly: the roll-up would move a completed task with a merged child.
	setState := func(id, state string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE tasks SET state = $2 WHERE id = $1`, id, state); err != nil {
			t.Fatal(err)
		}
	}
	setState(mid.ID, "completed")
	check("undeployed grandchild under a completed child", top.ID, "merged", true)
	setState(mid.ID, "merged")
	setState(top.ID, "completed")
	check("completed parent, undeployed grandchild", top.ID, "completed", true)
	setState(top.ID, "merged")

	dead := mk("", "ready", "")
	mk(dead.ID, "merged", "sha-old")
	gone := mk(dead.ID, "merged", "sha-new")
	if _, err := s.db.Exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, gone.ID); err != nil {
		t.Fatal(err)
	}
	check("undeployed child deleted", dead.ID, "merged", true)

	open := mk("", "ready", "")
	mk(open.ID, "merged", "sha-old")
	mk(open.ID, "in_progress", "")
	check("one child in progress", open.ID, "in_progress", false)

	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		return BumpEnvDeployGH(tx, taskTestNow, "acme/infra", "dev", newID)
	}); err != nil {
		t.Fatal(err)
	}
	check("every child deployed", parent.ID, "merged", true)
	check("grandchild deployed", top.ID, "merged", true)

	// A repo that closes tasks later than merged keeps the parent from rolling
	// up, but the children alone decide the edge.
	if _, err := s.db.Exec(`INSERT INTO project_repos (project_id, repo, done_state) VALUES ($1, 'acme/infra', 'released')`, parent.Project); err != nil {
		t.Fatal(err)
	}
	late := mk("", "ready", "")
	mk(late.ID, "merged", "sha-new")
	check("child deployed, not released", late.ID, "in_progress", true)
}
