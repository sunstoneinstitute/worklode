package runner_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// TestRepoKilledAnywhere stops every operation on the repository after each of
// its git commands, and lets a new runner do it again. The result must be the
// one of an operation that was left alone.
func TestRepoKilledAnywhere(t *testing.T) {
	o := newOrigin(t)
	bare := o.bareDir(t)
	r := o.open(bare)
	ws, base := o.workspace(r)
	write(t, ws, "code/b.go", "package a // b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "loose\n")
	first := export(t, ws, base)
	save(t, r, first)
	if _, err := r.Push(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	// The second save rewrites the first commit, brings a new snapshot and has
	// work beside the branch.
	off := sh(t, ws, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "Beside")
	write(t, ws, "code/b.go", "package a // better\n")
	sh(t, ws, "add", "code/b.go")
	sh(t, ws, "commit", "--quiet", "--amend", "-m", "Add b")
	write(t, ws, "loose.txt", "looser\n")
	sh(t, ws, "update-ref", runner.OtherRefs+off[:10], off)
	second := export(t, ws, base)
	o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})

	saved := func(r *runner.GitRepo) (string, error) {
		s, err := r.Save(t.Context(), task, second)
		return fmt.Sprintf("changed %t, snapshot %t, other %d", s.Changed, s.Snapshot != "", s.Other), err
	}
	kept := filepath.Join(t.TempDir(), "kept")
	for _, op := range []struct {
		name   string
		before func(*runner.GitRepo) (string, error)
		do     func(*runner.GitRepo) (string, error)
	}{
		{"Save", nil, saved},
		{"Push", saved, func(r *runner.GitRepo) (string, error) {
			_, err := r.Push(t.Context(), task)
			return "", err
		}},
		{"PushSaved", saved, func(r *runner.GitRepo) (string, error) { return r.PushSaved(t.Context(), task) }},
		{"DropSaved", func(r *runner.GitRepo) (string, error) {
			if _, err := saved(r); err != nil {
				return "", err
			}
			if _, err := r.Push(t.Context(), task); err != nil {
				return "", err
			}
			return r.PushSaved(t.Context(), task)
		}, func(r *runner.GitRepo) (string, error) { return "", r.DropSaved(t.Context(), task) }},
		{"Rebase", saved, func(r *runner.GitRepo) (string, error) {
			_, err := r.Rebase(t.Context(), task)
			return "", err
		}},
		{"Pack", saved, func(r *runner.GitRepo) (string, error) { return "", r.Pack(t.Context(), task, kept) }},
	} {
		t.Run(op.name, func(t *testing.T) {
			if op.before != nil {
				if _, err := op.before(r); err != nil {
					t.Fatal(err)
				}
			}
			// what the operation leaves behind, killed after k commands
			try := func(k int) (state string, killed bool) {
				dir := t.TempDir()
				hub, mine := filepath.Join(dir, "origin.git"), filepath.Join(dir, "bare.git")
				for from, to := range map[string]string{o.url: hub, bare: mine} {
					if out, err := exec.Command("cp", "-r", from, to).CombinedOutput(); err != nil {
						t.Fatalf("%v: %s", err, out)
					}
				}
				here := &origin{t: t, url: hub}
				first := here.open(mine)
				n := 0
				first.OnGit(func() {
					if n++; n == k {
						panic("killed")
					}
				})
				func() {
					defer func() {
						if p := recover(); p != nil {
							killed = p == "killed"
							if !killed {
								panic(p)
							}
						}
					}()
					_, _ = op.do(first)
				}()
				said, err := op.do(here.open(mine))
				if err != nil {
					t.Errorf("after a kill behind command %d: %v", k, err)
				}
				refs := func(dir string) string {
					// kept holds what was replaced, and may hold it twice.
					out := sh(t, dir, "for-each-ref", "--format=%(refname) %(tree) %(contents:subject)", "--exclude=refs/worklode/kept")
					return strings.ReplaceAll(out, off[:10], "beside")
				}
				return said + "\n" + refs(hub) + "\n" + refs(mine), killed
			}
			want, _ := try(0)
			k := 1
			for ; ; k++ {
				got, killed := try(k)
				if !killed {
					break
				}
				if got != want {
					t.Errorf("after a kill behind command %d it is\n%s\nnot\n%s", k, got, want)
				}
			}
			if k < 5 {
				t.Errorf("only %d places to stop at", k)
			}
			t.Logf("%d places", k-1)
		})
	}
	if _, err := os.Stat(kept + ".bundle"); err != nil {
		t.Error(err)
	}
}
