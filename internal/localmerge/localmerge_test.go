package localmerge

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type gitRepo struct {
	t    *testing.T
	root string
}

func (r *gitRepo) git(args ...string) string {
	r.t.Helper()
	c := exec.Command("git", append([]string{"-C", r.root, "-c", "commit.gpgsign=false"}, args...)...)
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := c.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *gitRepo) commit(name, content, msg string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.root, name), []byte(content), 0o644); err != nil {
		r.t.Fatalf("write %s: %v", name, err)
	}
	r.git("add", name)
	r.git("commit", "-m", msg)
}

const branch = "WL-1-task"

// newRepos returns a main clone on main and a linked worktree checked out on
// the task branch, freshly cut from main. Every check runs from the worktree,
// where HEAD is the task branch and never the target.
func newRepos(t *testing.T) (main, task *gitRepo) {
	t.Helper()
	main = &gitRepo{t: t, root: t.TempDir()}
	main.git("-c", "init.defaultBranch=main", "init")
	main.commit("README.md", "hello\n", "initial commit")
	task = &gitRepo{t: t, root: filepath.Join(t.TempDir(), "wt")}
	main.git("worktree", "add", "-b", branch, task.root)
	return main, task
}

func TestLanded(t *testing.T) {
	work := func(task *gitRepo) {
		task.commit("a.txt", "a\n", "first")
		task.commit("b.txt", "b\n", "second")
	}
	moveMain := func(main *gitRepo) { main.commit("other.txt", "other\n", "someone else") }

	cases := []struct {
		name  string
		setup func(main, task *gitRepo)
		want  bool
	}{
		{"merged", func(main, task *gitRepo) {
			work(task)
			main.git("merge", "--no-ff", "-m", "merge", branch)
		}, true},
		{"fast-forwarded", func(main, task *gitRepo) {
			work(task)
			main.git("merge", "--ff-only", branch)
		}, true},
		{"fast-forwarded, then main moved", func(main, task *gitRepo) {
			work(task)
			main.git("merge", "--ff-only", branch)
			moveMain(main)
		}, true},
		{"rebased in the worktree, then fast-forwarded", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
			task.git("rebase", "main")
			main.git("merge", "--ff-only", branch)
		}, true},
		{"replayed onto main", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
			main.git("cherry-pick", "main.."+branch)
		}, true},
		{"squashed", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
			main.git("merge", "--squash", branch)
			main.git("commit", "-m", "squash")
			main.commit("later.txt", "later\n", "after the squash")
		}, true},
		{"squashed after merging main into the branch", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
			task.git("merge", "--no-ff", "-m", "update", "main")
			main.git("merge", "--squash", branch)
			main.git("commit", "-m", "squash")
		}, true},
		{"unlanded", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
		}, false},
		{"partly replayed", func(main, task *gitRepo) {
			work(task)
			moveMain(main)
			main.git("cherry-pick", branch+"~1")
		}, false},
		{"fresh at main's tip", func(main, task *gitRepo) {}, false},
		{"fresh, main moved on", func(main, task *gitRepo) { moveMain(main) }, false},
		{"empty, rebased onto a moved main", func(main, task *gitRepo) {
			moveMain(main)
			task.git("rebase", "main")
		}, false},
		{"only a merge commit of its own", func(main, task *gitRepo) {
			moveMain(main)
			task.git("merge", "--no-ff", "-m", "update", "main")
		}, false},
		{"work reset away", func(main, task *gitRepo) {
			work(task)
			task.git("reset", "--hard", "main")
			moveMain(main)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			main, task := newRepos(t)
			tc.setup(main, task)
			if got := Landed(task.root, branch, "main", nil); got != tc.want {
				t.Fatalf("Landed = %v, want %v", got, tc.want)
			}
		})
	}
}

// A task worktree's local main is often stale or missing, so the target may
// be a remote-tracking ref.
func TestLandedOnRemoteTrackingRef(t *testing.T) {
	main, task := newRepos(t)
	task.commit("a.txt", "a\n", "first")
	if Landed(task.root, branch, "origin/main", nil) {
		t.Fatal("Landed = true against a ref that does not exist")
	}
	main.git("update-ref", "refs/remotes/origin/main", branch)
	if !Landed(task.root, branch, "origin/main", nil) {
		t.Fatal("Landed = false with the work on origin/main")
	}
	if Landed(task.root, branch, "main", nil) {
		t.Fatal("Landed = true on a local main without the work")
	}
}
