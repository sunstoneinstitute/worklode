package runner_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// TestTakeUp makes what the branch on GitHub shows the work here, whatever the
// runner's own copy held, and only when that is the commit asked for.
func TestTakeUp(t *testing.T) {
	o := newOrigin(t)
	ws, base := o.workspace(o.repo)
	write(t, ws, "b.txt", "b\n")
	commit(t, ws, "Add b")
	first := save(t, o.repo, export(t, ws, base))
	if _, err := o.repo.Push(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	// Something is saved here that no pull request ever showed.
	write(t, ws, "c.txt", "c\n")
	commit(t, ws, "Add c")
	save(t, o.repo, export(t, ws, base))

	other := o.open(filepath.Join(t.TempDir(), "other.git"))
	for name, r := range map[string]*runner.GitRepo{"the same machine": o.repo, "another machine": other} {
		for range 2 {
			if err := r.TakeUp(t.Context(), task, first.SHA); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		d, err := r.Diff(t.Context(), task)
		if err != nil || len(d.Files) != 1 || d.Files[0].Path != "b.txt" {
			t.Errorf("%s: the change is %+v, %v", name, d.Files, err)
		}
		if sha, err := r.Push(t.Context(), task); err != nil || sha != first.SHA {
			t.Errorf("%s: it pushes %s, %v", name, sha, err)
		}
	}

	o.push("main", map[string]string{"d.txt": "d\n"})
	sha, err := other.Rebase(t.Context(), task)
	if err != nil || sha == first.SHA {
		t.Fatalf("rebase: %s, %v", sha, err)
	}
	if _, err := other.Push(t.Context(), task); err != nil {
		t.Errorf("push of the rebased change: %v", err)
	}
	if err := o.repo.TakeUp(t.Context(), task, first.SHA); !errors.Is(err, runner.ErrHeadMoved) {
		t.Errorf("the branch has moved, and it says %v", err)
	}
	if err := o.repo.TakeUp(t.Context(), task, sha); err != nil {
		t.Errorf("the commit another machine pushed: %v", err)
	}
	sh(t, o.url, "update-ref", "-d", "refs/heads/"+task)
	if err := o.repo.TakeUp(t.Context(), task, sha); !errors.Is(err, runner.ErrHeadMoved) {
		t.Errorf("the branch is gone, and it says %v", err)
	}
}
