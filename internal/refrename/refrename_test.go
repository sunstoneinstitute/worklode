package refrename

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/inlineref"
)

var renames = inlineref.Renames{"WL-7": "WL-912"}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, file, content, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", file)
	git(t, dir, "commit", "-q", "-m", msg)
	return git(t, dir, "rev-parse", "HEAD")
}

// repo makes a clone of a bare remote with three commits on main, the second
// citing WL-7.
func repo(t *testing.T) (clone string, shas []string) {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", remote)
	clone = filepath.Join(root, "clone")
	git(t, root, "clone", "-q", remote, clone)
	git(t, clone, "checkout", "-q", "-b", "main")
	shas = append(shas, commit(t, clone, "a.md", "first\n", "start"))
	shas = append(shas, commit(t, clone, "b.md", "Needs WL-7 and `WL-7`.\n", "fix WL-7 (#3)"))
	shas = append(shas, commit(t, clone, "c.md", "third\n", "later"))
	git(t, clone, "push", "-q", "origin", "main")
	return clone, shas
}

func TestRewriteFiles(t *testing.T) {
	clone, _ := repo(t)
	got, err := RewriteFiles(clone, renames, true)
	if err != nil || len(got) != 1 || got[0].Path != "b.md" || got[0].Citations != 2 {
		t.Fatalf("dry run = %+v, %v", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(clone, "b.md")); !strings.Contains(string(b), "WL-7 and") {
		t.Fatalf("dry run wrote: %s", b)
	}
	if _, err := RewriteFiles(clone, renames, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(clone, "b.md")); string(b) != "Needs WL-912 and `WL-912`.\n" {
		t.Errorf("file = %q", b)
	}
}

// TestRewriteBranch: only the citing commit and its descendants change, the
// tree stays the same, and the push lands on the remote.
func TestRewriteBranch(t *testing.T) {
	clone, shas := repo(t)
	ctx := context.Background()
	res, err := RewriteBranch(ctx, clone, "origin", "main", renames, true)
	if err != nil || res.Commits != 1 || res.NewHead != "" {
		t.Fatalf("dry run = %+v, %v", res, err)
	}
	tree := git(t, clone, "rev-parse", "main^{tree}")
	res, err = RewriteBranch(ctx, clone, "origin", "main", renames, false)
	if err != nil || !res.Pushed || res.NewHead == res.OldHead {
		t.Fatalf("rewrite = %+v, %v", res, err)
	}
	if got := git(t, clone, "rev-parse", "main~2"); got != shas[0] {
		t.Errorf("first commit changed: %s != %s", got, shas[0])
	}
	if got := git(t, clone, "log", "-1", "--format=%s", "main~1"); got != "fix WL-912 (#3)" {
		t.Errorf("message = %q", got)
	}
	if got := git(t, clone, "rev-parse", "main^{tree}"); got != tree {
		t.Errorf("tree changed")
	}
	if got := git(t, clone, "ls-remote", "origin", "refs/heads/main"); !strings.HasPrefix(got, res.NewHead) {
		t.Errorf("remote = %q, want %s", got, res.NewHead)
	}
	if st := git(t, clone, "status", "--porcelain"); st != "" {
		t.Errorf("worktree dirty after rewrite: %q", st)
	}
}

func TestRewriteBranchRefusesDirty(t *testing.T) {
	clone, _ := repo(t)
	if err := os.WriteFile(filepath.Join(clone, "a.md"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RewriteBranch(context.Background(), clone, "origin", "main", renames, false); err != ErrDirty {
		t.Errorf("err = %v", err)
	}
}

func TestRewriteOpenPRs(t *testing.T) {
	var patched []string
	gh := func(_ context.Context, args ...string) ([]byte, error) {
		if args[2] == "GET" {
			return json.Marshal([]pull{{Number: 1, Title: "Fix WL-7", Body: "Closes WL-7."}, {Number: 2, Title: "Other", Body: "WL-70"}})
		}
		patched = append(patched, strings.Join(args, " "))
		return nil, nil
	}
	got, err := RewriteOpenPRs(context.Background(), gh, []string{"o/r"}, renames, false)
	if err != nil || len(got) != 1 || got[0].Number != 1 || got[0].Citations != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(patched) != 1 || !strings.Contains(patched[0], "title=Fix WL-912") || !strings.Contains(patched[0], "body=Closes WL-912.") {
		t.Errorf("patched = %v", patched)
	}
}
