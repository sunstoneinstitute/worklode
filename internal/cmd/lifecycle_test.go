package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/harness"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// lifecycleTestServer opens a fresh store, creates admin actor "alice" with a
// token, starts a real HTTP server, and points LODE_SERVER/LODE_TOKEN at it
// (the lifecycle commands build their own client via newAPIClient(), reading
// those env vars). Returns the store, for out-of-band setup, and a Client
// authenticated as alice for direct API calls the test needs outside the CLI.
func lifecycleTestServer(t *testing.T) (*store.Store, *cli.Client) {
	t.Helper()
	return testServer(t, api.Config{}, nil)
}

// testServer is lifecycleTestServer's body, parameterised for the fixtures
// that need a non-default api.Config or a handler wrapper (wrap may be nil).
func testServer(t *testing.T, cfg api.Config, wrap func(http.Handler) http.Handler) (*store.Store, *cli.Client) {
	t.Helper()
	st := store.OpenTestStore(t)
	ctx := context.Background()
	if err := st.CreateActor(ctx, "alice", "human", "Alice", true); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	token, err := st.CreateToken(ctx, "alice", "test token", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	h, _, err := api.NewServer(st, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	var handler http.Handler = h
	if wrap != nil {
		handler = wrap(h)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", token)
	// Run under Claude Code, every claim would otherwise link the developer's
	// own session (linkClaudeSession); tests that want that set it themselves.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")

	return st, cli.NewClient(cli.Config{ServerURL: ts.URL, Token: token})
}

// runLode executes a fresh command tree with args and returns its captured
// stdout and stderr.
func runLode(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runLodeIn(t, nil, args...)
}

// runLodeIn is runLode with in as the command's standard input.
func runLodeIn(t *testing.T, in io.Reader, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetErr(buf)
	if in != nil {
		root.SetIn(in)
	}
	root.SetArgs(args)
	err := root.Execute()
	return buf.String(), err
}

// initGitRepo creates a fresh git repo with one commit (so `git worktree add
// -b` has a commit to branch from) in a temp directory of its own.
func initGitRepo(t *testing.T) string {
	t.Helper()
	return initGitRepoInDir(t, t.TempDir())
}

// moveToReview transitions a task from in_progress to in_review directly via
// the store, simulating the PR-open transition the CLI has no command for
// (mirrors the identical helper in internal/cli/client_test.go).
func moveToReview(t *testing.T, st *store.Store, taskID string) {
	t.Helper()
	_, _, err := st.RecordEvent(context.Background(), "github", "to-review-"+taskID, "task.review", nil,
		func(tx *sql.Tx, eventID int64) error {
			return store.Transition(tx, st.Now(), taskID, "in_progress", "in_review", eventID)
		})
	if err != nil {
		t.Fatalf("move %s to in_review: %v", taskID, err)
	}
}

func createTestTask(t *testing.T, c *cli.Client, title string) model.Task {
	t.Helper()
	ctx := context.Background()
	task, _, err := c.CreateTask(ctx, model.CreateTaskInput{Project: "proj", Title: model.Markdown(title), Priority: "high", Kind: "feature"})
	if err != nil {
		t.Fatalf("create task %q: %v", title, err)
	}
	return task
}

func setupProject(t *testing.T, c *cli.Client) {
	t.Helper()
	if _, _, err := c.CreateProject(context.Background(), model.CreateProjectInput{ID: "proj", Name: "Project", Key: "PROJ"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
}

// --- lode work next --------------------------------------------------------

// testLayout is the default (.worktrees) layout, for tests that need to
// resolve a worktree path the way the commands under test do.
func testLayout(t *testing.T) worktree.Layout {
	t.Helper()
	l, err := worktree.NewLayout("")
	if err != nil {
		t.Fatalf("NewLayout: %v", err)
	}
	return l
}

func TestResolveWorktreeTaskRejectsNonWorktree(t *testing.T) {
	l, err := worktree.NewLayout("")
	if err != nil {
		t.Fatal(err)
	}
	// A real git repo root — worktree.Root succeeds, so this exercises the
	// ParseDir rejection (a plain repo root is not a Worklode worktree), not
	// the earlier worktree.Root failure a non-repo tempdir would hit instead.
	root := initGitRepo(t)
	_, _, err = resolveWorktreeTask(l, root, "lode task set state merged <id>")
	if err == nil {
		t.Fatal("resolveWorktreeTask accepted a non-worktree directory")
	}
	// The failure is about the checkout holding no task, and its way out is
	// naming one — not a lecture on the two resolution rules that just missed.
	for _, want := range []string{"not bound to a Worklode task", "lode task set state merged <id>", "lode work next [id]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestResolveWorktreeTaskOmitsTheByNameFormWhenAbsent covers the callers that
// have no explicit-id sibling: they pass "", and the failure must not offer a
// blank command line.
func TestResolveWorktreeTaskOmitsTheByNameFormWhenAbsent(t *testing.T) {
	l, err := worktree.NewLayout("")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = resolveWorktreeTask(l, initGitRepo(t), "")
	if err == nil {
		t.Fatal("resolveWorktreeTask accepted a non-worktree directory")
	}
	if strings.Contains(err.Error(), "say which task to act on") {
		t.Errorf("error %q offers a by-name form the caller does not have", err)
	}
	if !strings.Contains(err.Error(), "lode work next [id]") {
		t.Errorf("error %q drops the claim-a-task suggestion", err)
	}
}

func TestNextClaimsSpecificTaskAndSetsUpWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Fix the thing")

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}

	var result struct {
		Claimed  bool            `json:"claimed"`
		Worktree string          `json:"worktree"`
		Branch   string          `json:"branch"`
		Brief    json.RawMessage `json:"brief"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.Claimed {
		t.Fatalf("claimed = false, want true (output %s)", out)
	}
	wantBranch := task.ID + "-fix-the-thing"
	if result.Branch != wantBranch {
		t.Fatalf("branch = %q, want %q", result.Branch, wantBranch)
	}
	wantDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-fix-the-thing")
	if result.Worktree != wantDir {
		t.Fatalf("worktree = %q, want %q", result.Worktree, wantDir)
	}
	if info, err := os.Stat(wantDir); err != nil || !info.IsDir() {
		t.Fatalf("worktree dir %s does not exist: %v", wantDir, err)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "in_progress" {
		t.Fatalf("task state = %q, want in_progress", detail.State)
	}
	if detail.Lease == nil || detail.Lease.Worktree == "" {
		t.Fatalf("task lease = %+v, want a bound worktree", detail.Lease)
	}
	if _, statErr := os.Stat(detail.Lease.Worktree); statErr == nil {
		t.Fatalf("lease.Worktree = %q looks like a bare filesystem path, want <hostname>:<path>", detail.Lease.Worktree)
	}
}

// TestNextBranchesFromOriginDefault pins WL-623: the task branch is cut from
// origin/<default>, whatever the root checkout happens to have checked out.
// Before the fix `git worktree add -b` took the root's HEAD, so claiming after
// a run of merged sibling PRs — or from a checkout parked on a feature branch
// — silently gave the worktree a stale base. The remote here is a bare repo on
// disk, so the fetch is real but needs no network.
func TestNextBranchesFromOriginDefault(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Fresh base")

	root := initGitRepo(t)
	def := gitIn(t, root, "rev-parse", "--abbrev-ref", "HEAD")
	base := gitIn(t, root, "rev-parse", "HEAD")

	remote := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, root, "init", "--bare", remote)
	gitIn(t, root, "remote", "add", "origin", remote)
	gitIn(t, root, "push", "origin", def)
	gitIn(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+def)

	// A sibling PR lands on the default branch...
	if err := os.WriteFile(filepath.Join(root, "sibling.txt"), []byte("merged\n"), 0o644); err != nil {
		t.Fatalf("write sibling.txt: %v", err)
	}
	gitIn(t, root, "add", "sibling.txt")
	gitIn(t, root, "commit", "-m", "sibling PR")
	gitIn(t, root, "push", "origin", def)
	fresh := gitIn(t, root, "rev-parse", "HEAD")

	// ...and the root checkout knows nothing about it: its default branch is
	// back at base, it is standing on an unrelated feature branch, and even
	// the remote-tracking ref is gone, so only a fetch can recover it.
	gitIn(t, root, "checkout", "-B", def, base)
	gitIn(t, root, "checkout", "-b", "unrelated-feature")
	gitIn(t, root, "update-ref", "-d", "refs/remotes/origin/"+def)

	t.Chdir(root)
	out, err := runLode(t, "work", "next", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}

	wtDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-fresh-base")
	if got := gitIn(t, wtDir, "rev-parse", "HEAD"); got != fresh {
		t.Fatalf("worktree HEAD = %s, want origin/%s (%s); base was %s", got, def, fresh, base)
	}
}

// emptyBranchServer wraps a test server's handler so the claim endpoint's
// response always reports an empty branch, regardless of what the store
// actually rendered — the only way to exercise the "the server returned no
// branch" guard without a server that can genuinely misbehave that way.
func emptyBranchServer(t *testing.T) (*store.Store, *cli.Client) {
	t.Helper()
	return testServer(t, api.Config{}, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/claim") && !strings.HasSuffix(r.URL.Path, "/claim-next") {
				h.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			var generic map[string]json.RawMessage
			if err := json.Unmarshal(body, &generic); err == nil {
				if _, ok := generic["branch"]; ok {
					generic["branch"] = json.RawMessage(`""`)
				}
				if raw, ok := generic["task"]; ok {
					var task map[string]json.RawMessage
					if err := json.Unmarshal(raw, &task); err == nil {
						if _, ok := task["branch"]; ok {
							task["branch"] = json.RawMessage(`""`)
							if patched, err := json.Marshal(task); err == nil {
								generic["task"] = patched
							}
						}
					}
				}
				if patched, err := json.Marshal(generic); err == nil {
					body = patched
				}
			}
			for k, v := range rec.Header() {
				if k == "Content-Length" {
					continue
				}
				w.Header()[k] = v
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.WriteHeader(rec.Code)
			w.Write(body) //nolint:errcheck
		})
	})
}

// TestNextErrorsWhenServerReturnsEmptyBranch pins the fix for WL-179: `lode
// worktree next` must trust resp.Branch unconditionally and fail loudly when it is
// empty, rather than deriving a branch client-side that the server (with a
// different LODE_BRANCH_TEMPLATE) might disagree with. Exercises both the
// by-id claim path and the claim-next path.
func TestNextErrorsWhenServerReturnsEmptyBranch(t *testing.T) {
	for _, mode := range []string{"by-id", "claim-next"} {
		t.Run(mode, func(t *testing.T) {
			_, c := emptyBranchServer(t)
			setupProject(t, c)
			task := createTestTask(t, c, "Empty branch "+mode)

			root := initGitRepo(t)
			t.Chdir(root)

			var out string
			var err error
			if mode == "by-id" {
				out, err = runLode(t, "work", "next", task.ID)
			} else {
				out, err = runLode(t, "work", "next")
			}
			if err == nil {
				t.Fatalf("lode work next: err = nil, want error (output: %s)", out)
			}
			if !strings.Contains(err.Error(), "no branch") {
				t.Fatalf("error = %q, want it to mention the missing branch", err)
			}
			if dirExists(filepath.Join(root, worktree.DefaultBase)) {
				t.Fatalf("worktree base created despite the empty-branch error")
			}

			detail, _, getErr := c.GetTask(context.Background(), task.ID)
			if getErr != nil {
				t.Fatalf("get task: %v", getErr)
			}
			if detail.Lease != nil {
				t.Fatalf("task lease = %+v, want the claim rolled back", detail.Lease)
			}
		})
	}
}

// TestNextPrintsWorktreePathAsSoonAsCreated proves the worktree path is
// reported the moment the worktree exists, not only in the final summary
// after the brief fetch and secrets ceremony succeed — a later failure in
// those steps rolls the worktree back (rollbackClaim), and the operator
// needs to have already seen where it was.
func TestNextPrintsWorktreePathAsSoonAsCreated(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Early worktree print")

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", task.ID)
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}

	wantDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-early-worktree-print")
	earlyLine := "worktree: " + wantDir
	earlyIdx := strings.Index(out, earlyLine)
	if earlyIdx < 0 {
		t.Fatalf("output does not contain %q\noutput: %s", earlyLine, out)
	}
	claimedIdx := strings.Index(out, "claimed "+task.ID)
	if claimedIdx < 0 {
		t.Fatalf("output does not contain the claimed summary line\noutput: %s", out)
	}
	if earlyIdx > claimedIdx {
		t.Fatalf("worktree path printed at %d, want before the claimed summary at %d\noutput: %s", earlyIdx, claimedIdx, out)
	}
}

// TestNextHonorsConfiguredWorktreeDir proves `lode work next` resolves its layout
// from the repo-scoped worktree_dir (LODE_WORKTREE_DIR here, cheapest to set)
// rather than hardcoding worktree.DefaultBase — the one thing layoutFrom
// exists to do. It fails if layoutFrom ignores the configured value.
func TestNextHonorsConfiguredWorktreeDir(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Custom base")

	t.Setenv("LODE_WORKTREE_DIR", "custom-base")
	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}

	var result struct {
		Claimed  bool   `json:"claimed"`
		Worktree string `json:"worktree"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.Claimed {
		t.Fatalf("claimed = false, want true (output %s)", out)
	}
	wantDir := filepath.Join(root, "custom-base", task.ID+"-custom-base")
	if result.Worktree != wantDir {
		t.Fatalf("worktree = %q, want %q", result.Worktree, wantDir)
	}
	if info, err := os.Stat(wantDir); err != nil || !info.IsDir() {
		t.Fatalf("worktree dir %s does not exist: %v", wantDir, err)
	}
	if _, err := os.Stat(filepath.Join(root, worktree.DefaultBase)); err == nil {
		t.Fatalf("worktree also created under the default base %s; want only %s", worktree.DefaultBase, "custom-base")
	}
}

// templateTestServer is lifecycleTestServer with a non-default
// LODE_BRANCH_TEMPLATE, for tests that need the server to render nested
// branch names. Restores the process-global branch template on cleanup.
func templateTestServer(t *testing.T, tmpl string) *cli.Client {
	t.Helper()
	t.Cleanup(func() { store.SetBranchTemplate("") })
	_, c := testServer(t, api.Config{BranchTemplate: tmpl}, nil)
	return c
}

// dirExists reports whether path is an existing directory.
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// TestNextFlattensTemplateWorktree drives the full template → branch →
// Layout.Dir → ParseDir chain end to end (WL-REQ-269, WL-REQ-276), which is
// otherwise only proved by composing separate unit tests: a server configured
// with a "/"-containing LODE_BRANCH_TEMPLATE keeps the "/" in the BRANCH but
// gets a flat directory one level below the base, which the path guard then
// recognises as bound. `lode work next` from inside that worktree refusing with
// "already inside a worktree" is the guard proof — layoutFrom(cwd) resolved
// the base dir and ParseDir read the flattened name back to a task id.
func TestNextFlattensTemplateWorktree(t *testing.T) {
	c := templateTestServer(t, "team/{{ .id }}-{{ .slug }}")
	setupProject(t, c)
	task := createTestTask(t, c, "Nested template worktree")

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}
	var result struct {
		Claimed bool   `json:"claimed"`
		Branch  string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	wantBranch := "team/" + task.ID + "-nested-template-worktree"
	if result.Branch != wantBranch {
		t.Fatalf("branch = %q, want %q", result.Branch, wantBranch)
	}
	// Flat: the "/" is flattened to "-", not turned into a directory level.
	wantDir := filepath.Join(root, worktree.DefaultBase, "team-"+task.ID+"-nested-template-worktree")
	if info, err := os.Stat(wantDir); err != nil || !info.IsDir() {
		t.Fatalf("worktree dir %s does not exist: %v", wantDir, err)
	}
	if nested := filepath.Join(root, worktree.DefaultBase, "team"); dirExists(nested) {
		t.Fatalf("%s exists: the layout must be flat, not nested", nested)
	}

	t.Chdir(wantDir)
	if _, err := runLode(t, "work", "next", "--json"); err == nil {
		t.Fatalf("lode work next from inside the worktree: err = nil, want error (guard should have recognised %s)", wantDir)
	}
}

func TestNextClaimsTopRankedWithNoID(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Only ready task")

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}
	var result struct {
		Claimed bool   `json:"claimed"`
		Branch  string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.Claimed {
		t.Fatalf("claimed = false, want true")
	}
	wantBranch := task.ID + "-only-ready-task"
	if result.Branch != wantBranch {
		t.Fatalf("branch = %q, want %q", result.Branch, wantBranch)
	}
}

// TestNextKindFilter pins WL-95: --kind narrows the candidate set before
// ranking runs, so a higher-ranked task of a different kind does not shadow
// the top-ranked candidate of the requested kind.
func TestNextKindFilter(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := context.Background()
	if _, _, err := c.CreateTask(ctx, model.CreateTaskInput{
		Project: "proj", Title: "Critical feature", Priority: "critical", Kind: "feature",
	}); err != nil {
		t.Fatalf("create feature task: %v", err)
	}
	chore, _, err := c.CreateTask(ctx, model.CreateTaskInput{
		Project: "proj", Title: "Low chore", Priority: "low", Kind: "chore",
	})
	if err != nil {
		t.Fatalf("create chore task: %v", err)
	}

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", "--kind", "chore", "--json")
	if err != nil {
		t.Fatalf("lode work next --kind chore: %v\noutput: %s", err, out)
	}
	var result struct {
		Claimed bool   `json:"claimed"`
		Branch  string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.Claimed {
		t.Fatalf("claimed = false, want true")
	}
	wantBranch := chore.ID + "-low-chore"
	if result.Branch != wantBranch {
		t.Fatalf("branch = %q, want %q (the chore, not the higher-ranked feature)", result.Branch, wantBranch)
	}
}

func TestNextNoReadyTask(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", "--json")
	if err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}
	var result struct {
		Claimed bool   `json:"claimed"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if result.Claimed || result.Reason != "no-ready-task" {
		t.Fatalf("result = %+v, want claimed=false reason=no-ready-task", result)
	}
}

// TestNextReplanClaimsStalePlan: `lode work next --replan` claims the design
// task minted for a stale plan, through the same worktree-setup path an
// ordinary claim takes.
func TestNextReplanClaimsStalePlan(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := context.Background()
	plan, _, err := c.CreateDoc(ctx, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "stale-plan",
		Body: "---\nstatus: draft\n---\n# A Plan\n\n## Tasks\n\n### Task 1 — First\n\n" +
			"```yaml\nkind: chore\n```\n\nDo it.\n",
	})
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if _, _, err := c.AcceptDoc(ctx, plan.ID); err != nil {
		t.Fatalf("accept plan: %v", err)
	}
	if _, err := st.DBForTests().ExecContext(ctx,
		`UPDATE docs SET status = 'stale' WHERE id = $1`, plan.ID); err != nil {
		t.Fatalf("mark plan stale: %v", err)
	}

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", "--replan", "--project", "proj", "--json")
	if err != nil {
		t.Fatalf("lode work next --replan: %v\noutput: %s", err, out)
	}
	var result struct {
		Claimed bool   `json:"claimed"`
		Branch  string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.Claimed {
		t.Fatalf("claimed = false, want true")
	}
	if !strings.Contains(result.Branch, "re-plan") {
		t.Fatalf("branch = %q, want it to reflect the minted \"Re-plan ...\" task", result.Branch)
	}
}

// TestNextReplanNoStalePlan covers --replan's own not-claimed reason,
// distinct from the ordinary claim path's "no ready task".
func TestNextReplanNoStalePlan(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	root := initGitRepo(t)
	t.Chdir(root)

	out, err := runLode(t, "work", "next", "--replan", "--project", "proj")
	if err != nil {
		t.Fatalf("lode work next --replan: %v\noutput: %s", err, out)
	}
	if strings.TrimSpace(out) != "no stale plan" {
		t.Fatalf("output = %q, want \"no stale plan\"", out)
	}
}

// TestNextReplanRejectsKind pins the --replan/--kind mutual exclusion
// (requirement: --replan never combines with the ranking filters).
func TestNextReplanRejectsKind(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	root := initGitRepo(t)
	t.Chdir(root)

	_, err := runLode(t, "work", "next", "--replan", "--kind", "feature")
	if err == nil {
		t.Fatal("lode work next --replan --kind: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "replan") || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("error = %q, want it to name both flags", err)
	}
}

func TestNextRefusesInsideExistingWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Already claimed")

	root := initGitRepo(t)
	t.Chdir(root)
	if out, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next (setup): %v\noutput: %s", err, out)
	}

	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-already-claimed")
	t.Chdir(dir)

	if _, err := runLode(t, "work", "next", "--json"); err == nil {
		t.Fatalf("lode work next from inside a worktree: err = nil, want error")
	}
}

func TestNextRollsBackOnWorktreeAddFailure(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Blocked worktree")

	root := initGitRepo(t)
	// Pre-occupy the deterministic worktree path with a non-empty directory
	// that isn't a git worktree, so `git worktree add` (both the -b attempt
	// and the attach-existing-branch retry) fails.
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-blocked-worktree")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write stray file: %v", err)
	}
	t.Chdir(root)

	if _, err := runLode(t, "work", "next", task.ID, "--json"); err == nil {
		t.Fatalf("lode work next with a pre-occupied worktree path: err = nil, want error")
	}

	if _, err := os.Stat(filepath.Join(dir, "stray.txt")); err != nil {
		t.Fatalf("stray file in a directory the command did not create: %v", err)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "ready" {
		t.Fatalf("task state after rollback = %q, want ready (lease should have been released)", detail.State)
	}
	if detail.Lease != nil {
		t.Fatalf("task lease after rollback = %+v, want nil", detail.Lease)
	}
}

// expireInto claims task with `lode work next`, leaves an uncommitted file in
// its worktree, and lets the sweeper reclaim the lease: the state an agent
// that died mid-task leaves behind. It returns the worktree and the file.
func expireInto(t *testing.T, st *store.Store, task model.Task, slug string) (dir, file string) {
	t.Helper()
	root := initGitRepo(t)
	t.Chdir(root)
	if out, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("first lode work next: %v\noutput: %s", err, out)
	}
	dir = filepath.Join(root, worktree.DefaultBase, task.ID+"-"+slug)
	file = filepath.Join(dir, "unsaved.txt")
	if err := os.WriteFile(file, []byte("not committed yet"), 0o644); err != nil {
		t.Fatalf("write uncommitted file: %v", err)
	}
	if _, err := st.ExpireLeases(context.Background(), time.Now().Add(3*time.Hour)); err != nil {
		t.Fatalf("expire leases: %v", err)
	}
	return dir, file
}

func requireUnsaved(t *testing.T, file string) {
	t.Helper()
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("uncommitted work is gone: %v", err)
	}
	if string(got) != "not committed yet" {
		t.Fatalf("uncommitted file = %q, want it untouched", got)
	}
}

// TestNextAttachesToExistingWorktree pins WL-1829: re-claiming a task whose
// lease expired enters the worktree that is already there, with everything
// uncommitted in it intact, and binds the new lease to it.
func TestNextAttachesToExistingWorktree(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Keep my work")
	dir, file := expireInto(t, st, task, "keep-my-work")

	out, err := runLode(t, "work", "next", task.ID, "--json")
	requireUnsaved(t, file)
	if err != nil {
		t.Fatalf("lode work next on an existing worktree: %v\noutput: %s", err, out)
	}
	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	identity, err := worktree.Identity(dir)
	if err != nil {
		t.Fatalf("worktree identity: %v", err)
	}
	if detail.State != "in_progress" || detail.Lease == nil || detail.Lease.Worktree != identity {
		t.Fatalf("after re-claim: state %q lease %+v, want in_progress bound to %s", detail.State, detail.Lease, identity)
	}
}

// TestNextKeepsExistingWorktreeWhenALaterStepFails covers the rollbacks after
// the attach: they give the lease back and leave the directory, and its task
// stamp, alone.
func TestNextKeepsExistingWorktreeWhenALaterStepFails(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Later step fails")
	dir, file := expireInto(t, st, task, "later-step-fails")

	backend, err := url.Parse(os.Getenv("LODE_SERVER"))
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(backend)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/brief") {
			http.Error(w, `{"error":"brief is down"}`, http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer ts.Close()
	t.Setenv("LODE_SERVER", ts.URL)

	if out, err := runLode(t, "work", "next", task.ID, "--json"); err == nil {
		t.Fatalf("lode work next with a failing brief: err = nil, want error\noutput: %s", out)
	}
	requireUnsaved(t, file)
	if id, ok := worktree.StampedTaskID(dir); !ok || id != task.ID {
		t.Fatalf("task stamp = (%q, %v), want (%s, true)", id, ok, task.ID)
	}
	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "ready" || detail.Lease != nil {
		t.Fatalf("after rollback: state %q lease %+v, want ready with no lease", detail.State, detail.Lease)
	}
}

// TestNextRefusesAWorktreeWithALiveSession: the lease is gone but the session
// is not, so joining it would put two agents on one task. The refusal names
// the way in.
func TestNextRefusesAWorktreeWithALiveSession(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Someone is here")
	dir, file := expireInto(t, st, task, "someone-is-here")
	if err := worktree.WriteSessionMarker(dir, worktree.SessionMarker{SessionID: "other", PID: os.Getpid()}); err != nil {
		t.Fatalf("write session marker: %v", err)
	}

	out, err := runLode(t, "work", "next", task.ID, "--json")
	requireUnsaved(t, file)
	if err == nil {
		t.Fatalf("lode work next into a live session: err = nil, want refusal\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "lode work resume "+dir) {
		t.Errorf("refusal %q does not name lode work resume %s", err, dir)
	}
}

// TestNextRefusesWhenTheBranchIsCheckedOutElsewhere: a worktree for the task
// at another path is named, never touched.
func TestNextRefusesWhenTheBranchIsCheckedOutElsewhere(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Moved away")
	root := initGitRepo(t)
	t.Chdir(root)
	elsewhere := filepath.Join(root, worktree.DefaultBase, task.ID+"-renamed")
	if err := gitexec.Run(root, "worktree", "add", "-b", task.ID+"-moved-away", elsewhere); err != nil {
		t.Fatalf("add worktree elsewhere: %v", err)
	}
	file := filepath.Join(elsewhere, "unsaved.txt")
	if err := os.WriteFile(file, []byte("not committed yet"), 0o644); err != nil {
		t.Fatalf("write uncommitted file: %v", err)
	}

	_, err := runLode(t, "work", "next", task.ID, "--json")
	requireUnsaved(t, file)
	if err == nil || !strings.Contains(err.Error(), "lode work resume ") || !strings.Contains(err.Error(), task.ID+"-renamed") {
		t.Fatalf("err = %v, want a refusal naming lode work resume and the other worktree", err)
	}
}

// TestNextRecreatesAWorktreeDeletedByHand: git still lists the worktree, but
// its directory is gone, so there is nothing to keep and the claim goes ahead.
func TestNextRecreatesAWorktreeDeletedByHand(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Deleted by hand")
	dir, _ := expireInto(t, st, task, "deleted-by-hand")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove worktree dir: %v", err)
	}
	if out, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("worktree was not recreated: %v", err)
	}
}

// TestNextLinksClaudeSession pins WL-942: a claim made from a Claude Code
// Bash call writes the session marker in the new worktree and reports the
// session on the task, with no SessionStart or EnterWorktree hook involved.
func TestNextLinksClaudeSession(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Link session")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-942")

	root := initGitRepo(t)
	t.Chdir(root)

	if out, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}

	wtDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-link-session")
	if id, ok := worktree.SessionID(wtDir); !ok || id != "sess-942" {
		t.Fatalf("worktree.SessionID(%s) = (%q, %v), want (sess-942, true)", wtDir, id, ok)
	}
	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if len(detail.AgentSessions) != 1 || detail.AgentSessions[0].SessionID != "sess-942" {
		t.Fatalf("agent sessions = %+v, want one with session id sess-942", detail.AgentSessions)
	}
}

