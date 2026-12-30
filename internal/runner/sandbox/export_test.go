package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/docker/worker"
)

// exported runs export.sh on a workspace as it is and checks that it changed
// nothing in it.
func (p project) exported(t *testing.T, ws, base string) saved {
	t.Helper()
	script, err := worker.Files.ReadFile("export.sh")
	if err != nil {
		t.Fatal(err)
	}
	before := listing(t, ws)
	cmd := exec.Command("bash", "-s", "--", ws, testBranch, base, t.TempDir())
	cmd.Stdin = bytes.NewReader(script)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("export.sh: %v\n%s", err, stderr.String())
	}
	if after := listing(t, ws); before != after {
		t.Errorf("the export changed the workspace. Before:\n%s\nafter:\n%s", before, after)
	}
	return p.read(t, out.Bytes())
}

// listing is every path in a directory with its size, its mode and its time of
// change. The times of git's objects do not count: git freshens the ones it
// meets again, where it can write at all.
func listing(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("find", dir, "-path", "*/.git/objects/*", "-printf", "%P %s %m\n",
		"-o", "-printf", "%P %s %m %T@\n").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// inWorktree makes a workspace with the task's worktree in it, as an agent has
// it, and returns both and the commit it started from.
func (p project) inWorktree(t *testing.T) (ws, wt, base string) {
	t.Helper()
	ws = p.workspace(t)
	base = git(t, ws, "rev-parse", "HEAD")
	git(t, ws, "checkout", "--quiet", "--detach")
	wt = filepath.Join(ws, ".worktrees", testBranch)
	git(t, ws, "worktree", "add", "--quiet", wt, testBranch)
	return ws, wt, base
}

func commit(t *testing.T, dir, name, text string) string {
	t.Helper()
	write(t, filepath.Join(dir, name), text)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", "change "+name)
	return git(t, dir, "rev-parse", "HEAD")
}

// An agent can be stopped with its repository in any state.
func TestExportStates(t *testing.T) {
	for name, test := range map[string]func(t *testing.T, p project, ws, wt, base string){
		"nothing done": func(t *testing.T, p project, ws, wt, base string) {
			got := p.exported(t, ws, base)
			if refs := got.refs(); len(refs) != 1 || git(t, got.repo, "rev-parse", "refs/saved/"+savedBranch) != base {
				t.Errorf("refs = %v", refs)
			}
		},
		"worktree not made yet": func(t *testing.T, p project, _, _, _ string) {
			ws := p.workspace(t)
			base := git(t, ws, "rev-parse", "HEAD")
			write(t, filepath.Join(ws, "a.txt"), "left over\n")
			if got := p.exported(t, ws, base); got.file(savedSnapshot, "a.txt") != "left over" {
				t.Error("the change is lost")
			}
		},
		"middle of a rebase with conflicts": func(t *testing.T, p project, ws, wt, base string) {
			git(t, wt, "branch", "other", base)
			commit(t, wt, "a.txt", "mine\n")
			tip := commit(t, wt, "b.txt", "mine too\n")
			git(t, wt, "checkout", "--quiet", "other")
			onto := commit(t, wt, "a.txt", "theirs\n")
			git(t, wt, "checkout", "--quiet", testBranch)
			if exec.Command("git", "-C", wt, "-c", "user.name=t", "-c", "user.email=t@t", "rebase", "other").Run() == nil {
				t.Fatal("the rebase did not stop")
			}
			write(t, filepath.Join(wt, "a.txt"), "half resolved\n")
			got := p.exported(t, ws, base)
			if at := git(t, got.repo, "rev-parse", "refs/saved/"+savedBranch); at != tip {
				t.Errorf("the branch is at %s, want its head from before the rebase, %s", at, tip)
			}
			if got.file(savedSnapshot, "a.txt") != "half resolved" {
				t.Error("the resolution is lost")
			}
			if at := git(t, got.repo, "rev-parse", "refs/saved/"+savedSnapshot+"^"); at != onto {
				t.Errorf("the snapshot stands on %s, want %s", at, onto)
			}
		},
		"broken index": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "new.txt"), "new\n")
			write(t, filepath.Join(ws, ".git/worktrees", testBranch, "index"), "rubbish")
			write(t, filepath.Join(ws, ".git/worktrees", testBranch, "index.lock"), "")
			if got := p.exported(t, ws, base); got.file(savedSnapshot, "new.txt") != "new" {
				t.Error("the change is lost")
			}
		},
		"broken config": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "new.txt"), "new\n")
			write(t, filepath.Join(ws, ".git/config"), "[core\nrubbish")
			if got := p.exported(t, ws, base); got.file(savedSnapshot, "new.txt") != "new" {
				t.Error("the change is lost")
			}
		},
		"half-written ref and commit": func(t *testing.T, p project, ws, wt, base string) {
			// What a power cut leaves: a ref that is there and empty.
			write(t, filepath.Join(wt, "new.txt"), "new\n")
			write(t, filepath.Join(ws, ".git/refs/heads", testBranch), "")
			if got := p.exported(t, ws, base); got.file(savedSnapshot, "new.txt") != "new" {
				t.Error("the change is lost")
			}
		},
		"packed refs": func(t *testing.T, p project, ws, wt, base string) {
			tip := commit(t, wt, "a.txt", "x\n")
			git(t, ws, "pack-refs", "--all")
			git(t, ws, "gc", "--quiet")
			got := p.exported(t, ws, base)
			if at := git(t, got.repo, "rev-parse", "refs/saved/"+savedBranch); at != tip {
				t.Errorf("the branch is at %s, want %s", at, tip)
			}
		},
		"detached and renamed": func(t *testing.T, p project, ws, wt, base string) {
			git(t, wt, "branch", "-m", "elsewhere")
			tip := commit(t, wt, "a.txt", "renamed\n")
			git(t, wt, "checkout", "--quiet", "--detach")
			loose := commit(t, wt, "a.txt", "loose\n")
			got := p.exported(t, ws, base)
			all := git(t, got.repo, "log", "--all", "--format=%H")
			if !strings.Contains(all, tip) || !strings.Contains(all, loose) {
				t.Errorf("a commit is lost: %v", got.refs())
			}
		},
		"stash, other branches and another worktree": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "a.txt"), "stashed\n")
			git(t, wt, "stash", "push", "--quiet")
			git(t, wt, "checkout", "--quiet", "-b", "try.one")
			one := commit(t, wt, "a.txt", "one\n")
			git(t, wt, "checkout", "--quiet", "-b", "try-one", testBranch)
			two := commit(t, wt, "a.txt", "two\n") // its name is the same once it is made safe
			git(t, wt, "checkout", "--quiet", testBranch)
			second := filepath.Join(ws, ".worktrees", "second")
			git(t, ws, "worktree", "add", "--quiet", "--detach", second)
			write(t, filepath.Join(second, "c.txt"), "second\n")
			got := p.exported(t, ws, base)
			all := git(t, got.repo, "log", "--all", "--format=%H")
			if !strings.Contains(all, one) || !strings.Contains(all, two) {
				t.Errorf("a branch is lost: %v", got.refs())
			}
			if got.file("worklode/other/stash", "a.txt") != "stashed" {
				t.Error("the stash is lost")
			}
			if got.has(savedSnapshot) {
				t.Error("the clean task worktree has a snapshot")
			}
			found := false
			for _, ref := range got.refs() {
				found = found || strings.Contains(ref, "worktree-") && strings.Contains(got.files(ref), "c.txt")
			}
			if !found {
				t.Errorf("the second worktree is lost: %v", got.refs())
			}
		},
		"staged but ignored": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "forced.log"), "forced\n")
			git(t, wt, "add", "--force", "forced.log")
			write(t, filepath.Join(wt, "plain.log"), "ignored\n")
			got := p.exported(t, ws, base)
			if files := got.files(savedSnapshot); !strings.Contains(files, "forced.log") || strings.Contains(files, "plain.log") {
				t.Errorf("the snapshot holds:\n%s", files)
			}
		},
		"odd names": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "-n\n:(top) *é.txt"), "odd\n")
			if err := os.Chmod(filepath.Join(wt, "a.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
			got := p.exported(t, ws, base)
			if n := git(t, got.repo, "diff", "--name-only", "-z", "refs/saved/"+savedSnapshot+"^", "refs/saved/"+savedSnapshot); strings.Count(n, "\x00") != 2 {
				t.Errorf("changed: %q", n)
			}
		},
		"huge file": func(t *testing.T, p project, ws, wt, base string) {
			write(t, filepath.Join(wt, "new.txt"), "new\n")
			f, err := os.Create(filepath.Join(wt, "core.bin"))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(60 << 20); err != nil {
				t.Fatal(err)
			}
			f.Close()
			got := p.exported(t, ws, base)
			if files := got.files(savedSnapshot); strings.Contains(files, "core.bin") || !strings.Contains(files, "new.txt") {
				t.Errorf("the snapshot holds:\n%s", files)
			}
			if m := git(t, got.repo, "log", "-1", "--format=%b", "refs/saved/"+savedSnapshot) + git(t, got.repo, "log", "-1", "--format=%B", "refs/saved/"+savedSnapshot); !strings.Contains(m, "core.bin") {
				t.Errorf("nothing says that a file is missing: %q", m)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t)
			ws, wt, base := p.inWorktree(t)
			test(t, p, ws, wt, base)
		})
	}
}

// The bundle holds what is new, not the project's history.
func TestExportIsSmall(t *testing.T) {
	p := newProject(t)
	ws, wt, base := p.inWorktree(t)
	commit(t, wt, "a.txt", "x\n")
	dir := t.TempDir()
	cmd := exec.Command("bash", "-s", "--", ws, testBranch, base, dir)
	script, _ := worker.Files.ReadFile("export.sh")
	cmd.Stdin = bytes.NewReader(script)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := bytes.Cut(out, []byte("\n\n"))
	if want := "-" + git(t, ws, "rev-parse", base+"^"); !strings.Contains(string(header), want) {
		t.Errorf("the bundle does not build on the parent of its base:\n%s", header)
	}
}
