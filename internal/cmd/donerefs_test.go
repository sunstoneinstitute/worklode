package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestDoneDeclarationCommands drives WL-REQ-1615's four commands against a real
// server: the task flags store a list, NULL and {}, and the project field
// replaces its list.
func TestDoneDeclarationCommands(t *testing.T) {
	st, c := testServer(t, api.Config{}, nil)
	ctx := context.Background()
	if err := st.CreateProject(ctx, "proj", "Proj", "PROJ"); err != nil {
		t.Fatal(err)
	}
	task := createTaskInState(t, st, c, "fixture", "ready")
	del, _, err := c.CreateDeliverable(ctx, "proj", model.CreateDeliverableInput{Name: "Dataset"})
	if err != nil {
		t.Fatal(err)
	}

	stored := func() []string {
		t.Helper()
		got, err := st.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Deliverables
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := runLode(t, args...)
		if err != nil {
			t.Fatalf("lode %v: %v\n%s", args, err, out)
		}
		return out
	}

	run("task", "edit", task.ID, "--deliverable", "merge", "--deliverable", del.ID)
	if got := stored(); !reflect.DeepEqual(got, []string{"merge", del.ID}) {
		t.Errorf("--deliverable twice stored %#v", got)
	}
	if out := run("task", "show", task.ID); !strings.Contains(out, "deliverables: merge, "+del.ID) {
		t.Errorf("task show does not name the override:\n%s", out)
	}
	run("task", "edit", task.ID, "--priority", "low")
	if got := stored(); !reflect.DeepEqual(got, []string{"merge", del.ID}) {
		t.Errorf("an unrelated edit changed the declaration to %#v", got)
	}
	run("task", "edit", task.ID, "--deliverable", "manual")
	if got := stored(); !reflect.DeepEqual(got, []string{"manual"}) {
		t.Errorf("--deliverable did not replace the list: %#v", got)
	}
	run("task", "edit", task.ID, "--deliverable-none")
	if got := stored(); got == nil || len(got) != 0 {
		t.Errorf("--deliverable-none stored %#v, want an empty list", got)
	}
	if out := run("task", "brief", task.ID); strings.Contains(out, "done when:") {
		t.Errorf("brief of a task that declares nothing:\n%s", out)
	}
	run("task", "edit", task.ID, "--deliverable-inherit")
	if got := stored(); got != nil {
		t.Errorf("--deliverable-inherit stored %#v, want nil", got)
	}
	if out := run("task", "show", task.ID); strings.Contains(out, "deliverables:") {
		t.Errorf("task show of an inheriting task names a declaration:\n%s", out)
	}

	if out := run("project", "set", "default-deliverables", "proj"); strings.TrimSpace(out) != "default deliverables: (none)" {
		t.Errorf("project set default-deliverables without refs printed %q", out)
	}
	if out := run("project", "show", "--project", "proj"); strings.Contains(out, "default deliverables") {
		t.Errorf("project show of a project that declares nothing:\n%s", out)
	}
	if out := run("project", "set", "default-deliverables", del.ID, "merge", "proj"); strings.TrimSpace(out) != "default deliverables: "+del.ID+", merge" {
		t.Errorf("project set default-deliverables printed %q", out)
	}
	if out := run("task", "brief", task.ID); !strings.Contains(out, "done when:\n  Dataset (deliverable "+del.ID+")") {
		t.Errorf("brief does not show the project default:\n%s", out)
	}
	if out := run("project", "show", "--project", "proj"); !strings.Contains(out, "default deliverables: "+del.ID+", merge") {
		t.Errorf("project show:\n%s", out)
	}
	var p model.Project
	if err := json.Unmarshal([]byte(run("project", "set", "default-deliverables", "proj", "--json")), &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultDeliverables == nil || len(p.DefaultDeliverables) != 0 {
		t.Errorf("no refs left %#v, want an empty list", p.DefaultDeliverables)
	}
	if out, err := runLode(t, "project", "set", "default-deliverables", "review", "proj"); err == nil || !strings.Contains(out+err.Error(), `"review"`) {
		t.Errorf("an unknown reference = %v, %s", err, out)
	}
}

// TestTaskEditDeliverableFlagsExclude: two of the three flags contradict each
// other, and the command says so before it calls the server.
func TestTaskEditDeliverableFlagsExclude(t *testing.T) {
	t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
	for _, flags := range [][]string{
		{"--deliverable", "merge", "--deliverable-none"},
		{"--deliverable", "merge", "--deliverable-inherit"},
		{"--deliverable-none", "--deliverable-inherit"},
	} {
		_, err := runLode(t, append([]string{"task", "edit", "WL-1"}, flags...)...)
		if err == nil || !strings.Contains(err.Error(), "none of the others can be") {
			t.Errorf("%v = %v, want a mutual exclusion error", flags, err)
		}
	}
}

// doneFixture is a project that maps org/widgets, so its tasks declare merge,
// and a clone of that repo on main.
type doneFixture struct {
	t    *testing.T
	st   *store.Store
	c    *cli.Client
	root string
}

func newDoneFixture(t *testing.T) *doneFixture { return doneFixtureOn(t, nil) }

// doneFixtureOn is newDoneFixture with the server's handler wrapped.
func doneFixtureOn(t *testing.T, wrap func(http.Handler) http.Handler) *doneFixture {
	t.Helper()
	st, c := testServer(t, api.Config{}, wrap)
	ctx := context.Background()
	if err := st.CreateProject(ctx, "proj", "Proj", "PROJ"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRepo(ctx, "proj", "org/widgets"); err != nil {
		t.Fatal(err)
	}
	root := initGitRepo(t)
	gitIn(t, root, "branch", "-M", "main")
	gitIn(t, root, "config", "extensions.worktreeConfig", "true") // as lode install sets
	addOrigin(t, root, "git@github.com:org/widgets.git")
	return &doneFixture{t: t, st: st, c: c, root: root}
}

// claim creates and claims a task and commits work on its branch in a linked
// worktree, the directory the test then runs in.
func (f *doneFixture) claim(title string) (id, branch string) {
	f.t.Helper()
	ctx := context.Background()
	task := createTaskInState(f.t, f.st, f.c, title, "ready")
	claim, _, err := f.c.ClaimTask(ctx, task.ID, "host:/"+task.ID, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	dir := linkedWorktree(f.t, f.root, claim.Branch)
	// Two commits, so a squash matches neither.
	writeFile(f.t, dir, "start.txt", task.ID+"\n")
	gitIn(f.t, dir, "add", ".")
	gitIn(f.t, dir, "commit", "-m", "start")
	writeFile(f.t, dir, task.ID+".txt", "work\n")
	gitIn(f.t, dir, "add", ".")
	gitIn(f.t, dir, "commit", "-m", "work")
	f.t.Chdir(dir)
	return task.ID, claim.Branch
}

func (f *doneFixture) commits(id string) []string {
	f.t.Helper()
	rows, err := f.st.DBForTests().Query(`SELECT source || ' ' || repo || ' ' || sha FROM task_commits WHERE task_id = $1`, id)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// closed asserts the close happened whatever the check found: the state, and
// the lease ended with it (WL-REQ-136).
func (f *doneFixture) closed(id, state string) {
	f.t.Helper()
	got, err := f.st.GetTask(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	if got.State != state {
		f.t.Errorf("%s state = %q, want %q", id, got.State, state)
	}
	if _, err := f.st.ActiveLease(context.Background(), id); !errors.Is(err, store.ErrNotFound) {
		f.t.Errorf("%s still has a lease after the close (err %v)", id, err)
	}
}

// setState runs `lode task set state` with stdout and stderr kept apart.
func setState(t *testing.T, state, id string, flags ...string) (stdout, stderr string) {
	t.Helper()
	root := newRootCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"task", "set", "state", state, id}, flags...))
	if err := root.Execute(); err != nil {
		t.Fatalf("set state %s %s: %v\n%s", state, id, err, errOut.String())
	}
	return out.String(), errOut.String()
}

func TestCloseReportsLandedMerge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		land   func(t *testing.T, root, branch string)
		target string
	}{
		{"on local main", func(t *testing.T, root, branch string) {
			gitIn(t, root, "merge", "--no-ff", "-m", "merge", branch)
		}, "main"},
		{"squashed on local main", func(t *testing.T, root, branch string) {
			gitIn(t, root, "merge", "--squash", branch)
			gitIn(t, root, "commit", "-m", "squash")
		}, "main"},
		{"only on origin, local main behind", func(t *testing.T, root, branch string) {
			gitIn(t, root, "update-ref", "refs/remotes/origin/main", branch)
		}, "origin/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDoneFixture(t)
			id, branch := f.claim("Land it")
			tc.land(t, f.root, branch)

			_, stderr := setState(t, "merged", id)
			if stderr != "" {
				t.Errorf("stderr = %q, want none for a merge that was found", stderr)
			}
			f.closed(id, "merged")
			want := []string{"local_merge org/widgets " + gitIn(t, f.root, "rev-parse", tc.target)}
			if got := f.commits(id); !reflect.DeepEqual(got, want) {
				t.Errorf("task_commits = %v, want %v", got, want)
			}
		})
	}
}

