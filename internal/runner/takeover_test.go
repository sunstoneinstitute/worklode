package runner_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// copies puts work of a task on GitHub under each of names, each on its own
// commit of the default branch, as attempts that did not know each other do.
func (o *origin) copies(names ...string) {
	o.t.Helper()
	for _, name := range names {
		dir := o.t.TempDir()
		sh(o.t, "", "clone", "--quiet", o.url, dir)
		write(o.t, dir, "work.txt", name+"\n")
		commit(o.t, dir, "Work of "+name)
		sh(o.t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+name)
	}
}

// next is what the next agent finds in work.txt.
func (o *origin) next(r *runner.GitRepo) string {
	o.t.Helper()
	ws, _ := o.workspace(r)
	b, _ := os.ReadFile(filepath.Join(ws, "work.txt"))
	return strings.TrimSpace(string(b))
}

// TestNextMachineTakesTheRightCopy goes on from the copy the server names, and
// from the newest one when it names none.
func TestNextMachineTakesTheRightCopy(t *testing.T) {
	const first, second, third = runner.SavedPrefix + task, runner.SavedPrefix + task + "-2", runner.SavedPrefix + task + "-10"
	o := newOrigin(t)
	o.copies(first, second, third, runner.SavedPrefix+task+"-11-more", runner.SavedPrefix+task+"-x")
	for named, want := range map[string]string{first: first, second: second, third: third, "": third, runner.SavedPrefix + task + "-3": ""} {
		r := o.open(o.bareDir(t))
		r.SetCopy(task, named, "")
		if got := o.next(r); got != want {
			t.Errorf("the server names %q, and the next agent goes on from %q", named, got)
		}
	}
	// A copy that does not hold what is on the task's branch is behind it.
	o.copies(task)
	for _, named := range []string{"", second} {
		r := o.open(o.bareDir(t))
		r.SetCopy(task, named, "")
		if got := o.next(r); got != task {
			t.Errorf("with a branch and %q named, the next agent goes on from %q", named, got)
		}
	}
}

