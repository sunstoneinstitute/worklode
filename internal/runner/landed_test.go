package runner_test

import (
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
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
			if _, err := repo.DropLanded(t.Context(), task, head, strings.Repeat("ab", 20)); err == nil {
				t.Error("it did not mind that the merge is not on the default branch")
			}
			if got, err := repo.SavedCopies(t.Context()); err != nil || len(got) != 3 {
				t.Fatalf("GitHub has the copies %q, %v", got, err)
			}
			for range 2 { // a kill may have come after the first time
				got, err := repo.DropLanded(t.Context(), task, head, merge)
				if err != nil {
					t.Fatal(err)
				}
				there := sh(t, o.url, "for-each-ref", "refs/heads/"+name) != ""
				if there != tc.stays || slices.Contains(got.More, name) != tc.stays || tc.stays && len(got.Gone) > 0 || len(got.Stuck) > 0 {
					t.Errorf("it says %+v, and it is there: %t", got, there)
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

// TestBranchWentOnAfterTheMerge has the task's own branch end in more than what
// merged, or in the same, or be gone, for a machine that made it and for one
// that has only GitHub.
func TestBranchWentOnAfterTheMerge(t *testing.T) {
	for _, tc := range []struct {
		what             string
		more, copy, gone bool
		want             []string
	}{
		{what: "as it merged"},
		{what: "deleted", gone: true},
		{what: "with more", more: true, want: []string{task}},
		{what: "with more, which a copy has too", more: true, copy: true, want: []string{runner.SavedPrefix + task}},
	} {
		for _, fresh := range []bool{false, true} {
			o := newOrigin(t)
			ws, base := o.workspace(o.repo)
			write(t, ws, "a.txt", "half\n")
			commit(t, ws, "Add a")
			write(t, ws, "a.txt", "1\n")
			commit(t, ws, "Mend a")
			head := save(t, o.repo, export(t, ws, base)).SHA
			if _, err := o.repo.Push(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			merge := o.land(head)
			if tc.more {
				write(t, ws, "b.txt", "1\n")
				commit(t, ws, "Add b")
				save(t, o.repo, export(t, ws, base))
				if _, err := o.repo.Push(t.Context(), task); err != nil {
					t.Fatal(err)
				}
			}
			if tc.copy {
				if _, err := o.repo.PushSaved(t.Context(), task); err != nil {
					t.Fatal(err)
				}
			}
			if tc.gone {
				sh(t, o.url, "update-ref", "-d", "refs/heads/"+task)
			}
			repo := o.repo
			if fresh {
				repo = o.open(o.bareDir(t))
			}
			got, err := repo.DropLanded(t.Context(), task, head, merge)
			if err != nil || !slices.Equal(got.More, tc.want) || len(got.Gone) > 0 {
				t.Errorf("%s, another machine: %t: %+v, %v", tc.what, fresh, got, err)
			}
			if there := sh(t, o.url, "for-each-ref", "refs/heads/"+task) != ""; there == tc.gone {
				t.Errorf("%s: the task's branch is there: %t", tc.what, there)
			}
		}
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

// TestSavedCopiesOnAnEmptyDirectory lists them before anything has been fetched.
func TestSavedCopiesOnAnEmptyDirectory(t *testing.T) {
	o := newOrigin(t)
	name := runner.SavedPrefix + "WL-70-other"
	o.copies(name)
	repo := o.open(filepath.Join(t.TempDir(), "state", "repos", "new.git"))
	if got, err := repo.SavedCopies(t.Context()); err != nil || !slices.Equal(got, []string{name}) {
		t.Errorf("GitHub has the copies %q, %v", got, err)
	}
}

// TestCopyThatMayNotBeDeleted is a refusal, which no other try changes.
func TestCopyThatMayNotBeDeleted(t *testing.T) {
	const name = runner.SavedPrefix + task
	land := func(t *testing.T, o *origin) (head, merge string) {
		ws, base := o.workspace(o.repo)
		write(t, ws, "a.txt", "1\n")
		commit(t, ws, "Add a")
		head = save(t, o.repo, export(t, ws, base)).SHA
		if _, err := o.repo.PushSaved(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		return head, o.land(head)
	}
	look := func(t *testing.T, o *origin, repo *runner.GitRepo, head, merge, why string) {
		t.Helper()
		got, err := repo.DropLanded(t.Context(), task, head, merge)
		if err != nil || !slices.Equal(got.Stuck, []string{name}) || len(got.Gone)+len(got.More) > 0 || got.Why != why {
			t.Errorf("it says %+v, %v", got, err)
		}
		if sh(t, o.url, "for-each-ref", "refs/heads/"+name) == "" {
			t.Error("the copy is gone")
		}
	}
	t.Run("a protected branch", func(t *testing.T) {
		o := newOrigin(t)
		head, merge := land(t, o)
		sh(t, o.url, "config", "receive.denyDeletes", "true")
		look(t, o, o.repo, head, merge, "deletion prohibited")
	})
	t.Run("a credential that may not", func(t *testing.T) {
		o := newOrigin(t)
		head, merge := land(t, o)
		away := false
		git := &cgi.Handler{Path: filepath.Join(sh(t, "", "--exec-path"), "git-http-backend"),
			Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(o.url), "GIT_HTTP_EXPORT_ALL=1"}}
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case !strings.Contains(r.URL.String(), "git-receive-pack"):
				git.ServeHTTP(w, r)
			case away:
				http.Error(w, "try again", http.StatusBadGateway)
			default:
				http.Error(w, "Permission to o/r.git denied to somebody.", http.StatusForbidden)
			}
		}))
		defer srv.Close()
		ca := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_SSL_CAINFO", ca)
		t.Setenv("no_proxy", "127.0.0.1")
		repo, err := runner.NewRepo(runner.RepoConfig{
			Dir: o.bare, URL: srv.URL + "/" + filepath.Base(o.url), Token: runner.FixedToken("ghs_x"), AuthorName: "Agent", AuthorEmail: "agent@example.com",
		})
		if err != nil {
			t.Fatal(err)
		}
		look(t, o, repo, head, merge, "its credential may not (403)")
		away = true
		if got, err := repo.DropLanded(t.Context(), task, head, merge); err == nil || len(got.Stuck) > 0 {
			t.Errorf("it takes GitHub being away for a refusal: %+v, %v", got, err)
		}
	})
}

// TestCopiesHoldNothingUp plays a night with trouble around old copies beside
// one without any: nothing else is done differently, or later.
func TestCopiesHoldNothingUp(t *testing.T) {
	old := runnertest.Branch("WL-11")
	play := func(fault string, refuse bool) *night {
		n := one(t, nil, good)
		n.remote.PushAs(old, runnertest.Commit{Msg: "Do it", Files: map[string]string{"old.txt": "done"}})
		if _, err := n.hub.OpenPullRequest(t.Context(), old, "Do it", "", runner.Own{}); err != nil {
			t.Fatal(err)
		}
		if fault != "" || refuse {
			n.remote.PushAs(runner.SavedPrefix+old, runnertest.Commit{Msg: "Begin", Files: map[string]string{"old.txt": "done"}})
		}
		n.hub.MergeAs(1)
		_ = n.clock.Sleep(t.Context(), 2*time.Hour)
		n.remote.NoDelete = refuse
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == fault && !(name == "repo.DropLanded" && n.calls.Count(name) > 1) { // the second is about its own task
				return runnertest.Fail
			}
			return runnertest.None
		}
		n.play()
		return n
	}
	// The questions about an old copy itself come on top. That GitHub is up is
	// not one of them.
	calls := func(n *night) []string {
		return slices.DeleteFunc(n.calls.Names(), func(name string) bool {
			return name == "repo.SavedCopies" || name == "repo.DropLanded" || name == "github.PullRequest" || name == "github.Deploy" || name == "state"
		})
	}
	quiet := play("", false)
	want := calls(quiet)
	for what, n := range map[string]*night{
		"they cannot be listed":   play("repo.SavedCopies", false),
		"one cannot be looked at": play("repo.DropLanded", false),
		"one may not be deleted":  play("", true),
	} {
		if got := calls(n); !slices.Equal(got, want) {
			at := 0
			for at < min(len(got), len(want)) && got[at] == want[at] {
				at++
			}
			t.Errorf("%s: from step %d on it did %q, and without that %q", what, at, got[at:min(at+9, len(got))], want[at:min(at+9, len(want))])
		}
		if a, b := n.attempt("WL-1"), quiet.attempt("WL-1"); !a.StartedAt.Equal(b.StartedAt) || a.State != model.AttemptLanded || !a.EndedAt.Equal(*b.EndedAt) {
			t.Errorf("%s: the task went from %s to %s, and without that from %s to %s", what, a.StartedAt, a.EndedAt, b.StartedAt, b.EndedAt)
		}
		names := n.calls.Names()
		if claim, list := slices.Index(names, "server.NextAttempt"), slices.Index(names, "repo.SavedCopies"); claim > list {
			t.Errorf("%s: the copies were listed before the first task was asked for", what)
		}
	}
}

// TestRefusedCopyIsNamedOnce asks a person to delete what the runner may not,
// and does not ask GitHub again.
func TestRefusedCopyIsNamedOnce(t *testing.T) {
	n := one(t, nil, good)
	n.remote.NoDelete = true
	branch, own := runnertest.Branch("WL-11"), runner.SavedPrefix+runnertest.Branch("WL-1")
	old := runner.SavedPrefix + branch
	n.remote.PushAs(own, runnertest.Commit{Msg: "Begin", Files: map[string]string{"first.txt": "1"}})
	n.remote.PushAs(old, runnertest.Commit{Msg: "Begin", Files: map[string]string{"old.txt": "done"}})
	n.remote.PushAs(branch, runnertest.Commit{Msg: "Do it", Files: map[string]string{"old.txt": "done"}})
	if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do it", "", runner.Own{}); err != nil {
		t.Fatal(err)
	}
	n.hub.MergeAs(1)
	_ = n.clock.Sleep(t.Context(), 2*time.Hour)
	n.until(func() bool { return n.said(old + " stays") })
	n.start()
	n.play2()
	a, end := n.attempt("WL-1"), n.server.Record().EndNote
	if want := "A person can delete " + own; a.State != model.AttemptLanded || strings.Count(a.Note, want) != 1 || strings.Contains(a.SavedAt, own) {
		t.Errorf("the task came to %s, %q, with its work at %q", a.State, a.Note, a.SavedAt)
	}
	if strings.Count(end, "A person can delete "+old+": all of it has landed") != 1 {
		t.Errorf("the run's note is %q", end)
	}
	if n.calls.Count("repo.DropLanded") != 2 || n.said("Trouble") {
		t.Errorf("it looked %d times\n%s", n.calls.Count("repo.DropLanded"), n.story())
	}
}

// TestCopiesOfTasksAPersonLanded are looked at once for each start.
func TestCopiesOfTasksAPersonLanded(t *testing.T) {
	n := one(t, nil, good)
	saved := func(task, text string) string { // a copy, and a pull request with a.txt in it
		branch := runnertest.Branch(task)
		n.remote.PushAs(runner.SavedPrefix+branch, runnertest.Commit{Msg: "Begin", Files: map[string]string{task: text}})
		n.remote.PushAs(branch, runnertest.Commit{Msg: "Do it", Files: map[string]string{task: "done"}})
		if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do it", "", runner.Own{}); err != nil {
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