func TestNextStampsTaskIDInWorktreeGitConfig(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Stamp task id")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}

	wtDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-stamp-task-id")
	gotID, ok := testLayout(t).TaskID(wtDir)
	if !ok || gotID != task.ID {
		t.Fatalf("Layout.TaskID(%s) = (%q, %v), want (%q, true)", wtDir, gotID, ok, task.ID)
	}

	// Check the raw git config value too, not just TaskID's resolution — this
	// is what proves it is the explicit field and not the directory-name
	// fallback.
	out, err := exec.Command("git", "-C", wtDir, "config", "--worktree", "--get", "worklode.task-id").Output()
	if err != nil {
		t.Fatalf("git config --worktree --get worklode.task-id: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != task.ID {
		t.Fatalf("worklode.task-id = %q, want %q", got, task.ID)
	}
}

// TestNextStampsTaskIDAcrossTwoWorktrees is the multi-worktree case
// extensions.worktreeConfig exists for: a second `lode work next` in the same repo
// must stamp its own worktree without disturbing the first, once the repo
// already has a worktree and the extension already enabled.
func TestNextStampsTaskIDAcrossTwoWorktrees(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	first := createTestTask(t, c, "First stamp")
	second := createTestTask(t, c, "Second stamp")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "next", first.ID, "--json"); err != nil {
		t.Fatalf("lode work next (first): %v", err)
	}
	if _, err := runLode(t, "work", "next", second.ID, "--json"); err != nil {
		t.Fatalf("lode work next (second): %v", err)
	}

	l := testLayout(t)
	for _, tc := range []struct{ dir, want string }{
		{filepath.Join(root, worktree.DefaultBase, first.ID+"-first-stamp"), first.ID},
		{filepath.Join(root, worktree.DefaultBase, second.ID+"-second-stamp"), second.ID},
	} {
		gotID, ok := l.TaskID(tc.dir)
		if !ok || gotID != tc.want {
			t.Errorf("Layout.TaskID(%s) = (%q, %v), want (%q, true)", tc.dir, gotID, ok, tc.want)
		}
		// Read the raw per-worktree config too: TaskID alone would also pass
		// via the directory-name fallback, which proves nothing about
		// isolation.
		out, err := exec.Command("git", "-C", tc.dir, "config", "--worktree", "--get", "worklode.task-id").Output()
		if err != nil {
			t.Errorf("git config --worktree --get worklode.task-id in %s: %v", tc.dir, err)
			continue
		}
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("worklode.task-id in %s = %q, want %q", tc.dir, got, tc.want)
		}
	}
}

