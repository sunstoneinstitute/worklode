package runner_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

const task = "WL-7-fix-the-thing"

// origin is a bare repository that stands for GitHub, and the runner's own
// copy of it.
type origin struct {
	t    *testing.T
	url  string
	bare string // the runner's own copy
	repo *runner.GitRepo
	n    int
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Somebody", "GIT_AUTHOR_EMAIL=somebody@example.com",
		"GIT_COMMITTER_NAME=Somebody", "GIT_COMMITTER_EMAIL=somebody@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newOrigin(t *testing.T) *origin {
	t.Helper()
	o := &origin{t: t, url: filepath.Join(t.TempDir(), "origin.git")}
	sh(t, "", "init", "--quiet", "--bare", "--initial-branch=main", o.url)
	o.push("main", map[string]string{"README.md": "one\ntwo\nthree\n", "code/a.go": "package a\n"})
	o.bare = filepath.Join(t.TempDir(), "bare.git")
	o.repo = o.open(o.bare)
	return o
}

func (o *origin) open(dir string) *runner.GitRepo {
	o.t.Helper()
	r, err := runner.NewRepo(runner.RepoConfig{Dir: dir, URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com"})
	if err != nil {
		o.t.Fatal(err)
	}
	r.SetTrailers(task, []string{"Worklode-Task: WL-7"})
	return r
}

// push commits files to a branch of the origin, as a person would.
func (o *origin) push(branch string, files map[string]string) string {
	o.t.Helper()
	dir := o.t.TempDir()
	sh(o.t, "", "clone", "--quiet", o.url, dir)
	if out, err := exec.Command("git", "-C", dir, "checkout", "--quiet", branch).CombinedOutput(); err != nil && branch != "main" {
		o.t.Fatalf("%v: %s", err, out)
	}
	for name, text := range files {
		write(o.t, dir, name, text)
	}
	o.n++
	sh(o.t, dir, "add", "-A")
	sh(o.t, dir, "commit", "--quiet", "-m", fmt.Sprintf("Commit %d of a person", o.n))
	sh(o.t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	return sh(o.t, dir, "rev-parse", "HEAD")
}

// workspace is a clone as an agent gets it, and the commit it started from.
func (o *origin) workspace(r *runner.GitRepo) (dir, base string) {
	o.t.Helper()
	dir = o.t.TempDir()
	if err := r.Prepare(o.t.Context(), dir, task); err != nil {
		o.t.Fatal(err)
	}
	return dir, sh(o.t, dir, "rev-parse", "HEAD")
}

func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "--quiet", "-m", msg)
	return sh(t, dir, "rev-parse", "HEAD")
}

// export writes what a sandbox writes: the branch, and a snapshot of what is
// not committed.
func export(t *testing.T, dir, base string) string {
	t.Helper()
	refs := []string{"refs/heads/" + task}
	if sh(t, dir, "status", "--porcelain") != "" {
		sh(t, dir, "add", "-A")
		tree := sh(t, dir, "write-tree")
		sh(t, dir, "update-ref", runner.SnapshotRef, sh(t, dir, "commit-tree", tree, "-p", "HEAD", "-m", "snapshot"))
		sh(t, dir, "reset", "--quiet")
		refs = append(refs, runner.SnapshotRef)
	}
	refs = append(refs, strings.Fields(sh(t, dir, "for-each-ref", "--format=%(refname)", runner.OtherRefs))...)
	return bundle(t, dir, append(refs, "--not", base+"^@")...)
}

func bundle(t *testing.T, dir string, revs ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "work.bundle")
	sh(t, dir, append([]string{"bundle", "create", "--quiet", path}, revs...)...)
	return path
}

