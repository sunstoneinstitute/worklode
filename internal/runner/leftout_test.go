package runner_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// venv is what a tool leaves behind: a link to a program of the machine.
func venv(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".venv/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/python3", filepath.Join(dir, ".venv/bin/python")); err != nil {
		t.Fatal(err)
	}
}

// TestSaveLeavesOutLooseFiles takes a branch over whose loose files must not
// come with it.
func TestSaveLeavesOutLooseFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		loose func(ws string)
		want  string
	}{
		"a link that leads out": {func(ws string) { venv(t, ws) }, ".venv/bin/python"},
		"build output": {func(ws string) {
			for i := range 10 {
				write(t, ws, fmt.Sprintf("out/%d", i), strings.Repeat("x", 1<<19))
			}
		}, "MiB together"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrigin(t)
			r, err := runner.NewRepo(runner.RepoConfig{Dir: o.bareDir(t), URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com", MaxFile: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			ws, base := o.workspace(r)
			tc.loose(ws)
			s := save(t, r, export(t, ws, base))
			if s.Added || s.Changed || s.Snapshot != "" || !strings.Contains(s.Left, tc.want) {
				t.Errorf("without a commit: %+v", s)
			}
			sh(t, ws, "add", "-A")
			sh(t, ws, "reset", "--quiet")
			write(t, ws, "b.txt", "b\n")
			sh(t, ws, "add", "b.txt")
			sh(t, ws, "commit", "--quiet", "-m", "Add b")
			s = save(t, r, export(t, ws, base))
			if !s.Added || !s.Changed || s.Snapshot != "" || !strings.Contains(s.Left, "uncommitted files") || !strings.Contains(s.Left, tc.want) {
				t.Errorf("with a commit: %+v", s)
			}
			if _, err := r.Push(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			if got := sh(t, "", "--git-dir", o.url, "ls-tree", "-r", "--name-only", task); got != "README.md\nb.txt\ncode/a.go" {
				t.Errorf("the branch holds\n%s", got)
			}

			// The next agent begins without them, and has not added a commit yet.
			next, base := o.workspace(r)
			if s := save(t, r, export(t, next, base)); s.Added || !s.Changed || s.Left != "" {
				t.Errorf("the next one, which did nothing: %+v", s)
			}
		})
	}
}

// TestSaveLeavesOutSideCommits keeps the good ones beside the branch.
func TestSaveLeavesOutSideCommits(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	head := commit(t, ws, "Add b")
	aside := func(name, msg string) {
		sh(t, ws, "update-ref", runner.OtherRefs+name, commit(t, ws, msg))
		sh(t, ws, "reset", "--quiet", "--hard", head)
	}
	write(t, ws, "c.txt", "c\n")
	aside("good", "Try c")
	venv(t, ws)
	aside("bad", "Try python")
	write(t, ws, "loose.txt", "loose\n")
	s := save(t, o.repo, export(t, ws, base))
	if !s.Added || s.Snapshot == "" || s.Other != 1 || !strings.Contains(s.Left, "beside its branch") || strings.Contains(s.Left, "uncommitted") {
		t.Errorf("%+v", s)
	}

	// A branch that holds such a thing itself is refused as a whole.
	venv(t, ws)
	commit(t, ws, "Add python")
	if _, err := o.repo.Save(t.Context(), task, export(t, ws, base)); !isRefused(err) {
		t.Errorf("got %v", err)
	}
}

// littered is an agent that commits its work and leaves files nobody may take.
func littered(commits bool) func(runner.Spec) runnertest.Script {
	return func(runner.Spec) runnertest.Script {
		return runnertest.Script{Takes: 10 * time.Minute, Spends: 1_000_000, Result: done("Do it"), Last: func(dir string) {
			runnertest.Write(dir, "work.txt", "work")
			if commits {
				runnertest.CommitAll(dir, "Do it")
			}
			runnertest.Write(dir, ".venv/bin/python", "a link that leads out")
		}}
	}
}

func refuseVenv(name, _ string) string {
	if strings.HasPrefix(name, ".venv/") {
		return "the link " + name + " leads out of the repository"
	}
	return ""
}

// TestLitteredWorkspace has a finished change land, and its note say what is
// not in it and where that is.
func TestLitteredWorkspace(t *testing.T) {
	n := one(t, nil, littered(true))
	n.repo.Refuses = refuseVenv
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptLanded || len(n.hub.Merges()) != 1 {
		t.Fatalf("it did not land:\n%s", n.story())
	}
	for _, want := range []string{"uncommitted files", ".venv/bin/python", ".refused.bundle"} {
		if !strings.Contains(a.Note, want) {
			t.Errorf("the note does not say %q: %q", want, a.Note)
		}
	}
	if !strings.Contains(a.SavedAt, ".refused.bundle") {
		t.Errorf("the place is %q", a.SavedAt)
	}
	_, rest, _ := strings.Cut(a.SavedAt, "the bundle ")
	held, _, _ := strings.Cut(rest, " on ")
	if _, err := os.Stat(held); err != nil {
		t.Errorf("the bundle is gone: %v", err)
	}
}

// TestOnlyLitter has an agent say that it is done with nothing committed. Its
// work may be among what was refused.
func TestOnlyLitter(t *testing.T) {
	n := one(t, nil, littered(false))
	n.repo.Refuses = refuseVenv
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptParked || a.ParkReason != model.ParkUnsaved || !strings.Contains(a.Note, ".refused.bundle") || !strings.Contains(a.Note, ".venv/bin/python") {
		t.Errorf("%s (%s): %q\n%s", a.State, a.ParkReason, a.Note, n.story())
	}
}

// TestLitterOfACrash has the next agent go on from what was committed.
func TestLitterOfACrash(t *testing.T) {
	first := true
	n := one(t, nil, func(s runner.Spec) runnertest.Script {
		script := littered(true)(s)
		if first {
			first, script.Result = false, nil
		}
		return script
	})
	n.repo.Refuses = refuseVenv
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(a.Agents) != 2 {
		t.Errorf("%s after %d agents\n%s", a.State, len(a.Agents), n.story())
	}
}