// TestNextMirrorsLocalClaudeHooksWhenRootOptedIn proves `lode work next` treats a
// developer's own `lode install` (local scope) as a standing choice: every
// worktree it creates afterward gets the same Claude Code bindings, not just
// the main checkout — settings.local.json is gitignored, so a linked
// worktree's checkout would otherwise never see it (WL follow-up: local-scope
// hooks did not propagate to worktrees).
func TestNextMirrorsLocalClaudeHooksWhenRootOptedIn(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Mirror hooks")

	root := initGitRepo(t)
	if err := os.MkdirAll(filepath.Join(root, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir .worklode: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".worklode", "config.toml"),
		[]byte("current_project = \"proj\"\n"), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	if _, err := (harness.ClaudeCode{}).InstallHooks(root, harness.ScopeLocal); err != nil {
		t.Fatalf("install claude hooks at root: %v", err)
	}
	t.Chdir(root)

	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}

	wtDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-mirror-hooks")
	data, err := os.ReadFile(filepath.Join(wtDir, ".claude", "settings.local.json"))
	if err != nil {
		t.Fatalf("read worktree settings: %v", err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parse worktree settings: %v", err)
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if _, ok := hooks["SessionStart"]; !ok {
		t.Fatalf("worktree settings = %v, want a mirrored SessionStart binding", settings)
	}

	env, _ := settings["env"].(map[string]any)
	if env["OTEL_METRICS_INCLUDE_REPOSITORY"] != "true" {
		t.Fatalf("worktree env = %v, want OTEL_METRICS_INCLUDE_REPOSITORY=true", env)
	}
}

// TestNextLeavesWorktreeSettingsAloneWhenRootNeverOptedIn is the converse:
// `lode work next` must never opt a worktree into Claude Code hooks on its own —
// only mirror a choice already made at root.
func TestNextLeavesWorktreeSettingsAloneWhenRootNeverOptedIn(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "No hooks")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}

	wtDir := filepath.Join(root, worktree.DefaultBase, task.ID+"-no-hooks")
	if _, err := os.Stat(filepath.Join(wtDir, ".claude", "settings.local.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no settings.local.json in worktree, stat err = %v", err)
	}
}