func save(t *testing.T, r *runner.GitRepo, path string) runner.Saved {
	t.Helper()
	s, err := r.Save(t.Context(), task, path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestRepoCarriesWorkFromAgentToAgent is a crash: what one agent committed
// and what it had not come to reach the next one as commits and as files.
func TestRepoCarriesWorkFromAgentToAgent(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	if got := sh(t, ws, "rev-parse", "--abbrev-ref", "HEAD"); got != task {
		t.Errorf("the clone is on %s", got)
	}
	if got := sh(t, ws, "config", "user.email"); got != "agent@example.com" {
		t.Errorf("the clone commits as %s", got)
	}
	write(t, ws, "code/b.go", "package a // b\n")
	commit(t, ws, "Add b\n\nIt was missing.")
	first := save(t, o.repo, export(t, ws, base))
	if !first.Changed || first.Snapshot != "" {
		t.Errorf("first save: %+v", first)
	}

	write(t, ws, "code/c.go", "package a // c\n")
	commit(t, ws, "Add c")
	write(t, ws, "README.md", "one\ntwo\nthree\nfour\n")
	write(t, ws, "new.txt", "not added yet\n")
	path := export(t, ws, base)
	second := save(t, o.repo, path)
	if second.Snapshot == "" || second.SHA == first.SHA {
		t.Fatalf("second save: %+v after %+v", second, first)
	}
	if again := save(t, o.repo, path); again != second {
		t.Errorf("saving the same bundle again gives %+v, not %+v", again, second)
	}

	next, _ := o.workspace(o.repo)
	if got := sh(t, next, "log", "--format=%an <%ae> %s", "origin/main.."); got != "Agent <agent@example.com> Add c\nAgent <agent@example.com> Add b" {
		t.Errorf("the next agent starts from\n%s", got)
	}
	if got := sh(t, next, "log", "-1", "--format=%B", "HEAD~1"); got != "Add b\n\nIt was missing.\n\nWorklode-Task: WL-7" {
		t.Errorf("message:\n%s", got)
	}
	if got := sh(t, next, "status", "--porcelain"); got != "M README.md\n?? new.txt" {
		t.Errorf("the next agent finds\n%s", got)
	}
	if got := read(t, next, "new.txt"); got != "not added yet\n" {
		t.Errorf("new.txt holds %q", got)
	}
	d, err := o.repo.Diff(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Files[0].Path != "code/b.go" || d.Files[0].Status != "A" || len(d.Files[0].Added) != 1 {
		t.Errorf("the change is %+v; the snapshot must not be in it", d)
	}
}

func TestPreparedCloneHoldsNoCredentialAndCannotPush(t *testing.T) {
	o := newOrigin(t)
	ws, _ := o.workspace(o.repo)
	if out, err := exec.Command("git", "-C", ws, "push", "origin", "HEAD:refs/heads/x").CombinedOutput(); err == nil {
		t.Errorf("a push from the workspace worked: %s", out)
	}
	if _, err := runner.NewRepo(runner.RepoConfig{
		Dir: t.TempDir(), URL: "https://x:secret@example.com/o/r", AuthorName: "a", AuthorEmail: "a@example.com",
	}); err == nil {
		t.Error("a URL with a credential in it was taken")
	}
	if fi, err := os.Stat(filepath.Join(ws, ".git", "objects", "info", "alternates")); err == nil {
		t.Errorf("the clone borrows objects: %v", fi.Name())
	}
}

func TestPushOnlyOverItsOwnCommits(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	s := save(t, o.repo, export(t, ws, base))
	sha, err := o.repo.Push(t.Context(), task)
	if err != nil || sha != s.SHA {
		t.Fatalf("push: %s, %v; want %s", sha, err, s.SHA)
	}
	if again, err := o.repo.Push(t.Context(), task); err != nil || again != sha {
		t.Errorf("push again: %s, %v", again, err)
	}

	// The agent rewrites its commit. That is its own, so it may go.
	write(t, ws, "b.txt", "better\n")
	sh(t, ws, "commit", "--quiet", "--amend", "-am", "Add b")
	s = save(t, o.repo, export(t, ws, base))
	if sha, err = o.repo.Push(t.Context(), task); err != nil || sha != s.SHA {
		t.Fatalf("push of a rewritten branch: %s, %v", sha, err)
	}

	theirs := o.push(task, map[string]string{"person.txt": "mine\n"})
	write(t, ws, "b.txt", "best\n")
	commit(t, ws, "Better b")
	save(t, o.repo, export(t, ws, base))
	if _, err := o.repo.Push(t.Context(), task); !errors.Is(err, runner.ErrHeadMoved) {
		t.Errorf("push over a person's commit: %v", err)
	}
	if got := sh(t, o.url, "rev-parse", "refs/heads/"+task); got != theirs {
		t.Errorf("the person's commit is gone: %s is there, not %s", got, theirs)
	}
	name, err := o.repo.PushSaved(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if got := sh(t, o.url, "show", "refs/heads/"+name+":b.txt"); got != "best" {
		t.Errorf("%s holds %q", name, got)
	}
}

// TestPushAfterAKill has the runner die right after its push arrived, and the
// change move on before it pushes again.
func TestPushAfterAKill(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	s := save(t, o.repo, export(t, ws, base))
	dir := o.bareDir(t)
	o.repo = o.open(dir)
	save(t, o.repo, export(t, ws, base))
	sh(t, dir, "update-ref", "refs/worklode/pushing/"+task, s.SHA)
	sh(t, dir, "push", "--quiet", o.url, s.SHA+":refs/heads/"+task)
	write(t, ws, "b.txt", "c\n")
	commit(t, ws, "Change b")
	s = save(t, o.repo, export(t, ws, base))
	if sha, err := o.repo.Push(t.Context(), task); err != nil || sha != s.SHA {
		t.Errorf("push after a kill: %s, %v", sha, err)
	}
}

func (o *origin) bareDir(t *testing.T) string { return filepath.Join(t.TempDir(), "bare.git") }

func TestRebase(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "not committed\n")
	s := save(t, o.repo, export(t, ws, base))
	if sha, err := o.repo.Rebase(t.Context(), task); err != nil || sha != s.SHA {
		t.Errorf("a rebase with nothing new on main: %s, %v; want %s", sha, err, s.SHA)
	}

	main := o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
	sha, err := o.repo.Rebase(t.Context(), task)
	if err != nil || sha == s.SHA {
		t.Fatalf("rebase: %s, %v", sha, err)
	}
	next, _ := o.workspace(o.repo)
	if got := sh(t, next, "rev-parse", "HEAD~1"); got != main {
		t.Errorf("the change stands on %s, not on %s", got, main)
	}
	if got := sh(t, next, "status", "--porcelain"); got != "?? loose.txt" {
		t.Errorf("after the rebase the workspace shows %q; main's change must not be undone", got)
	}

	o.push("main", map[string]string{"b.txt": "somebody else's\n"})
	if _, err := o.repo.Rebase(t.Context(), task); !errors.Is(err, runner.ErrConflict) {
		t.Fatalf("rebase onto a conflict: %v", err)
	}
	if again, err := o.repo.Push(t.Context(), task); err != nil || again != sha {
		t.Errorf("a rebase that failed changed the branch: %s, %v; want %s", again, err, sha)
	}
}

// TestSavedWorkReachesAnotherMachine loses the runner's directory.
func TestSavedWorkReachesAnotherMachine(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "not committed\n")
	sh(t, ws, "update-ref", runner.OtherRefs+"stash", sh(t, ws, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "tried this too"))
	s := save(t, o.repo, export(t, ws, base))
	if s.Other != 1 {
		t.Errorf("saved %+v; the commit beside the branch is missing", s)
	}
	name, err := o.repo.PushSaved(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := o.repo.PushSaved(t.Context(), task); err != nil || again != name {
		t.Errorf("keeping it twice: %s, %v; want %s", again, err, name)
	}
	if got := sh(t, o.url, "show", "refs/heads/"+name+":loose.txt"); got != "not committed" {
		t.Errorf("%s holds %q", name, got)
	}
	if got := sh(t, o.url, "log", "--format=%s", "refs/heads/"+name); !strings.Contains(got, "tried this too") {
		t.Errorf("%s lacks the commit beside the branch:\n%s", name, got)
	}

	// Without anything beside the branch, the next runner finds the files as
	// they were.
	o2 := newOrigin(t)
	ws, base = o2.workspace(o2.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "not committed\n")
	save(t, o2.repo, export(t, ws, base))
	if name, err = o2.repo.PushSaved(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	elsewhere := o2.open(o2.bareDir(t))
	next, _ := o2.workspace(elsewhere)
	if got := sh(t, next, "status", "--porcelain"); got != "?? loose.txt" {
		t.Errorf("elsewhere the workspace shows %q", got)
	}
	if got := sh(t, next, "log", "-1", "--format=%s"); got != "Add b" {
		t.Errorf("elsewhere the branch is at %q", got)
	}

	// Another night saves other work under the same task. The first stays.
	if err := o2.repo.Begin(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "b.txt", "a new start\n")
	sh(t, ws, "commit", "--quiet", "--amend", "-am", "Add b differently")
	os.Remove(filepath.Join(ws, "loose.txt"))
	save(t, o2.repo, export(t, ws, base))
	second, err := o2.repo.PushSaved(t.Context(), task)
	if err != nil || second == name {
		t.Fatalf("a second save goes to %s, %v", second, err)
	}
	if got := sh(t, o2.url, "show", "refs/heads/"+name+":loose.txt"); got != "not committed" {
		t.Errorf("the first save lost its files: %q", got)
	}
}

// TestOneCopyOfUnfinishedWork keeps copying the work of an agent that goes on
// changing the same files, and has a second machine go on from the last copy.
func TestOneCopyOfUnfinishedWork(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	copyOf := func(r *runner.GitRepo, ws, base string) string {
		t.Helper()
		save(t, r, export(t, ws, base))
		name, err := r.PushSaved(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	var name string
	for i := range 3 {
		write(t, ws, "loose.txt", fmt.Sprintf("%d\n", i))
		if i == 2 {
			write(t, ws, "b.txt", "b\n")
			commit(t, ws, "Add b")
			write(t, ws, "loose.txt", "and more\n")
		}
		got := copyOf(o.repo, ws, base)
		if name == "" {
			name = got
		}
		if got != name {
			t.Errorf("copy %d went to %s, not to %s", i, got, name)
		}
	}
	if got := sh(t, o.url, "for-each-ref", "--format=%(refname:short)", "refs/heads/"); got != "main\n"+name {
		t.Errorf("GitHub has\n%s", got)
	}

	// The branch is published, and an agent repairs it when the machine goes.
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "b.txt", "repaired\n")
	commit(t, ws, "Repair b")
	write(t, ws, "loose.txt", "half\n")
	copyOf(o.repo, ws, base)
	elsewhere := o.open(o.bareDir(t))
	next, _ := o.workspace(elsewhere)
	if got := sh(t, next, "log", "-1", "--format=%s") + "/" + read(t, next, "loose.txt"); got != "Repair b/half\n" {
		t.Errorf("elsewhere the next agent finds %q", got)
	}
	write(t, next, "c.txt", "c\n")
	commit(t, next, "Add c")
	s := save(t, elsewhere, export(t, next, base))
	if sha, err := elsewhere.Push(t.Context(), task); err != nil || sha != s.SHA {
		t.Errorf("elsewhere the push went to %s, %v", sha, err)
	}

	// Only the machine that made the copy takes it away, and only while the
	// branch is at what that machine has.
	if err := elsewhere.DropSaved(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if sh(t, o.url, "for-each-ref", "refs/heads/"+name) == "" {
		t.Error("a machine removed the copy of another one")
	}
	if err := o.repo.DropSaved(t.Context(), task); !errors.Is(err, runner.ErrHeadMoved) || sh(t, o.url, "for-each-ref", "refs/heads/"+name) == "" {
		t.Errorf("GitHub shows another commit, and it says %v", err)
	}
	sh(t, o.url, "update-ref", "refs/heads/"+task, save(t, o.repo, export(t, ws, base)).SHA)
	if err := o.repo.DropSaved(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, o.url, "for-each-ref", "refs/heads/"+name); got != "" {
		t.Errorf("the copy is still there: %s", got)
	}
}

// TestCopyAfterAKill has the runner die around the push of a copy.
func TestCopyAfterAKill(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		o := newOrigin(t)
		dir := o.bareDir(t)
		r := o.open(dir)
		ws, base := o.workspace(r)
		write(t, ws, "loose.txt", "1\n")
		save(t, r, export(t, ws, base))
		name, err := r.PushSaved(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		first := sh(t, o.url, "rev-parse", "refs/heads/"+name)
		write(t, ws, "loose.txt", "2\n")
		save(t, r, export(t, ws, base))
		if _, err := r.PushSaved(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		second := sh(t, o.url, "rev-parse", "refs/heads/"+name)
		sh(t, dir, "update-ref", "refs/worklode/copied/"+task, first)
		sh(t, dir, "update-ref", "refs/worklode/copying/"+task, second)
		if !arrived {
			sh(t, o.url, "update-ref", "refs/heads/"+name, first)
		}
		r = o.open(dir)
		write(t, ws, "loose.txt", "3\n")
		save(t, r, export(t, ws, base))
		if again, err := r.PushSaved(t.Context(), task); err != nil || again != name {
			t.Errorf("arrived %t: the next copy went to %s, %v", arrived, again, err)
		}
	}
}

func TestSaveWhileOriginIsAway(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	if err := os.Rename(o.url, o.url+".away"); err != nil {
		t.Fatal(err)
	}
	save(t, o.repo, export(t, ws, base))
	if _, err := o.repo.Diff(t.Context(), task); err != nil {
		t.Errorf("diff while GitHub is away: %v", err)
	}
	next, _ := o.workspace(o.repo)
	if got := read(t, next, "b.txt"); got != "b\n" {
		t.Errorf("b.txt holds %q", got)
	}
	if _, err := o.repo.Push(t.Context(), task); err == nil || errors.Is(err, runner.ErrHeadMoved) {
		t.Errorf("push while GitHub is away: %v", err)
	}
	var re *runner.RefusedError
	if _, err := o.repo.Rebase(t.Context(), task); err == nil || errors.As(err, &re) || errors.Is(err, runner.ErrConflict) {
		t.Errorf("rebase while GitHub is away: %v", err)
	}
}

// TestSaveRefusesHostileBundles hands over what an agent, or something that
// got hold of its sandbox, could write.
func TestSaveRefusesHostileBundles(t *testing.T) {
	// raw builds a commit whose tree has one entry, past what git's own
	// commands allow.
	raw := func(t *testing.T, ws, mode, name, sha string) {
		id, err := hex.DecodeString(sha)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "-C", ws, "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
		cmd.Stdin = strings.NewReader(mode + " " + name + "\x00" + string(id))
		tree, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		sh(t, ws, "update-ref", "refs/heads/"+task, sh(t, ws, "commit-tree", strings.TrimSpace(string(tree)), "-p", "HEAD", "-m", "x"))
	}
	link := func(target string) func(*testing.T, string) {
		return func(t *testing.T, ws string) {
			if err := os.MkdirAll(filepath.Join(ws, "deep"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(ws, "deep", "link")); err != nil {
				t.Fatal(err)
			}
			commit(t, ws, "Link")
		}
	}
	for name, tc := range map[string]struct {
		do   func(t *testing.T, ws string)
		want string
	}{
		"a .git folder": {func(t *testing.T, ws string) {
			raw(t, ws, "40000", ".git", sh(t, ws, "rev-parse", "HEAD:code"))
		}, "git refuses"},
		"a .GIT folder": {func(t *testing.T, ws string) {
			raw(t, ws, "40000", ".GIT", sh(t, ws, "rev-parse", "HEAD:code"))
		}, "git refuses"},
		"a path upwards": {func(t *testing.T, ws string) {
			raw(t, ws, "40000", "..", sh(t, ws, "rev-parse", "HEAD:code"))
		}, "git refuses"},
		"a backslash": {func(t *testing.T, ws string) {
			write(t, ws, `a\b`, "x\n")
			commit(t, ws, "x")
		}, "no plain path"},
		"an absolute link":     {link("/etc/passwd"), "leads out"},
		"a link upwards":       {link("../../secrets"), "leads out"},
		"a link into git":      {link("../.git/config"), "leads out"},
		"a file that is large": {func(t *testing.T, ws string) { write(t, ws, "big", strings.Repeat("x", 3<<20)); commit(t, ws, "Big") }, "MiB"},
		"a large file, removed": {func(t *testing.T, ws string) {
			write(t, ws, "big", strings.Repeat("x", 3<<20))
			commit(t, ws, "Big")
			sh(t, ws, "rm", "-q", "big")
			commit(t, ws, "Gone")
		}, "MiB"},
		"a submodule": {func(t *testing.T, ws string) {
			sh(t, ws, "update-index", "--add", "--cacheinfo", "160000,"+sh(t, ws, "rev-parse", "HEAD")+",sub")
			sh(t, ws, "commit", "--quiet", "-m", "Sub")
		}, "submodule"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newOrigin(t)
			r, err := runner.NewRepo(runner.RepoConfig{
				Dir: o.bareDir(t), URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com", MaxFile: 2 << 20,
			})
			if err != nil {
				t.Fatal(err)
			}
			ws, base := o.workspace(r)
			write(t, ws, "good.txt", "good\n")
			commit(t, ws, "Good")
			good := save(t, r, export(t, ws, base))
			tc.do(t, ws)
			_, err = r.Save(t.Context(), task, bundle(t, ws, "refs/heads/"+task, "--not", base+"^@"))
			var re *runner.RefusedError
			if !errors.As(err, &re) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want a refusal with %q", err, tc.want)
			}
			if sha, err := r.Push(t.Context(), task); err != nil || sha != good.SHA {
				t.Errorf("the good work is gone: %s, %v", sha, err)
			}
		})
	}
}

// TestSaveRefusesTooManyFiles hands over a bundle of about a kilobyte whose
// tree has a million files, because each folder in it is the same one.
func TestSaveRefusesTooManyFiles(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	tree := func(mode, kind, sha string) string {
		var in strings.Builder
		for i := range 100 {
			fmt.Fprintf(&in, "%s %s %s\t%03d\n", mode, kind, sha, i)
		}
		cmd := exec.Command("git", "-C", ws, "mktree")
		cmd.Stdin = strings.NewReader(in.String())
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	all := tree("040000", "tree", tree("040000", "tree", tree("100644", "blob", sh(t, ws, "rev-parse", "HEAD:README.md"))))
	sh(t, ws, "update-ref", "refs/heads/"+task, sh(t, ws, "commit-tree", all, "-p", "HEAD", "-m", "x"))
	path := bundle(t, ws, "refs/heads/"+task, "--not", base+"^@")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := o.repo.Save(t.Context(), task, path)
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; !isRefused(err) || !strings.Contains(err.Error(), "files") || used > 100 {
		t.Errorf("got %v, and it took %d MiB", err, used)
	}
}

// TestSaveRefusesTooMuchToRead has one large file in many places. Each of them
// is small enough, and nobody can read them all.
func TestSaveRefusesTooMuchToRead(t *testing.T) {
	o := newOrigin(t)
	r, err := runner.NewRepo(runner.RepoConfig{Dir: o.bareDir(t), URL: o.url, AuthorName: "Agent", AuthorEmail: "agent@example.com", MaxFile: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	ws, base := o.workspace(r)
	for i := range 10 {
		write(t, ws, fmt.Sprintf("big%d", i), strings.Repeat("x", 1<<19))
	}
	commit(t, ws, "Big")
	if _, err := r.Save(t.Context(), task, export(t, ws, base)); !isRefused(err) || !strings.Contains(err.Error(), "MiB") {
		t.Errorf("got %v", err)
	}
	ws, base = o.workspace(r)
	msg := filepath.Join(t.TempDir(), "msg")
	write(t, filepath.Dir(msg), "msg", strings.Repeat("long ", 300_000))
	sh(t, ws, "commit", "--quiet", "--allow-empty", "-F", msg)
	if _, err := r.Save(t.Context(), task, export(t, ws, base)); !isRefused(err) || !strings.Contains(err.Error(), "commit") {
		t.Errorf("a commit with a long message: %v", err)
	}
}

// TestCutOffIsNoRefusal stops the repository's git commands one after another.
// None of the work is refused for it.
func TestCutOffIsNoRefusal(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	if err := os.Symlink("b.txt", filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "loose\n")
	path := export(t, ws, base)
	for name, do := range map[string]func(context.Context, *runner.GitRepo) error{
		"Save":      func(ctx context.Context, r *runner.GitRepo) error { _, err := r.Save(ctx, task, path); return err },
		"Push":      func(ctx context.Context, r *runner.GitRepo) error { _, err := r.Push(ctx, task); return err },
		"PushSaved": func(ctx context.Context, r *runner.GitRepo) error { _, err := r.PushSaved(ctx, task); return err },
	} {
		t.Run(name, func(t *testing.T) {
			for k := 0; ; k++ {
				r := o.open(o.bareDir(t))
				if name != "Save" {
					save(t, r, path)
				} else if _, err := r.DefaultBranch(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				n := 0
				stop := func() {
					if n++; n == k {
						cancel()
					}
				}
				if k == 0 {
					cancel()
				}
				r.OnGit(stop)
				err := do(ctx, r)
				cancel()
				if err == nil {
					if k < 3 {
						t.Errorf("only %d places to stop at", k)
					}
					break
				}
				if isRefused(err) || !errors.Is(err, context.Canceled) {
					t.Errorf("stopped behind command %d: %v", k, err)
				}
			}
		})
	}
}

// TestNewAttemptStartsFromGitHub names a task again whose branch somebody has
// deleted, or moved. What is left of it here must not come back.
func TestNewAttemptStartsFromGitHub(t *testing.T) {
	publish := func(o *origin, r *runner.GitRepo, file string) string {
		ws, base := o.workspace(r)
		write(t, ws, file, "x\n")
		commit(t, ws, "Add "+file)
		write(t, ws, "loose.txt", "loose\n")
		s := save(t, r, export(t, ws, base))
		if _, err := r.Push(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		return s.SHA
	}
	begin := func(o *origin) string {
		t.Helper()
		if err := o.repo.Begin(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		ws, _ := o.workspace(o.repo)
		return strings.Join(strings.Fields(sh(t, ws, "ls-files", "--cached", "--others")), " ")
	}

	o := newOrigin(t)
	old := publish(o, o.repo, "rejected.txt")
	if got := begin(o); !strings.Contains(got, "rejected.txt") || !strings.Contains(got, "loose.txt") {
		t.Errorf("with the branch still there it starts with %s", got)
	}
	sh(t, o.url, "update-ref", "-d", "refs/heads/"+task)
	if got := begin(o); strings.Contains(got, "rejected.txt") || strings.Contains(got, "loose.txt") {
		t.Errorf("after the branch was deleted it starts with %s", got)
	}
	publish(o, o.repo, "second.txt") // and this one can be pushed
	if got := sh(t, o.bare, "for-each-ref", "--format=%(objectname)", "refs/worklode/kept"); !strings.Contains(got, old) {
		t.Errorf("the old work is not kept: %s", got)
	}

	o.push(task, map[string]string{"by a person.txt": "x\n"})
	if got := begin(o); !strings.Contains(got, "by a person.txt") || !strings.Contains(got, "second.txt") || strings.Contains(got, "loose.txt") {
		t.Errorf("after a person pushed it starts with %s", got)
	}

	// Work that never was on the branch is all there is of it.
	o = newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "mine.txt", "x\n")
	commit(t, ws, "Add mine")
	save(t, o.repo, export(t, ws, base))
	if got := begin(o); !strings.Contains(got, "mine.txt") {
		t.Errorf("work that was never pushed is gone: %s", got)
	}
}

// TestCommitMessagesDoNotAct has an agent write what GitHub and Worklode would
// act on, into every kind of commit that leaves its sandbox.
func TestCommitMessagesDoNotAct(t *testing.T) {
	const bad = "Do it\n\nCloses #1, says @someone.\n\nWorklode-Task: WL-99"
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, bad)
	sh(t, ws, "update-ref", runner.OtherRefs+"x", sh(t, ws, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", bad))
	save(t, o.repo, export(t, ws, base))
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if _, err := o.repo.PushSaved(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	got := sh(t, o.url, "log", "--all", "--not", "main", "--format=%B%n--")
	if strings.Contains(got, "WL-99") || strings.Contains(got, "Closes #1") || strings.Contains(got, "@someone") || strings.Count(got, "Worklode-Task: WL-7") != 3 { // the runner's own commit too
		t.Errorf("on GitHub it says\n%s", got)
	}
}

// TestSaveRefusesABundleWithHoles names a file in a folder and leaves its
// content out.
func TestSaveRefusesABundleWithHoles(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	head := commit(t, ws, "Add b")
	cmd := exec.Command("git", "-C", ws, "pack-objects", "--quiet", "--stdout")
	cmd.Stdin = strings.NewReader(head + "\n" + sh(t, ws, "rev-parse", "HEAD^{tree}") + "\n")
	pack, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "b")
	if err := os.WriteFile(path, append([]byte("# v2 git bundle\n-"+base+" x\n"+head+" refs/heads/"+task+"\n\n"), pack...), 0o600); err != nil {
		t.Fatal(err)
	}
	var re *runner.RefusedError
	if _, err := o.repo.Save(t.Context(), task, path); !errors.As(err, &re) {
		t.Errorf("got %v, want a refusal", err)
	}
}

// TestTheTokenStaysOutOfSight sends the token where it belongs and has the
// other side fail, with git told to be talkative.
func TestTheTokenStaysOutOfSight(t *testing.T) {
	const token = "ghs_thetoken"
	var got atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		http.Error(w, "no such token "+token, http.StatusForbidden)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSL_CAINFO", ca)
	t.Setenv("GIT_TRACE_CURL", "1")
	t.Setenv("GIT_CURL_VERBOSE", "1")
	t.Setenv("no_proxy", "127.0.0.1")
	r, err := runner.NewRepo(runner.RepoConfig{
		Dir: t.TempDir(), URL: srv.URL + "/o/r", Token: runner.FixedToken(token), AuthorName: "Agent", AuthorEmail: "agent@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = r.Prepare(t.Context(), t.TempDir(), task)
	if err == nil {
		t.Fatal("a refused clone worked")
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	if got.Load() != "Basic "+basic {
		t.Errorf("GitHub was sent %q", got.Load())
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), basic) {
		t.Errorf("the error shows the token: %v", err)
	}
}

func TestSaveRefusesWhatIsNoBundle(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	whole, err := os.ReadFile(export(t, ws, base))
	if err != nil {
		t.Fatal(err)
	}
	sh(t, ws, "branch", "elsewhere")
	other, err := os.ReadFile(bundle(t, ws, "refs/heads/elsewhere", "--not", base+"^@"))
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"nothing": "", "text": "hello\n", "cut off": string(whole[:len(whole)-30]),
		"a header alone": "# v2 git bundle\n" + strings.Repeat("a", 40) + " refs/heads/" + task + "\n\n",
		"another branch": string(other), "a partial clone": "# v3 git bundle\n@filter=blob:none\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "b")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			var re *runner.RefusedError
			if _, err := o.repo.Save(t.Context(), task, path); !errors.As(err, &re) {
				t.Errorf("got %v, want a refusal", err)
			}
		})
	}
}

// TestSaveTakesOnlyExpectedRefs has the bundle carry refs that would move the
// default branch and the runner's own.
func TestSaveTakesOnlyExpectedRefs(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	for _, ref := range []string{"refs/heads/main", "refs/remotes/origin/main", "refs/worklode/pushed/" + task, "refs/tags/v1"} {
		sh(t, ws, "update-ref", ref, "HEAD")
	}
	dir := o.bareDir(t)
	r := o.open(dir)
	if err := r.Prepare(t.Context(), t.TempDir(), task); err != nil {
		t.Fatal(err)
	}
	save(t, r, bundle(t, ws, "refs/heads/"+task, "refs/heads/main", "refs/remotes/origin/main", "refs/worklode/pushed/"+task, "refs/tags/v1", "--not", base+"^@"))
	got := sh(t, dir, "for-each-ref", "--format=%(refname)")
	if want := "refs/remotes/origin/HEAD\nrefs/remotes/origin/main\nrefs/worklode/begun/" + task + "\nrefs/worklode/work/" + task; got != want {
		t.Errorf("the runner's repository has\n%s\nwant\n%s", got, want)
	}
	// Where the report says that the work is, a person finds it.
	at, refs, _ := strings.Cut(r.Whereabouts(task), ", ")
	if got, want := sh(t, t.TempDir(), "ls-remote", at, refs), sh(t, dir, "rev-parse", "refs/worklode/work/"+task)+"\trefs/worklode/work/"+task; !strings.Contains(got, want) {
		t.Errorf("%s has %q, want %q", r.Whereabouts(task), got, want)
	}
	if got := sh(t, dir, "rev-parse", "refs/remotes/origin/main"); got != base {
		t.Errorf("the bundle moved the default branch to %s", got)
	}
}

// TestSaveKeepsBothSides has the agent throw a commit and some files away.
func TestSaveKeepsBothSides(t *testing.T) {
	o := newOrigin(t)
	dir := o.bareDir(t)
	r := o.open(dir)
	ws, base := o.workspace(r)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	write(t, ws, "loose.txt", "loose\n")
	first := save(t, r, export(t, ws, base))
	sh(t, ws, "reset", "--quiet", "--hard", base)
	os.Remove(filepath.Join(ws, "loose.txt"))
	write(t, ws, "c.txt", "c\n")
	commit(t, ws, "Add c")
	second := save(t, r, export(t, ws, base))
	if second.Snapshot != "" {
		t.Errorf("the snapshot is still there: %+v", second)
	}
	kept := sh(t, dir, "for-each-ref", "--format=%(objectname)", "refs/worklode/kept/"+task+"/")
	for _, sha := range []string{first.SHA, first.Snapshot} {
		if !strings.Contains(kept, sha) {
			t.Errorf("%s is not kept; kept are\n%s", sha, kept)
		}
	}
}

func TestDiffReadsEveryKindOfChange(t *testing.T) {
	o := newOrigin(t)
	o.push("main", map[string]string{"old name.go": strings.Repeat("a line that stays\n", 20), "gone.txt": "--- a/x\n+++ b/x\n", "run.sh": "x\n", "kind": "text\n", "picture": "\x00a", "was run.sh": "x\n"})
	ws, base := o.workspace(o.repo)
	write(t, ws, "picture", "\x00b")
	write(t, ws, "was run.sh", "y\n")
	write(t, ws, "z/new.sh", "x\n")
	if err := os.Chmod(filepath.Join(ws, "z/new.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, ws, "mv", "old name.go", "nýtt navn.go")
	os.Remove(filepath.Join(ws, "gone.txt"))
	os.Remove(filepath.Join(ws, "kind"))
	if err := os.Symlink("run.sh", filepath.Join(ws, "kind")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(ws, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "z/new.txt", "diff --git a/x b/x\n@@ no hunk\n")
	write(t, ws, "z/bin", "\x00\x01")
	commit(t, ws, "Everything")
	save(t, o.repo, export(t, ws, base))
	d, err := o.repo.Diff(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range d.Files {
		l := fmt.Sprintf("%s %s<%s +%q -%q", f.Status, f.Path, f.OldPath, f.Added, f.Removed)
		if f.Binary {
			l += " binary"
		}
		if f.Mode != "" {
			l += " " + f.Mode
		}
		got = append(got, l)
	}
	want := []string{
		`D gone.txt< +[] -["--- a/x" "+++ b/x"]`,
		`M kind< +["run.sh"] -["text"] 120000`,
		`R nýtt navn.go<old name.go +[] -[]`,
		`M picture< +[] -[] binary`,
		`M run.sh< +[] -[] 100755`,
		`M was run.sh< +["y"] -["x"]`,
		`A z/bin< +[] -[] binary`,
		`A z/new.sh< +["x"] -[] 100755`,
		`A z/new.txt< +["diff --git a/x b/x" "@@ no hunk"] -[]`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestDiffReadsWholeFiles is about the text of a changed file before and after,
// which the rules parse.
func TestDiffReadsWholeFiles(t *testing.T) {
	o := newOrigin(t)
	long := strings.Repeat("a line that stays\n", 20)
	o.push("main", map[string]string{
		".gitattributes": "*.gen -diff\n*.go text eol=crlf\n", "old name.go": long, "gone.go": "package gone\n", "a.gen": "one\n", "kind": "text\n",
		"latin": "caf\xe9\n", "zero": "\x00a", "same.go": "package same\n", "empty": "",
	})
	ws, base := o.workspace(o.repo)
	o.push("main", map[string]string{"gone.go": "package later\n"}) // main has gone on
	sh(t, ws, "config", "core.autocrlf", "false")
	sh(t, ws, "mv", "old name.go", "new\"name.go")
	write(t, ws, "new\"name.go", long+"and one more")
	os.Remove(filepath.Join(ws, "gone.go"))
	write(t, ws, "a.gen", "two\n")
	os.Remove(filepath.Join(ws, "kind"))
	if err := os.Symlink("zero", filepath.Join(ws, "kind")); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "latin", "cafe\n")
	write(t, ws, "zero", "a")
	write(t, ws, "empty", "full\n")
	write(t, ws, "fresh.go", "package fresh\n")
	write(t, ws, "copy.go", "package fresh\n")
	write(t, ws, "nothing", "")
	write(t, ws, "huge.go", strings.Repeat("x", 4<<20+1))
	write(t, ws, "large.go", strings.Repeat("x", 4<<20))
	if err := os.Chmod(filepath.Join(ws, "same.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit(t, ws, "Everything")
	save(t, o.repo, export(t, ws, base))
	d, err := o.repo.Diff(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	type texts struct {
		old, now string
		whole    bool
	}
	want := map[string]texts{
		"new\"name.go": {long, long + "and one more", true}, "gone.go": {"package gone\n", "", true}, "a.gen": {"one\n", "two\n", true},
		"kind": {}, "latin": {}, "zero": {}, "empty": {"", "full\n", true}, "nothing": {"", "", true},
		"fresh.go": {"", "package fresh\n", true}, "copy.go": {"", "package fresh\n", true}, "same.go": {"package same\n", "package same\n", true},
		"huge.go": {}, "large.go": {"", strings.Repeat("x", 4<<20), true},
	}
	for _, f := range d.Files {
		w, ok := want[f.Path]
		if !ok || w != (texts{f.Old, f.New, f.Whole}) {
			t.Errorf("%s (known %t): whole %t, %.40q, %.40q", f.Path, ok, f.Whole, f.Old, f.New)
		}
		delete(want, f.Path)
	}
	if len(want) != 0 {
		t.Errorf("not in the diff: %v", slices.Sorted(maps.Keys(want)))
	}
}

// TestDiffReadsUpToALimit reads no more of one change than fits in memory.
func TestDiffReadsUpToALimit(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	for i := range 20 {
		write(t, ws, fmt.Sprintf("f%02d.go", i), strings.Repeat(string(rune('a'+i)), 4<<20))
	}
	commit(t, ws, "A lot")
	save(t, o.repo, export(t, ws, base))
	d, err := o.repo.Diff(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	whole := 0
	for _, f := range d.Files {
		if f.Whole {
			whole++
		} else if f.New != "" {
			t.Errorf("%s has text and is not whole", f.Path)
		}
	}
	if len(d.Files) != 20 || whole != 16 {
		t.Errorf("%d of %d files are whole", whole, len(d.Files))
	}
}

// TestFilesAreTheDefaultBranchs reads the files that say what a sandbox may
// fetch, while the task's own branch says something else.
func TestFilesAreTheDefaultBranchs(t *testing.T) {
	o := newOrigin(t)
	o.push("main", map[string]string{"go.sum": "one\n", "web/deep/go.sum": "deep\n", "same/go.sum": "same\n", "go.mod": "x\n"})
	ws, base := o.workspace(o.repo)
	write(t, ws, "go.sum", "evil\n")
	write(t, ws, "evil/go.sum", "evil\n")
	commit(t, ws, "Name another package")
	save(t, o.repo, export(t, ws, base))
	o.push("main", map[string]string{"go.sum": "two\n", "web/deep/go.sum": "deeper\n", "new/go.sum": "new\n"})
	read := func(r *runner.GitRepo, branch string) string {
		t.Helper()
		files, err := r.Files(t.Context(), branch, func(p string) bool { return filepath.Base(p) == "go.sum" })
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range files {
			got = append(got, f.Path+"="+strings.TrimSpace(f.Text))
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	const before, after = "go.sum=one", "go.sum=two new/go.sum=new"
	if got := read(o.repo, task); got != before+" same/go.sum=same web/deep/go.sum=deep" {
		t.Errorf("before a fetch: %s", got)
	}
	fresh := o.open(o.bareDir(t)) // it has the newest default branch
	if got := read(fresh, ""); got != after+" same/go.sum=same web/deep/go.sum=deeper" {
		t.Errorf("without a branch: %s", got)
	}
	// Another task fetches, and this one still needs what it started from.
	fetch := func() { _, _ = o.repo.Rebase(t.Context(), "WL-9-nothing") }
	fetch()
	if err := o.repo.Prepare(t.Context(), t.TempDir(), "WL-8-other"); err != nil {
		t.Fatal(err)
	}
	if got := read(o.repo, task); got != before+" "+after+" same/go.sum=same web/deep/go.sum=deep web/deep/go.sum=deeper" {
		t.Errorf("from both commits: %s", got)
	}
	// So does one whose agent has saved nothing yet.
	o.push("main", map[string]string{"go.sum": "three\n"})
	fetch()
	if got := read(o.repo, "WL-8-other"); !strings.Contains(got, "go.sum=two") || !strings.Contains(got, "go.sum=three") {
		t.Errorf("before the first copy: %s", got)
	}
}

func TestFilesHaveALimit(t *testing.T) {
	o := newOrigin(t)
	o.push("main", map[string]string{"go.sum": strings.Repeat("x", 16<<20+1)})
	_, err := o.repo.Files(t.Context(), "", func(p string) bool { return p == "go.sum" })
	if err == nil || !strings.Contains(err.Error(), "go.sum") {
		t.Errorf("got %v", err)
	}
}

func TestBranchesTheRunnerNeverWrites(t *testing.T) {
	o := newOrigin(t)
	for _, b := range []string{"main", "-x", "a..b", runner.SavedPrefix + "x"} {
		if err := o.repo.Prepare(context.Background(), t.TempDir(), b); err == nil {
			t.Errorf("%q was taken as a task's branch", b)
		}
	}
}

// TestFileIsTheDefaultBranchs reads a file that decides what a sandbox may
// reach, while a task's branch says something else.
func TestFileIsTheDefaultBranchs(t *testing.T) {
	const name = ".worklode/egress.txt"
	o := newOrigin(t)
	if _, ok, err := o.repo.File(t.Context(), name); ok || err != nil {
		t.Errorf("without the file: %t, %v", ok, err)
	}
	o.push("main", map[string]string{name: "example.com\n", "code/x": "x"})
	r := o.open(o.bareDir(t))
	ws, base := o.workspace(r)
	write(t, ws, name, "evil.example\n")
	commit(t, ws, "Reach further")
	save(t, r, export(t, ws, base))
	if text, ok, err := r.File(t.Context(), name); text != "example.com\n" || !ok || err != nil {
		t.Errorf("got %q, %t, %v", text, ok, err)
	}
	if _, _, err := r.File(t.Context(), "code"); err == nil {
		t.Error("a directory was read as a file")
	}
	if got, err := r.DefaultBranch(t.Context()); got != "main" || err != nil {
		t.Errorf("the default branch is %q, %v", got, err)
	}
}