// A merge whose commit is already deployed carries the task past merged, and
// the command prints where it ended up.
func TestCloseShowsStateAfterMergeReport(t *testing.T) {
	f := newDoneFixture(t)
	id, branch := f.claim("Already deployed")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	sha := gitIn(t, f.root, "rev-parse", "main")
	if _, _, err := f.st.RecordEvent(context.Background(), "system", "deployed", "test.deploy", nil,
		func(tx *sql.Tx, _ int64) error {
			mainID, err := store.AppendMainCommit(tx, "org/widgets", sha, f.st.Now())
			if err != nil {
				return err
			}
			return store.BumpEnvDeployGH(tx, f.st.Now(), "org/widgets", "dev", mainID)
		}); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := setState(t, "merged", id, "--json")
	var got model.Task
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not one task: %v\n%s", err, stdout)
	}
	if got.ID != id || got.State != "deployed_dev" || stderr != "" {
		t.Errorf("printed %s in %q, stderr %q; want %s in deployed_dev", got.ID, got.State, stderr, id)
	}
	f.closed(id, "deployed_dev")
}

// The close ends a token scoped to its task (WL-REQ-48), so the merge has to go
// with it.
func TestCloseWithTaskTokenRecordsMerge(t *testing.T) {
	f := newDoneFixture(t)
	id, branch := f.claim("Land it")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	tok, _, err := f.c.MintTaskToken(context.Background(), id, model.TaskTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LODE_TOKEN", tok.Token)
	stdout, stderr := setState(t, "merged", id, "--json")
	var got model.SetTaskStateResult
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if stderr != "" || got.ID != id || got.Merge == nil || got.Merge.Result != "advanced" {
		t.Errorf("close printed %s, stderr %q", stdout, stderr)
	}
	f.closed(id, "merged")
	want := []string{"local_merge org/widgets " + gitIn(t, f.root, "rev-parse", "main")}
	if got := f.commits(id); !reflect.DeepEqual(got, want) {
		t.Errorf("task_commits = %v, want %v", got, want)
	}
}

// A server from before the merge field refuses it. The close then goes without,
// and the merge is reported after it, which a task token no longer can.
func TestCloseOnServerWithoutMergeField(t *testing.T) {
	refused := 0
	f := doneFixtureOn(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/state") {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if strings.Contains(string(body), `"merge":`) {
					refused++
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"error": "invalid JSON body: json: unknown field \"merge\""}`)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	id, branch := f.claim("Land it")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	if _, stderr := setState(t, "merged", id); stderr != "" {
		t.Errorf("stderr = %q, want none", stderr)
	}
	f.closed(id, "merged")
	if got := f.commits(id); len(got) != 1 || refused != 1 {
		t.Errorf("task_commits = %v after %d refusals, want the merge reported on its own", got, refused)
	}

	id, branch = f.claim("Land it with a task token")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	tok, _, err := f.c.MintTaskToken(context.Background(), id, model.TaskTokenInput{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LODE_TOKEN", tok.Token)
	if _, stderr := setState(t, "merged", id); !strings.Contains(stderr, "is on main, but the merge was not recorded on "+id+": server error (401)") {
		t.Errorf("stderr = %q, want it to say the merge was not recorded", stderr)
	}
	f.closed(id, "merged")
}

func TestCloseWarnsWithoutMerge(t *testing.T) {
	f := newDoneFixture(t)

	id, branch := f.claim("Not landed")
	stdout, stderr := setState(t, "merged", id, "--json")
	for _, want := range []string{"warning: ", branch, "found on main in this clone", "lode task reopen " + id} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr misses %q:\n%s", want, stderr)
		}
	}
	if !json.Valid([]byte(stdout)) {
		t.Errorf("--json stdout is not JSON:\n%s", stdout)
	}
	f.closed(id, "merged")
	if got := f.commits(id); got != nil {
		t.Errorf("an unlanded branch was reported: %v", got)
	}

	// Where nothing can be looked at, the warning says that instead.
	unchecked := func(name, why string) {
		t.Helper()
		task := createTaskInState(t, f.st, f.c, name, "ready")
		_, stderr := setState(t, "merged", task.ID)
		if !strings.Contains(stderr, "without checking") || !strings.Contains(stderr, why) {
			t.Errorf("%s: stderr = %q, want it to say %q", name, stderr, why)
		}
		f.closed(task.ID, "merged")
	}
	unchecked("no branch", "this clone has no branch PROJ-")
	t.Chdir(t.TempDir())
	unchecked("no repo", "not a git repo")

	// The hosted lode tool runs on the server, whose own directory says nothing.
	id, _ = f.claim("Closed over MCP")
	r := runRemote(t, f.c, "proj", "PROJ", "", "task", "set", "state", "merged", id)
	if r.err != nil || !strings.Contains(r.stderr, "only lode run in a clone") {
		t.Errorf("remote close = %v, stderr %q", r.err, r.stderr)
	}
	f.closed(id, "merged")

	// Landed, but the clone cannot name its repo.
	id, branch = f.claim("No origin")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	gitIn(t, f.root, "remote", "remove", "origin")
	if _, stderr := setState(t, "merged", id); !strings.Contains(stderr, "is on main, but the merge was not recorded") {
		t.Errorf("stderr = %q, want it to say the merge was not recorded", stderr)
	}
	f.closed(id, "merged")

	// Landed in a fork of the project's repo.
	id, branch = f.claim("Fork")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	addOrigin(t, f.root, "git@github.com:fork/widgets.git")
	if _, stderr := setState(t, "merged", id); !strings.Contains(stderr, "not recorded on "+id+": its project does not map fork/widgets") {
		t.Errorf("stderr = %q, want it to name the unmapped repo", stderr)
	}
	f.closed(id, "merged")
	if got := f.commits(id); got != nil {
		t.Errorf("a fork's merge was recorded: %v", got)
	}
}

func TestCloseByDeclaration(t *testing.T) {
	f := newDoneFixture(t)
	ctx := context.Background()
	deliverable := func(name string) string {
		t.Helper()
		d, _, err := f.c.CreateDeliverable(ctx, "proj", model.CreateDeliverableInput{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	silent, reported := deliverable("Dataset"), deliverable("Report")
	if _, _, err := f.c.ReportDeliverable(ctx, reported, model.ReportDeliverableInput{State: "published"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		edit []string
		want string
	}{
		{"manual", []string{"--deliverable", "manual"}, ""},
		{"nothing declared", []string{"--deliverable-none"}, ""},
		{"deliverables", []string{"--deliverable", silent, "--deliverable", reported},
			"warning: " + silent + " (Dataset) is unreported: nothing says it was produced. <task> is closed anyway. " +
				"If it was produced, run `lode deliverable report " + silent + " published`; if not, run `lode task reopen <task>`.\n" +
				reported + " (Report): published (user-reported)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.t = t
			id, branch := f.claim(tc.name)
			if out, err := runLode(t, append([]string{"task", "edit", id}, tc.edit...)...); err != nil {
				t.Fatalf("edit: %v\n%s", err, out)
			}
			gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
			want := strings.ReplaceAll(tc.want, "<task>", id)
			if _, stderr := setState(t, "merged", id); stderr != want {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
			f.closed(id, "merged")
			if got := f.commits(id); got != nil {
				t.Errorf("a task that does not declare merge was probed: %v", got)
			}
		})
	}
}

// Only the merged close checks. The later states stand in for deploy webhooks,
// complete is for work with no commit, and a refused close must record nothing.
func TestNoDoneCheckOnOtherWrites(t *testing.T) {
	f := newDoneFixture(t)
	id, branch := f.claim("Deployed by hand")
	walkTaskStates(t, f.st, id, "in_progress", "merged")
	gitIn(t, f.root, "merge", "--no-ff", "-m", "merge", branch)
	if _, stderr := setState(t, "deployed_dev", id); stderr != "" {
		t.Errorf("set state deployed_dev stderr = %q", stderr)
	}
	if out, err := runLode(t, "task", "set", "state", "merged", id); err == nil || strings.Contains(out, "warning") {
		t.Errorf("closing a delivered task = %v, %q; want the server's refusal alone", err, out)
	}
	if got := f.commits(id); got != nil {
		t.Errorf("reported %v", got)
	}

	id, _ = f.claim("Research")
	if out, err := runLode(t, "task", "complete", id); err != nil || strings.Contains(out, "warning") {
		t.Errorf("complete = %v, %q", err, out)
	}
}