// --- lode work resume --------------------------------------------------------

func TestResumeRenewsHeldLease(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Resume me")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	before, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}

	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-resume-me")
	t.Chdir(dir)

	// Renewal only bumps renewed_at/expires_at meaningfully once time has
	// moved on; assert it succeeds and keeps the same worktree binding.
	if _, err := runLode(t, "work", "resume", "--json"); err != nil {
		t.Fatalf("lode work resume: %v", err)
	}
	after, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task after resume: %v", err)
	}
	if after.Lease == nil || after.Lease.Worktree != before.Lease.Worktree {
		t.Fatalf("lease after resume = %+v, want same worktree as %+v", after.Lease, before.Lease)
	}
	if after.State != "in_progress" {
		t.Fatalf("task state after resume = %q, want in_progress", after.State)
	}
}

func TestResumeReclaimsAfterSweeperExpiry(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Expired lease")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-expired-lease")

	// Force the sweeper to reclaim the lease: everything expires "now+3h".
	if _, err := st.ExpireLeases(context.Background(), time.Now().Add(3*time.Hour)); err != nil {
		t.Fatalf("expire leases: %v", err)
	}
	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "ready" || detail.Lease != nil {
		t.Fatalf("task after sweep = state %q lease %+v, want ready/nil (sweeper should have reclaimed it)", detail.State, detail.Lease)
	}

	t.Chdir(dir)
	if _, err := runLode(t, "work", "resume", "--json"); err != nil {
		t.Fatalf("lode work resume after sweep: %v", err)
	}
	detail, _, err = c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task after resume: %v", err)
	}
	if detail.State != "in_progress" || detail.Lease == nil {
		t.Fatalf("task after resume = state %q lease %+v, want in_progress/non-nil", detail.State, detail.Lease)
	}
}

