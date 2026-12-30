package runner_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

const flow = ".github/workflows/ci.yml"

// TestNoWorkflowChangeIsPushed tries every way a change of a workflow could
// reach GitHub, where it would run before anybody has read it.
func TestNoWorkflowChangeIsPushed(t *testing.T) {
	for name, tc := range map[string]struct {
		work      func(t *testing.T, ws string)
		savedOnly bool // the branch itself is clean, and what is kept beside it is not
	}{
		"changed": {work: func(t *testing.T, ws string) {
			write(t, ws, flow, "on: push\njobs: mine\n")
			commit(t, ws, "Change CI")
		}},
		"new, beside other files": {work: func(t *testing.T, ws string) {
			write(t, ws, ".github/workflows/sub/new.yaml", "on: push\n")
			write(t, ws, "code/b.go", "package a\n")
			commit(t, ws, "Add things")
		}},
		"deleted": {work: func(t *testing.T, ws string) {
			sh(t, ws, "rm", "--quiet", flow)
			commit(t, ws, "Drop CI")
		}},
		"moved away": {work: func(t *testing.T, ws string) {
			sh(t, ws, "mv", flow, "ci.yml")
			commit(t, ws, "Move CI")
		}},
		"replaced by a link": {work: func(t *testing.T, ws string) {
			if err := os.RemoveAll(filepath.Join(ws, ".github", "workflows")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../code", filepath.Join(ws, ".github", "workflows")); err != nil {
				t.Fatal(err)
			}
			commit(t, ws, "Link CI")
		}},
		"changed and changed back": {work: func(t *testing.T, ws string) {
			write(t, ws, flow, "on: push\njobs: mine\n")
			commit(t, ws, "Change CI")
			sh(t, ws, "revert", "--no-edit", "HEAD")
			write(t, ws, "code/b.go", "package a\n")
			commit(t, ws, "Add b")
		}},
		"in a merge": {work: func(t *testing.T, ws string) {
			sh(t, ws, "checkout", "--quiet", "-b", "side")
			write(t, ws, "side.txt", "side\n")
			commit(t, ws, "Side")
			sh(t, ws, "checkout", "--quiet", task)
			write(t, ws, "b.txt", "b\n")
			commit(t, ws, "Add b")
			sh(t, ws, "merge", "--quiet", "--no-commit", "--no-ff", "side")
			write(t, ws, flow, "on: push\njobs: mine\n")
			commit(t, ws, "Merge side")
		}},
		"not committed": {savedOnly: true, work: func(t *testing.T, ws string) {
			write(t, ws, "code/b.go", "package a\n")
			commit(t, ws, "Add b")
			write(t, ws, flow, "on: push\njobs: mine\n")
		}},
		"off the branch": {savedOnly: true, work: func(t *testing.T, ws string) {
			write(t, ws, flow, "on: push\njobs: mine\n")
			off := commit(t, ws, "Change CI")
			sh(t, ws, "reset", "--quiet", "--hard", "HEAD~1")
			sh(t, ws, "update-ref", runner.OtherRefs+off[:10], off)
			write(t, ws, "code/b.go", "package a\n")
			commit(t, ws, "Add b")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newOrigin(t)
			o.push("main", map[string]string{flow: "on: push\njobs: theirs\n"})
			ws, base := o.workspace(o.repo)
			tc.work(t, ws)
			save(t, o.repo, export(t, ws, base))
			if _, err := o.repo.PushSaved(t.Context(), task); !errors.Is(err, runner.ErrWorkflowChange) {
				t.Errorf("PushSaved: %v", err)
			}
			if _, err := o.repo.Push(t.Context(), task); tc.savedOnly != (err == nil) || (err != nil && !errors.Is(err, runner.ErrWorkflowChange)) {
				t.Errorf("Push: %v", err)
			}
			want := "main"
			if tc.savedOnly {
				want = task + "\nmain"
			}
			if got := sh(t, o.url, "for-each-ref", "--format=%(refname:short)"); got != want {
				t.Errorf("GitHub has\n%s", got)
			}

			// A person gets it as files instead.
			kept := filepath.Join(t.TempDir(), "kept")
			for range 2 {
				if err := o.repo.Pack(t.Context(), task, kept); err != nil {
					t.Fatal(err)
				}
			}
			theirs := t.TempDir()
			sh(t, "", "clone", "--quiet", o.url, theirs)
			sh(t, theirs, "fetch", "--quiet", kept+".bundle", task+":got")
			if tc.savedOnly || name != "changed and changed back" {
				if patch := read(t, "", kept+".patch"); !strings.Contains(patch, "workflows") {
					t.Errorf("the patch does not show it:\n%s", patch)
				}
				sh(t, theirs, "apply", "--index", kept+".patch")
				if got, want := sh(t, theirs, "write-tree"), sh(t, theirs, "rev-parse", "got^{tree}"); got != want {
					t.Errorf("the patch gives %s and the bundle %s", got, want)
				}
			}
		})
	}
}

// TestMainsOwnWorkflowChangesAreNoReason lets a branch go whose workflows are
// the default branch's, older or newer.
func TestMainsOwnWorkflowChangesAreNoReason(t *testing.T) {
	o := newOrigin(t)
	o.push("main", map[string]string{flow: "one\n"})
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	save(t, o.repo, export(t, ws, base))
	o.push("main", map[string]string{flow: "two\n"})
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Errorf("from before the change on main: %v", err)
	}
	if _, err := o.repo.Rebase(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Errorf("rebased onto the change on main: %v", err)
	}
	if _, err := o.repo.PushSaved(t.Context(), task); err != nil {
		t.Errorf("as saved work: %v", err)
	}

	o.push("main", map[string]string{flow: "three\n"})
	ws, base = o.workspace(o.repo)
	sh(t, ws, "merge", "--quiet", "--no-edit", "origin/main")
	write(t, ws, "c.txt", "c\n")
	commit(t, ws, "Add c")
	save(t, o.repo, export(t, ws, base))
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Errorf("with main merged into it: %v", err)
	}
}

// TestGitHubsOwnWorkflowRefusal is GitHub saying no where the runner saw
// nothing wrong.
func TestGitHubsOwnWorkflowRefusal(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	save(t, o.repo, export(t, ws, base))
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Stands in for git push only, with the words GitHub answers with.
	script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = push ]; then\n" +
		"printf 'To https://github.com/o/r\\n!\\tx:refs/heads/x\\t[remote rejected] (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)\\nDone\\n'; exit 1\n" +
		"fi; done\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := o.repo.Push(t.Context(), task); !errors.Is(err, runner.ErrWorkflowChange) {
		t.Errorf("GitHub's refusal reads as: %v", err)
	}
}
