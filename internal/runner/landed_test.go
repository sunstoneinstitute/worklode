package runner_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// land squashes what a branch has onto the default branch, as GitHub does.
func (o *origin) land(sha string) string {
	o.t.Helper()
	dir := o.t.TempDir()
	sh(o.t, "", "clone", "--quiet", o.url, dir)
	sh(o.t, dir, "fetch", "--quiet", o.bare, sha)
	sh(o.t, dir, "merge", "--quiet", "--squash", "FETCH_HEAD")
	sh(o.t, dir, "commit", "--quiet", "-m", "Do it (#7)")
	sh(o.t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	return sh(o.t, dir, "rev-parse", "HEAD")
}

// TestDropLanded deletes a copy only when all that any commit of it did to a
// file has landed.
func TestDropLanded(t *testing.T) {
	const name = runner.SavedPrefix + task
	// Each case works in an agent's workspace, and calls copy where the runner
	// makes its copy. What the branch has in the end lands.
	for what, tc := range map[string]struct {
		work  func(t *testing.T, o *origin, ws string, copy func())
		after func(o *origin)
		stays bool
		fresh bool // another machine sees to it, which has only GitHub
	}{
		"all of it was published": {work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			write(t, ws, "a.txt", "2\n")
			commit(t, ws, "Mend a")
			copy()
		}},
		"what was not committed was later": {work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			write(t, ws, "b.txt", "loose\n")
			copy()
			commit(t, ws, "Add b")
			write(t, ws, "b.txt", "changed\n")
			commit(t, ws, "Mend b")
		}},
		"a file was never committed": {stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			write(t, ws, "notes.txt", "loose\n")
			copy()
			if err := os.Remove(filepath.Join(ws, "notes.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		"an earlier version of a file was not": {stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "half\n")
			copy()
			write(t, ws, "a.txt", "whole\n")
			commit(t, ws, "Add a")
		}},
		"a file was gone in it": {stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			sh(t, ws, "rm", "--quiet", "README.md")
			copy()
			sh(t, ws, "reset", "--quiet", "--hard")
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
		}},
		"a mode was another one": {stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			sh(t, ws, "update-index", "--chmod=+x", "README.md")
			sh(t, ws, "commit", "--quiet", "-m", "Make it run")
			copy()
			sh(t, ws, "update-index", "--chmod=-x", "README.md")
			write(t, ws, "a.txt", "1\n")
			sh(t, ws, "add", "a.txt")
			sh(t, ws, "commit", "--quiet", "--amend", "-m", "Add a")
		}},
		"a commit was given up": {stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "tried.txt", "1\n")
			gone := commit(t, ws, "Try it")
			sh(t, ws, "reset", "--quiet", "--hard", "HEAD~1")
			sh(t, ws, "update-ref", runner.OtherRefs+"1", gone)
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			copy()
		}},
		"it was rebased since": {work: func(t *testing.T, o *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			copy()
			o.push("main", map[string]string{"theirs.txt": "1\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
		}},
		"the default branch was merged into it": {work: func(t *testing.T, o *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			o.push("main", map[string]string{"theirs.txt": "1\n", "code/a.go": "package b\n"})
			sh(t, ws, "pull", "--quiet", "--no-rebase", "--no-edit", o.url, "main")
			copy()
		}},
		"the default branch has moved on": {work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			copy()
			commit(t, ws, "Add a")
		}, after: func(o *origin) { o.push("main", map[string]string{"a.txt": "theirs now\n"}) }},
		"only the merge is known": {fresh: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			copy()
			commit(t, ws, "Add a")
		}},
		"only the merge is known, and there is more": {fresh: true, stays: true, work: func(t *testing.T, _ *origin, ws string, copy func()) {
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Add a")
			copy()
			write(t, ws, "a.txt", "2\n")
			commit(t, ws, "Mend a")
		}},
	} {
		t.Run(what, func(t *testing.T) {
			o := newOrigin(t)
			// Another task's copies are none of this one's.
			o.copies(runner.SavedPrefix+task+"-too", runner.SavedPrefix+"WL-70-other")
			ws, base := o.workspace(o.repo)
			tc.work(t, o, ws, func() {
				save(t, o.repo, export(t, ws, base))
				if got, err := o.repo.PushSaved(t.Context(), task); err != nil || got != name {
					t.Fatalf("the copy went to %q, %v", got, err)
				}
			})
			head := save(t, o.repo, export(t, ws, base)).SHA
			merge := o.land(head)
			if tc.after != nil {
				tc.after(o)
			}
			repo, dir := o.repo, o.bare
			if tc.fresh {
				dir = o.bareDir(t)
				repo = o.open(dir)
			}
			if _, _, err := repo.DropLanded(t.Context(), task, head, strings.Repeat("ab", 20)); err == nil {
				t.Error("it did not mind that the merge is not on the default branch")
			}
			if got, err := repo.SavedCopies(t.Context()); err != nil || len(got) != 3 {
				t.Fatalf("GitHub has the copies %q, %v", got, err)
			}
			for range 2 { // a kill may have come after the first time
				dropped, left, err := repo.DropLanded(t.Context(), task, head, merge)
				if err != nil {
					t.Fatal(err)
				}
				there := sh(t, o.url, "for-each-ref", "refs/heads/"+name) != ""
				if there != tc.stays || slices.Contains(left, name) != tc.stays || tc.stays && len(dropped) > 0 {
					t.Errorf("deleted %q, left %q, and it is there: %t", dropped, left, there)
				}
			}
			if got, err := repo.SavedCopies(t.Context()); err != nil || !slices.Contains(got, runner.SavedPrefix+"WL-70-other") || !slices.Contains(got, runner.SavedPrefix+task+"-too") {
				t.Errorf("GitHub has the copies %q, %v", got, err)
			}
			if refs := sh(t, "", "--git-dir", dir, "for-each-ref", "refs/worklode/incoming"); refs != "" {
				t.Errorf("it left %s", refs)
			}
		})
	}
}