func TestResumeErrorsWhenLeasedElsewhere(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Held elsewhere")

	if _, _, err := c.ClaimTask(context.Background(), task.ID, "otherhost:/other/path", 0); err != nil {
		t.Fatalf("claim from elsewhere: %v", err)
	}

	root := initGitRepo(t)
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-held-elsewhere")
	branch := task.ID + "-held-elsewhere"
	c2 := exec.Command("git", "-C", root, "worktree", "add", dir, "-b", branch)
	if out, err := c2.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	t.Chdir(dir)

	if _, err := runLode(t, "work", "resume", "--json"); err == nil {
		t.Fatalf("lode work resume on a lease held elsewhere: err = nil, want error")
	}
}

func TestResumeRefusesOutsideWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	_ = createTestTask(t, c, "Not in a worktree")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "resume", "--json"); err == nil {
		t.Fatalf("lode work resume outside a worktree: err = nil, want error")
	}
}

// writeWorktreeDirConfig writes a repo-local .worklode/config.toml pinning
// worktree_dir to base, so layoutFrom(dir) resolves it for that repo
// regardless of the process cwd.
func writeWorktreeDirConfig(t *testing.T, repo, base string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir .worklode: %v", err)
	}
	content := "worktree_dir = \"" + base + "\"\n"
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
}