// TestRejectedWorkStaysAway begins the task anew after a person has deleted
// its branch, while copies of the same work are still on GitHub.
func TestRejectedWorkStaysAway(t *testing.T) {
	o := newOrigin(t)
	dir := o.bareDir(t)
	r := o.open(dir)
	ws, base := o.workspace(r)
	write(t, ws, "work.txt", "rejected\n")
	commit(t, ws, "Work")
	save(t, r, export(t, ws, base))
	if _, err := r.Push(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "loose.txt", "x\n")
	save(t, r, export(t, ws, base))
	name, err := r.PushSaved(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	sh(t, "", "--git-dir", o.url, "update-ref", "-d", "refs/heads/"+task)
	rejected := sh(t, "", "--git-dir", o.url, "rev-parse", "refs/heads/"+name)

	begin := func(why, want string) *runner.GitRepo {
		t.Helper()
		r := o.open(dir)
		if err := r.Begin(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		if got := o.next(r); got != want {
			t.Errorf("%s the next agent goes on from %q, want %q", why, got, want)
		}
		return r
	}
	begin("after the branch was deleted", "")
	r = begin("one attempt later", "") // which has saved nothing

	// New work gets a place of its own, and is not taken for rejected.
	ws, base = o.workspace(r)
	write(t, ws, "work.txt", "better\n")
	commit(t, ws, "Work again")
	save(t, r, export(t, ws, base))
	if again, err := r.PushSaved(t.Context(), task); err != nil || again == name {
		t.Errorf("the new work is kept as %q, %v", again, err)
	}
	if got := sh(t, "", "--git-dir", o.url, "rev-parse", "refs/heads/"+name); got != rejected {
		t.Error("the rejected copy was changed")
	}
	begin("after new work", "better")
}

// TestThrownAwayOnAnotherMachine has only the server's word that the branch was
// there once.
func TestThrownAwayOnAnotherMachine(t *testing.T) {
	const old, later = runner.SavedPrefix + task, runner.SavedPrefix + task + "-2"
	o := newOrigin(t)
	o.copies(old, later)
	tip := func(name string) string { return sh(t, "", "--git-dir", o.url, "rev-parse", "refs/heads/"+name) }
	for _, tc := range []struct{ why, named, pushed, want string }{
		{"no copy is named", "", tip(old), ""},
		{"the named copy goes on from it", old, tip(old), ""},
		{"the named copy was made after it", later, tip(old), later},
		{"nobody has the commit any more", later, strings.Repeat("ab", 20), later},
	} {
		r := o.open(o.bareDir(t))
		r.SetCopy(task, tc.named, tc.pushed)
		if got := o.next(r); got != tc.want {
			t.Errorf("%s: the next agent goes on from %q, want %q", tc.why, got, tc.want)
		}
	}
}

// TestOnlyTheBranchIsTheChange has a second machine go on from a copy that
// holds loose files and a commit beside the branch.
func TestOnlyTheBranchIsTheChange(t *testing.T) {
	for name, loose := range map[string]bool{"with loose files": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			o := newOrigin(t)
			ws, base := o.workspace(o.repo)
			write(t, ws, "b.txt", "b\n")
			head := commit(t, ws, "Add b")
			write(t, ws, "given-up.txt", "x\n")
			commit(t, ws, "Try this")
			sh(t, ws, "update-ref", runner.OtherRefs+"stash", "HEAD")
			sh(t, ws, "reset", "--quiet", "--hard", head)
			status := ""
			if loose {
				write(t, ws, "loose.txt", "x\n")
				status = "?? loose.txt"
			}
			first := save(t, o.repo, export(t, ws, base))
			kept, err := o.repo.PushSaved(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}

			r := o.open(o.bareDir(t))
			next, _ := o.workspace(r)
			if got := sh(t, next, "rev-parse", "HEAD"); got != first.SHA {
				t.Errorf("the next agent starts from %s, and %s was the branch", got, first.SHA)
			}
			if got := sh(t, next, "status", "--porcelain"); got != status {
				t.Errorf("its files: %q", got)
			}
			write(t, next, "c.txt", "c\n")
			sh(t, next, "add", "c.txt")
			sh(t, next, "commit", "--quiet", "-m", "Add c")
			if s := save(t, r, export(t, next, base)); s.Other != 1 {
				t.Errorf("the commit beside the branch is lost: %+v", s)
			}
			d, err := r.Diff(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			var files []string
			for _, f := range d.Files {
				files = append(files, f.Path)
			}
			if !slices.Equal(files, []string{"b.txt", "c.txt"}) {
				t.Errorf("the change is %v", files)
			}
			again, err := r.PushSaved(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{kept, again} {
				if got := sh(t, "", "--git-dir", o.url, "log", "--format=%s", "refs/heads/"+name); !strings.Contains(got, "Try this") {
					t.Errorf("%s lost the commit beside the branch:\n%s", name, got)
				}
			}
		})
	}
}

// TestLooseFilesOfARebasedBranch finds loose files again on another machine
// that were made before the branch was rebased.
func TestLooseFilesOfARebasedBranch(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "x\n")
	save(t, o.repo, export(t, ws, base))
	o.push("main", map[string]string{"theirs.txt": "x\n"})
	sha, err := o.repo.Rebase(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.repo.PushSaved(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	next, _ := o.workspace(o.open(o.bareDir(t)))
	if got := sh(t, next, "rev-parse", "HEAD"); got != sha {
		t.Errorf("the next agent starts from %s, and %s was the branch", got, sha)
	}
	if got := sh(t, next, "status", "--porcelain"); got != "?? loose.txt" {
		t.Errorf("its files: %q", got)
	}
}

// TestMachineLostBeforeThePush loses the machine in the minute between the end
// of an agent and the push of its work. The report must not say that there is
// no work.
func TestMachineLostBeforeThePush(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.said("its agent is over (done)") })
	if n.hub.PRs() != 0 {
		t.Fatal("it is pushed already")
	}
	n.gone()
	n.play()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkUnsaved || !strings.Contains(a.Note, "the machine that ran it") {
		t.Errorf("parked %s: %s\n%s", a.ParkReason, a.Note, n.story())
	}
}

// TestRefusedPushIsCopied keeps finished work under another name while GitHub
// does not take the branch.
func TestRefusedPushIsCopied(t *testing.T) {
	n := one(t, nil, good)
	no := true
	n.cfg.Repo = &oddRepo{Repo: n.repo, push: func(context.Context) error {
		if no {
			return &runner.RefusedError{What: "push", Err: errors.New("a rule of the repository")}
		}
		return nil
	}}
	branch := runnertest.Branch("WL-1")
	n.until(func() bool { return n.said("its agent is over (done)") })
	n.minutes(2)
	if got := n.remote.Files(runner.SavedPrefix + branch); got["WL-1.txt"] == "" || n.attempt("WL-1").SavedAt == "" {
		t.Errorf("GitHub has %v, and the server names %q\n%s", got, n.attempt("WL-1").SavedAt, n.story())
	}
	no = false
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.SavedAt != "" {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestFinishedAndNotCommitted hears an agent say done that left its work in
// files it did not commit.
func TestFinishedAndNotCommitted(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) { runnertest.Write(dir, "loose.txt", "x") }
		return s
	})
	n.play()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkUnsaved || !strings.Contains(a.Note, "did not commit") || n.remote.Files(runner.SavedPrefix + a.Branch)["loose.txt"] != "x" {
		t.Errorf("parked %s: %s\n%s", a.ParkReason, a.Note, n.story())
	}
}