// TestLandedTaskKeepsNoCopy lands a task whose earlier attempts left a copy, and
// names what is left of it only when that is more than what landed.
func TestLandedTaskKeepsNoCopy(t *testing.T) {
	name := runner.SavedPrefix + runnertest.Branch("WL-1")
	for what, more := range map[string]bool{"all of it landed": false, "some of it did not": true} {
		t.Run(what, func(t *testing.T) {
			night := func(at int) *night {
				n := one(t, nil, func(spec runner.Spec) runnertest.Script {
					s := good(spec)
					s.Last = func(dir string) {
						runnertest.Write(dir, "early.txt", "early, and changed")
						runnertest.CommitAll(dir, "Do "+spec.Task)
					}
					return s
				})
				n.remote.PushAs(name, runnertest.Commit{Msg: "Begin", Files: map[string]string{"first.txt": "1"}})
				if more {
					n.remote.PushAs(name, runnertest.Commit{Msg: "Uncommitted work", Files: map[string]string{"early.txt": "early"}})
				}
				if at > 0 {
					n.calls.Fault = func(k int, _ string) runnertest.Fault {
						if k == at {
							return runnertest.Kill
						}
						return runnertest.None
					}
				}
				n.play()
				return n
			}
			whole := night(0)
			calls := whole.calls.Names()
			for at := 0; at <= len(calls); at++ {
				if at > 0 && at < slices.Index(calls, "repo.DropLanded")-5 {
					continue
				}
				n := night(at)
				a := n.attempt("WL-1")
				there := n.remote.Head(name) != ""
				if a.State != model.AttemptLanded || there != more || strings.Contains(a.SavedAt, name) != more || strings.Contains(a.Note, "did not land is in "+name) != more {
					t.Fatalf("killed at call %d, the copy is there: %t, the server names %q and says %q\n%s", at, there, a.SavedAt, a.Note, n.story())
				}
				if err := n.clean(); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// TestCopyThatCannotBeLookedAt lands the task all the same.
func TestCopyThatCannotBeLookedAt(t *testing.T) {
	n := one(t, nil, good)
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.DropLanded" || name == "repo.SavedCopies" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || n.calls.Count("repo.DropLanded") != 3 || n.calls.Count("repo.SavedCopies") > 3 {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestCopiesOfTasksAPersonLanded are looked at once for each start.
func TestCopiesOfTasksAPersonLanded(t *testing.T) {
	n := one(t, nil, good)
	saved := func(task, text string) string { // a copy, and a pull request with a.txt in it
		branch := runnertest.Branch(task)
		n.remote.PushAs(runner.SavedPrefix+branch, runnertest.Commit{Msg: "Begin", Files: map[string]string{task: text}})
		n.remote.PushAs(branch, runnertest.Commit{Msg: "Do it", Files: map[string]string{task: "done"}})
		if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do it", ""); err != nil {
			t.Fatal(err)
		}
		return runner.SavedPrefix + branch
	}
	all, more, open := saved("WL-11", "done"), saved("WL-12", "half"), saved("WL-13", "done")
	n.hub.MergeAs(1)
	n.hub.MergeAs(2)
	_ = n.clock.Sleep(t.Context(), 2*time.Hour)
	never := runner.SavedPrefix + runnertest.Branch("WL-14")
	n.remote.PushAs(never, runnertest.Commit{Msg: "Begin", Files: map[string]string{"x": "x"}})
	reg := prometheus.NewRegistry()
	n.cfg.Metrics = runner.NewMetrics(reg)
	n.play()
	if got := counted(t, reg); got["saved_copies_total deleted"] != 1 || got["saved_copies_total kept"] != 1 {
		t.Errorf("it counts %v", got)
	}
	for name, want := range map[string]bool{all: false, more: true, open: true, never: true} {
		if there := n.remote.Head(name) != ""; there != want {
			t.Errorf("%s is there: %t", name, there)
		}
	}
	if n.calls.Count("repo.SavedCopies") != 1 || n.calls.Count("repo.DropLanded") != 3 || !n.said(more+" stays: it holds work that did not land") {
		t.Errorf("asked %d times, looked %d times\n%s", n.calls.Count("repo.SavedCopies"), n.calls.Count("repo.DropLanded"), n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}