// TestResumeResolvesLayoutFromTargetDirNotCwd pins the most serious bug found
// in this plan (fixed in "cmd/cli: resolve worktree layout from the repo,
// not the merged config"): runResume must build its worktree.Layout from the
// resume argument's own repo, not from the invoking process's cwd. The two
// repos here configure DIFFERENT bases, so a cwd-derived layout cannot
// accidentally succeed by coincidentally matching the target's base — it must
// fail closed with "not a Worklode worktree" if the bug regresses.
func TestResumeResolvesLayoutFromTargetDirNotCwd(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Cross repo resume")

	target := initGitRepo(t)
	writeWorktreeDirConfig(t, target, "target-worktrees")
	t.Chdir(target)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(target, "target-worktrees", task.ID+"-cross-repo-resume")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("worktree dir %s does not exist: %v", dir, err)
	}

	// A second, unrelated repo with a different configured base is the
	// invoking cwd for the resume below.
	other := initGitRepo(t)
	writeWorktreeDirConfig(t, other, "other-worktrees")
	t.Chdir(other)

	if out, err := runLode(t, "work", "resume", dir, "--json"); err != nil {
		t.Fatalf("lode work resume %s from a different repo (cwd %s): %v\noutput: %s", dir, other, err, out)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "in_progress" || detail.Lease == nil {
		t.Fatalf("task after resume = state %q lease %+v, want in_progress/non-nil", detail.State, detail.Lease)
	}
}