// TestRunnerPublishesBeforeItLeaves is told to leave while its last agent
// works. What that one finished is pushed, and not left on this machine.
func TestRunnerPublishesBeforeItLeaves(t *testing.T) {
	n := one(t, nil, good)
	n.minutes(2)
	n.r.WindDown()
	n.play2()
	if a := n.attempt("WL-1"); a.PRNumber == 0 || a.HeadSHA == "" {
		t.Errorf("it left behind\n%s", n.story())
	}
}

// TestNextMachineIsToldWhichCopy hands the repository the name that the server
// has, before it fills a workspace.
func TestNextMachineIsToldWhichCopy(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(12)
	n.gone()
	n.server.Change(func(r *model.Run) {
		r.Limits.TaskMicros *= 2
		r.Attempts[0].SavedAt = "branch worklode/saved/WL-1-the-task-2, and what its agent did after that in the workspace of agent 1 (/x) on vm"
	})
	n.until(func() bool { return len(n.boxes.Specs()) == 2 })
	if got, pushed := n.repo.Named(runnertest.Branch("WL-1")); got != "worklode/saved/WL-1-the-task-2" || pushed != "" {
		t.Errorf("the repository was told of %q and %q", got, pushed)
	}
	n.r.Close()

	n = one(t, nil, nil)
	n.server.Earlier = &model.EarlierWork{HeadSHA: "abc", SavedAt: "branch worklode/saved/WL-1-the-task-3"}
	n.until(func() bool { return len(n.boxes.Specs()) == 1 })
	if got, pushed := n.repo.Named(runnertest.Branch("WL-1")); got != "worklode/saved/WL-1-the-task-3" || pushed != "abc" {
		t.Errorf("of an earlier run the repository was told of %q and %q", got, pushed)
	}
	n.r.Close()
}

// TestEveryCommitNamesTheRun lets CI know code of a run whoever opens its pull
// request, in the copies as well.
func TestEveryCommitNamesTheRun(t *testing.T) {
	o := newOrigin(t)
	o.repo.SetTrailers(task, []string{"Worklode-Task: WL-7", "Worklode-Run: 12"})
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	head := commit(t, ws, "Add b")
	write(t, ws, "given-up.txt", "x\n")
	commit(t, ws, "Try this")
	sh(t, ws, "update-ref", runner.OtherRefs+"stash", "HEAD")
	sh(t, ws, "reset", "--quiet", "--hard", head)
	write(t, ws, "loose.txt", "x\n")
	save(t, o.repo, export(t, ws, base))
	name, err := o.repo.PushSaved(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	for _, sha := range strings.Fields(sh(t, "", "--git-dir", o.url, "rev-list", "refs/heads/"+name, "^main")) {
		if got := sh(t, "", "--git-dir", o.url, "log", "-1", "--format=%(trailers:key=Worklode-Run,valueonly)", sha); got != "12" {
			t.Errorf("run %q in\n%s", got, sh(t, "", "--git-dir", o.url, "log", "-1", "--format=%B", sha))
		}
	}
	// And the runner asks for it.
	n := one(t, nil, good)
	n.play()
	if got := n.repo.Lines(runnertest.Branch("WL-1")); !slices.Equal(got, []string{"Worklode-Task: WL-1", "Worklode-Run: 1"}) {
		t.Errorf("the runner sets %q", got)
	}
}