// --- lode work submit ----------------------------------------------------------

// TestSubmitSubmitsForReviewAndReleasesLease: `lode work submit` hands the worktree's
// task off for review and closes the lease. It is the WL-96 regression — the
// task is in_progress with no PR anywhere, and `submit` must not claim `merged`,
// which asserts the work landed on the default branch.
func TestSubmitSubmitsForReviewAndReleasesLease(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Finish this")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-finish-this")

	t.Chdir(dir)
	out, err := runLode(t, "work", "submit", "--json")
	if err != nil {
		t.Fatalf("lode work submit: %v\noutput: %s", err, out)
	}
	var reported model.Task
	if err := json.Unmarshal([]byte(out), &reported); err != nil {
		t.Fatalf("decode lode work submit --json %q: %v", out, err)
	}
	if reported.State != "in_review" {
		t.Errorf("reported state = %q, want in_review", reported.State)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State == "merged" {
		t.Fatalf("task state = merged: lode work submit jumped to merged with no PR opened")
	}
	if detail.State != "in_review" {
		t.Fatalf("task state = %q, want in_review", detail.State)
	}
	if detail.Lease != nil {
		t.Fatalf("task lease after submit = %+v, want nil", detail.Lease)
	}
}

// TestSubmitOnAlreadySubmittedTask: a worker that ran `lode task submit` before
// `lode work submit` still gets its lease released instead of a transition error.
func TestSubmitOnAlreadySubmittedTask(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Finish this")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-finish-this")
	moveToReview(t, st, task.ID)

	t.Chdir(dir)
	out, err := runLode(t, "work", "submit", "--json")
	if err != nil {
		t.Fatalf("lode work submit on an in_review task: %v\noutput: %s", err, out)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if detail.State != "in_review" {
		t.Fatalf("task state = %q, want in_review", detail.State)
	}
	if detail.Lease != nil {
		t.Fatalf("task lease after submit = %+v, want nil", detail.Lease)
	}
}

func TestSubmitRefusesOutsideWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	_ = createTestTask(t, c, "Not in a worktree")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "submit", "--json"); err == nil {
		t.Fatalf("lode work submit outside a worktree: err = nil, want error")
	}
}

// --- lode work block ----------------------------------------------------------

func TestBlockRecordsEdgeAndReleasesLease(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Needs a blocker")
	blocker := createTestTask(t, c, "The blocker")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-needs-a-blocker")
	t.Chdir(dir)

	out, err := runLode(t, "work", "block", "--on", blocker.ID, "--json")
	if err != nil {
		t.Fatalf("lode work block: %v\noutput: %s", err, out)
	}

	detail, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if !detail.Blocked {
		t.Fatalf("task.Blocked = false, want true")
	}
	if detail.Lease != nil {
		t.Fatalf("task lease after block = %+v, want nil", detail.Lease)
	}
}

func TestBlockRefusesOutsideWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	_ = createTestTask(t, c, "Not in a worktree")
	blocker := createTestTask(t, c, "Blocker")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "block", "--on", blocker.ID, "--json"); err == nil {
		t.Fatalf("lode work block outside a worktree: err = nil, want error")
	}
}

// --- lode work status ----------------------------------------------------------

func TestStatusReportsStateWithoutMutating(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Just looking")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-just-looking")
	t.Chdir(dir)

	before, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}

	out, err := runLode(t, "work", "status", "--json")
	if err != nil {
		t.Fatalf("lode work status: %v\noutput: %s", err, out)
	}
	var result statusResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if result.Task.ID != task.ID {
		t.Fatalf("status task id = %q, want %q", result.Task.ID, task.ID)
	}
	if result.LeaseState != "held" {
		t.Fatalf("lease_state = %q, want held", result.LeaseState)
	}
	if result.SessionMarker {
		t.Fatalf("session_marker = true, want false (no marker file written)")
	}

	after, _, err := c.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("get task after status: %v", err)
	}
	if !after.Lease.RenewedAt.Equal(before.Lease.RenewedAt) {
		t.Fatalf("status renewed the lease: renewed_at changed from %v to %v", before.Lease.RenewedAt, after.Lease.RenewedAt)
	}
}

func TestStatusReportsResolvedProject(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	mapProjectRepo(t, c, "proj", "acme/proj")
	task := createTestTask(t, c, "Scoped status")

	t.Setenv("HOME", t.TempDir()) // keep the remote cache out of the real one
	root := initGitRepo(t)
	addOrigin(t, root, "git@github.com:acme/proj.git")
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	t.Chdir(filepath.Join(root, worktree.DefaultBase, task.ID+"-scoped-status"))

	out, err := runLode(t, "work", "status", "--json")
	if err != nil {
		t.Fatalf("lode work status: %v\noutput: %s", err, out)
	}
	var result statusResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if result.Project != "proj" {
		t.Fatalf("status project = %q, want proj", result.Project)
	}
	if result.ProjectSource != string(cli.ScopeGitRemote) {
		t.Fatalf("status project_source = %q, want %q", result.ProjectSource, cli.ScopeGitRemote)
	}
}

// addOrigin points a repo's origin at url, so scope resolution has a remote.
func addOrigin(t *testing.T, dir, url string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", url).CombinedOutput(); err != nil {
		t.Fatalf("git remote add origin: %v\n%s", err, out)
	}
}

func TestStatusReportsSessionMarkerPresence(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Has a session")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	dir := filepath.Join(root, worktree.DefaultBase, task.ID+"-has-a-session")

	gitDirOut, err := exec.Command("git", "-C", dir, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		t.Fatalf("git rev-parse --absolute-git-dir: %v", err)
	}
	gitDir := string(bytes.TrimSpace(gitDirOut))
	if err := os.WriteFile(filepath.Join(gitDir, "worklode-session.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write session marker: %v", err)
	}

	t.Chdir(dir)
	out, err := runLode(t, "work", "status", "--json")
	if err != nil {
		t.Fatalf("lode work status: %v\noutput: %s", err, out)
	}
	var result statusResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if !result.SessionMarker {
		t.Fatalf("session_marker = false, want true")
	}
}

func TestStatusRefusesOutsideWorktree(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	_ = createTestTask(t, c, "Not in a worktree")

	root := initGitRepo(t)
	t.Chdir(root)

	if _, err := runLode(t, "work", "status", "--json"); err == nil {
		t.Fatalf("lode work status outside a worktree: err = nil, want error")
	}
}

// --- lode task brief -------------------------------------------------------

func TestTaskBriefCmd(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Brief me")

	out, err := runLode(t, "task", "brief", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode task brief: %v\noutput: %s", err, out)
	}
	var b model.Brief
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if b.Task.ID != task.ID {
		t.Fatalf("brief.Task.ID = %q, want %q", b.Task.ID, task.ID)
	}
	if b.Branch != task.ID+"-brief-me" {
		t.Fatalf("brief.Branch = %q, want %s-brief-me", b.Branch, task.ID)
	}
	if b.Skills.Provider != "none" || len(b.Skills.Pinned) != 0 || len(b.Skills.Matches) != 0 {
		t.Fatalf("brief.Skills = %+v, want empty (no pins, no embedder)", b.Skills)
	}
}

// TestTaskBriefCmdShowsSkills exercises the end-to-end pinned-skill path
// through the CLI: a pin resolves with content, an unknown pin warns, and
// both surface in the non-JSON `lode task brief` rendering.
func TestTaskBriefCmdShowsSkills(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	seedSkill(t, st, "tdd", "Red-green-refactor discipline")

	task, _, err := c.CreateTask(context.Background(), model.CreateTaskInput{
		Project: "proj", Title: "Brief with skills", Priority: "high", Kind: "feature",
		Skills: []string{"tdd", "ghost"},
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	out, err := runLode(t, "task", "brief", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode task brief: %v\noutput: %s", err, out)
	}
	var b model.Brief
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if len(b.Skills.Pinned) != 1 || b.Skills.Pinned[0].Name != "acme:tdd" || b.Skills.Pinned[0].Content == "" {
		t.Fatalf("brief.Skills.Pinned = %+v, want one tdd entry with content", b.Skills.Pinned)
	}
	if len(b.Skills.Warnings) != 1 || b.Skills.Warnings[0] != "pinned skill not found: ghost" {
		t.Fatalf("brief.Skills.Warnings = %+v, want [pinned skill not found: ghost]", b.Skills.Warnings)
	}

	// Non-JSON rendering surfaces the same information via cli.BriefRender.
	out, err = runLode(t, "task", "brief", task.ID)
	if err != nil {
		t.Fatalf("lode task brief (table): %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "pinned  acme:tdd") {
		t.Fatalf("brief output = %q, want a pinned tdd line", out)
	}
	if !strings.Contains(out, "warning: pinned skill not found: ghost") {
		t.Fatalf("brief output = %q, want the missing-skill warning", out)
	}
}

func TestStatusReportsServerURLAndActor(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Who am I")

	root := initGitRepo(t)
	t.Chdir(root)
	if _, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v", err)
	}
	t.Chdir(filepath.Join(root, worktree.DefaultBase, task.ID+"-who-am-i"))

	out, err := runLode(t, "work", "status", "--json")
	if err != nil {
		t.Fatalf("lode work status: %v\noutput: %s", err, out)
	}
	var result statusResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode output %q: %v", out, err)
	}
	if result.ServerURL != os.Getenv("LODE_SERVER") || result.ServerURL == "" {
		t.Fatalf("server_url = %q, want %q", result.ServerURL, os.Getenv("LODE_SERVER"))
	}
	if result.Actor != "alice" {
		t.Fatalf("actor = %q, want alice", result.Actor)
	}

	human, err := runLode(t, "work", "status")
	if err != nil {
		t.Fatalf("lode work status: %v", err)
	}
	if !strings.Contains(human, "server:  "+result.ServerURL) {
		t.Fatalf("human output lacks a server line:\n%s", human)
	}
}

func TestStatusServerAndActorEmptyWhenUnconfigured(t *testing.T) {
	t.Setenv("LODE_SERVER", "")
	t.Setenv("LODE_TOKEN", "")
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())

	url, actor := statusServerAndActor(context.Background(), nil, cli.Config{}, ".")
	if url != "" || actor != "" {
		t.Fatalf("unconfigured: server_url=%q actor=%q, want both empty", url, actor)
	}
}

func TestStatusActorEmptyWhenNotSignedIn(t *testing.T) {
	_, c := lifecycleTestServer(t)
	bad := cli.NewClient(cli.Config{ServerURL: os.Getenv("LODE_SERVER"), Token: "wl_" + strings.Repeat("0", 40)})
	_ = c
	url, actor := statusServerAndActor(context.Background(), bad, cli.Config{ServerURL: os.Getenv("LODE_SERVER")}, ".")
	if url == "" || actor != "" {
		t.Fatalf("bad token: server_url=%q actor=%q, want url set and actor empty", url, actor)
	}
}
