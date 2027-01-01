//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// progressSpecBodyE2E is a spec with two anchored sections, both of which the
// plan below covers in full.
const progressSpecBodyE2E = `---
status: draft
---

# The widget

## 1. Scope {#sec-1}

Scope body.

## 2. Model {#sec-2}

Model body.
`

// progressPlanBodyE2E covers both sections and declares two tasks.
const progressPlanBodyE2E = `---
status: draft
covers:
  - 001-widget.md#sec-1
  - 001-widget.md#sec-2
---

# Widget plan

## Tasks

### Task 1 — Build the widget

` + "```yaml" + `
kind: feature
priority: high
blockedBy: []
` + "```" + `

Build it.

### Task 2 — Test the widget

` + "```yaml" + `
kind: feature
priority: medium
blockedBy: []
` + "```" + `

Test it.
`

// TestProgressOverAMintedPlan drives WL-SPEC-66 §8 end to end through public
// surfaces only: a spec and a plan created over the API, the plan accepted so
// it mints its two tasks, one task walked to merged. The spec then sits in
// the "active" group with one open task in the plan, and all three readers —
// the page's data, the JSON API and `lode doc progress --json` — say the
// same thing, because each recomputes the same derivation per call. The
// still-open second task then carries a PR into GitHub's merge queue: a
// signed pull_request delivery correlates the PR, and merge_group's
// checks_requested and destroyed actions move its position onto and off
// "queued for merge" (WL-SPEC-66 §6, §8).
func TestProgressOverAMintedPlan(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		WebOpen:             true,
		GitHubWebhookSecret: githubSecret,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "prog", Name: "Progress", Key: "PRG",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, _, err := admin.AddRepo(ctx, "prog", repo, ""); err != nil {
		t.Fatalf("add repo: %v", err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{
		ID: "planner", Kind: "agent", DisplayName: "Planner",
	}); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	tok, _, err := admin.CreateToken(ctx, "planner", "e2e progress", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	planner := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})

	// `lode doc progress` reads the server and token from the environment;
	// an empty cwd keeps any repo-local .worklode config out of the scope
	// resolution, which --project stops anyway.
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", tok.Token)
	t.Chdir(t.TempDir())

	// 1. The spec, then the plan covering both of its sections.
	spec, _, err := planner.CreateDoc(ctx, model.CreateDocInput{
		Project: "prog", Kind: "spec", Number: 1, Slug: "001-widget",
		Body: progressSpecBodyE2E, Owner: "planner",
	})
	if err != nil {
		t.Fatalf("create spec: %v", err)
	}
	plan, _, err := planner.CreateDoc(ctx, model.CreateDocInput{
		Project: "prog", Kind: "plan", Slug: "001-widget-plan",
		Body: progressPlanBodyE2E, Owner: "planner",
	})
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}

	// 2. Accepting the plan mints its two tasks; walking one to merged
	// leaves the plan in_progress with a single open task.
	accepted, _, err := planner.AcceptDoc(ctx, plan.ID)
	if err != nil {
		t.Fatalf("accept plan: %v", err)
	}
	if len(accepted.Tasks) != 2 {
		t.Fatalf("plan minted %d tasks, want 2: %+v", len(accepted.Tasks), accepted.Tasks)
	}
	if done, _, err := planner.SetTaskState(ctx, accepted.Tasks[0].ID, "merged"); err != nil {
		t.Fatalf("merge task %s: %v", accepted.Tasks[0].ID, err)
	} else if done.State != "merged" {
		t.Fatalf("task %s state = %q, want merged", done.ID, done.State)
	}

	// 2b. The live stream (WL-743), opened after the fact with ?after=0,
	// replays that transition as a frame naming this spec. ListEvents is
	// bounded by a cluster-wide commit horizon, so a just-recorded event can
	// stay invisible for several polls; the stream correctly emits
	// heartbeats while it waits, so frames are read in a loop rather than
	// trusting the first line, bounded by a timeout matching
	// store.AwaitCommitHorizon's own deadline.
	streamCtx, cancelStream := context.WithTimeout(ctx, 20*time.Second)
	defer cancelStream()
	streamReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet,
		srv.URL+"/api/v1/projects/prog/progress/events?after=0", nil)
	if err != nil {
		t.Fatalf("build progress events request: %v", err)
	}
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("GET progress/events: %v", err)
	}
	defer streamResp.Body.Close()
	if streamResp.StatusCode != 200 {
		t.Fatalf("GET progress/events status = %d", streamResp.StatusCode)
	}
	frame := readProgressFrame(t, streamResp.Body, spec.ID, accepted.Tasks[0].ID)
	if frame.Task != accepted.Tasks[0].ID || frame.State != "merged" {
		t.Fatalf("progress frame = %+v, want task %s merged", frame, accepted.Tasks[0].ID)
	}

	// 2c. The spec's row names the merged task's new position on the ladder.
	rowURL := fmt.Sprintf("%s/api/v1/projects/prog/progress/spec/%d", srv.URL, spec.ID)
	pollProgressRow(t, rowURL, "the task is merged",
		func(row model.ProgressSpec) bool { return taskPosition(row, accepted.Tasks[0].ID) == "merged" })

	wantNext := fmt.Sprintf("1 open task in %s", plan.Ref)

	// 3. The JSON API: the spec is in the active group with that next act.
	p, _, err := planner.ProjectProgress(ctx, "prog", model.ProjectProgressParams{})
	if err != nil {
		t.Fatalf("GET /api/v1/projects/prog/progress: %v", err)
	}
	got := progressSpecByRef(t, p, spec.Ref)
	if got.Group != "active" {
		t.Fatalf("spec %s group = %q, want active", spec.Ref, got.Group)
	}
	if got.Next.Text != wantNext {
		t.Fatalf("spec %s next = %q, want %q", spec.Ref, got.Next.Text, wantNext)
	}
	if p.Counts.Active != 1 {
		t.Fatalf("active count = %d, want 1", p.Counts.Active)
	}

	// 4. The page's own address serves the web app, whose reader gets the
	// same row and, on an instance open to everyone, every act refused until
	// they sign in (WL-REQ-1337). A token's answer names no act.
	if status, body := getPage(t, srv.URL+"/projects/prog/progress"); status != 200 || !strings.Contains(body, "<title>Worklode</title>") {
		t.Fatalf("GET /projects/prog/progress status = %d, body:\n%s", status, body)
	}
	row := pollProgressRow(t, rowURL, "the next act", func(row model.ProgressSpec) bool { return row.Next.Text == wantNext })
	var acts []string
	for _, act := range row.Acts {
		if act.Reason == "" {
			t.Errorf("act %s is offered to a reader who is not signed in", act.Act)
		}
		acts = append(acts, act.Act)
	}
	if !slices.Equal(acts, []string{"accept", "rally", "review"}) {
		t.Fatalf("spec row acts = %v, want accept, rally and review", acts)
	}
	if len(got.Acts) != 0 {
		t.Fatalf("a token is offered acts: %+v", got.Acts)
	}

	// 5. `lode doc progress --json` decodes to the same derived value.
	out, err := runLodeCLI(t, "doc", "progress", "--project", "prog", "--json")
	if err != nil {
		t.Fatalf("lode doc progress --json: %v\noutput: %s", err, out)
	}
	var fromCLI model.ProjectProgress
	if err := json.Unmarshal([]byte(out), &fromCLI); err != nil {
		t.Fatalf("decode `lode doc progress --json` output %q: %v", out, err)
	}
	if cliSpec := progressSpecByRef(t, fromCLI, spec.Ref); cliSpec.Next.Text != wantNext {
		t.Fatalf("lode doc progress next = %q, want %q", cliSpec.Next.Text, wantNext)
	}

	// 5b. By user story, the same requirement is a cell of the user story it
	// refines, and the rest are in the last row (WL-REQ-1844).
	story, _, err := planner.AddRule(ctx, model.AddRuleInput{Project: "prog", Heading: "See the widget", Body: "As a visitor, I want to see it.", Kind: "userstory"})
	if err != nil {
		t.Fatalf("add the user story: %v", err)
	}
	if _, _, err := planner.AcceptRule(ctx, story.Ref, model.AcceptRuleInput{}); err != nil {
		t.Fatalf("accept the user story: %v", err)
	}
	first := got.Sections[0]
	if _, err := planner.LinkRules(ctx, first.Rule, model.RuleEdgeInput{Type: "refines", To: story.Ref}); err != nil {
		t.Fatalf("link %s to the user story: %v", first.Rule, err)
	}
	if out, err = runLodeCLI(t, "doc", "progress", "--by", "userstory", "--project", "prog", "--json"); err != nil {
		t.Fatalf("lode doc progress --by userstory: %v\noutput: %s", err, out)
	}
	var byStory model.ProjectProgress
	if err := json.Unmarshal([]byte(out), &byStory); err != nil {
		t.Fatalf("decode `lode doc progress --by userstory --json` output %q: %v", out, err)
	}
	cells := map[string]int{}
	for _, g := range byStory.Groups {
		for _, us := range g.UserStories {
			cells[us.Ref] = len(us.Sections)
			if us.Ref == story.Ref && (us.Sections[0].Rule != first.Rule || us.Sections[0].State != first.State) {
				t.Errorf("%s holds %+v, want %+v as in the spec", us.Ref, us.Sections[0], first)
			}
		}
	}
	if want := map[string]int{story.Ref: 1, "": len(got.Sections) - 1}; !maps.Equal(cells, want) {
		t.Fatalf("requirements by user story = %v, want %v", cells, want)
	}

	// 6. The still-open second task picks up a PR, correlated by a signed
	// pull_request delivery, and then a signed merge_group checks_requested
	// (Task 5's fake covers the merge route itself; e2e never calls GitHub).
	// Both webhook deliveries are answered only once their apply has
	// committed, but the row fragment is a separate read against the same
	// shared Postgres instance, so its visibility of that write is polled
	// against a bounded deadline rather than trusted on the first read
	// (see readProgressFrame's comment on the commit horizon above).
	openTask := accepted.Tasks[1]
	const (
		queuePR      = 7
		queueHeadSHA = "ccc3330000000000000000000000000000000000"
		queueBaseSHA = "ddd4440000000000000000000000000000000000"
	)
	deliverGitHub(t, srv.URL, "pull_request", "e2e-progress-pr-1", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": repo},
		"pull_request": map[string]any{
			"number":     queuePR,
			"title":      "Queue me",
			"state":      "open",
			"merged":     false,
			"body":       "",
			"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", repo, queuePR),
			"created_at": "2026-07-19T10:00:00Z",
			"updated_at": "2026-07-19T10:00:00Z",
			"head":       map[string]any{"ref": openTask.ID + "-queue-it", "sha": queueHeadSHA},
			"user":       map[string]any{"login": "planner"},
		},
	})
	mergeGroupHeadRef := fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", queuePR, queueBaseSHA)
	deliverGitHub(t, srv.URL, "merge_group", "e2e-progress-mg-1", map[string]any{
		"action":     "checks_requested",
		"repository": map[string]any{"full_name": repo},
		"merge_group": map[string]any{
			"head_sha": queueHeadSHA,
			"head_ref": mergeGroupHeadRef,
			"base_sha": queueBaseSHA,
			"base_ref": "refs/heads/main",
		},
	})

	pollProgressRow(t, rowURL, "PR queued for merge",
		func(row model.ProgressSpec) bool { return taskPosition(row, openTask.ID) == "queued for merge" })

	deliverGitHub(t, srv.URL, "merge_group", "e2e-progress-mg-2", map[string]any{
		"action":     "destroyed",
		"reason":     "merged",
		"repository": map[string]any{"full_name": repo},
		"merge_group": map[string]any{
			"head_sha": queueHeadSHA,
			"head_ref": mergeGroupHeadRef,
			"base_sha": queueBaseSHA,
			"base_ref": "refs/heads/main",
		},
	})
	pollProgressRow(t, rowURL, "PR left the merge queue",
		func(row model.ProgressSpec) bool { return taskPosition(row, openTask.ID) != "queued for merge" })
}

// taskPosition is where one of the row's tasks sits, "" when it has no such
// task.
func taskPosition(row model.ProgressSpec, id string) string {
	for _, plan := range row.Plans {
		for _, task := range plan.Tasks {
			if task.ID == id {
				return task.Position
			}
		}
	}
	return ""
}

// pollProgressRow polls one spec's progress row at url until ok reports true
// on it, or fails the test after 20s — the same bound as
// store.AwaitCommitHorizon, since the row is read over a separate connection
// from the one the webhook committed on, and a busy shared Postgres instance
// (CI's e2e Postgres is one) can hold that back a while. Never trust the
// first read: the caller states the condition it actually needs, not
// "whatever is there right now".
func pollProgressRow(t *testing.T, url, why string, ok func(row model.ProgressSpec) bool) model.ProgressSpec {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, body := getPage(t, url)
		if status != 200 {
			t.Fatalf("GET %s status = %d", url, status)
		}
		var row model.ProgressSpec
		if err := json.Unmarshal([]byte(body), &row); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if ok(row) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress row: %s never true after 20s:\n%s", why, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// readProgressFrame scans an open progress-events response body, line by
// line, until a "data: " line decodes to a frame naming both doc among its
// Specs and task — tolerating any number of ":" heartbeat comments and
// blank lines ahead of it, and skipping the document's own doc.created/
// wl:DocumentAccepted frames, which also name doc (WL-768). It fails the
// test if the stream ends or its context expires first, rather than
// hanging or trusting the first line written.
func readProgressFrame(t *testing.T, body io.Reader, doc int64, task string) model.ProgressEventFrame {
	t.Helper()
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var frame model.ProgressEventFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("decode progress frame %q: %v", line, err)
		}
		if frame.Task == task && slices.Contains(frame.Specs, doc) {
			return frame
		}
	}
	t.Fatalf("progress stream ended without a frame naming doc %d task %s: %v", doc, task, sc.Err())
	return model.ProgressEventFrame{}
}

// progressSpecByRef returns the one spec with the given reference, whichever
// group it landed in, and fails the test if the reading has no such spec.
func progressSpecByRef(t *testing.T, p model.ProjectProgress, ref string) model.ProgressSpec {
	t.Helper()
	for _, g := range p.Groups {
		for _, s := range g.Specs {
			if s.Ref == ref {
				return s
			}
		}
	}
	t.Fatalf("progress reading has no spec %s: %+v", ref, p.Groups)
	return model.ProgressSpec{}
}

// TestSpecProgressPerSubject drives WL-REQ-1963 and WL-REQ-1962 over public
// surfaces only: a plan minted over the API, a PR opened on one of its tasks
// by a signed delivery, and an approval on that PR required of ada. Reading
// GET /api/v1/docs/{id}/progress, ada sees the PR's task as her turn and bob
// does not, the other task is idle for both, and ada's Progress page shows
// the counts. The stack runs behind a fake issuer because the page reads as
// its session's actor, and an open instance has no session.
func TestSpecProgressPerSubject(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	iss := oidctest.NewIssuer(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		GitHubWebhookSecret: githubSecret,
		OIDCIssuer:          iss.URL(),
		OIDCClientID:        iss.ClientID,
		PublicURL:           "http://localhost:8080",
		SessionSecret:       "e2e-session-secret",
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "turns", Name: "Turns", Key: "TRN",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, _, err := admin.AddRepo(ctx, "turns", repo, ""); err != nil {
		t.Fatalf("add repo: %v", err)
	}

	// ada and bob exist because they logged in; each also gets a token for
	// the API read.
	sessions := map[string]string{}
	clients := map[string]*cli.Client{}
	for _, who := range []string{"ada", "bob"} {
		sessions[who] = webSession(t, srv.URL, iss, who)
		tok, _, err := admin.CreateToken(ctx, who, "e2e spec progress", nil)
		if err != nil {
			t.Fatalf("create token for %s: %v", who, err)
		}
		clients[who] = cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})
	}

	// 1. A spec, a plan covering it, and the plan's two minted tasks.
	spec, _, err := admin.CreateDoc(ctx, model.CreateDocInput{
		Project: "turns", Kind: "spec", Number: 1, Slug: "001-widget",
		Body: progressSpecBodyE2E,
	})
	if err != nil {
		t.Fatalf("create spec: %v", err)
	}
	plan, _, err := admin.CreateDoc(ctx, model.CreateDocInput{
		Project: "turns", Kind: "plan", Slug: "001-widget-plan",
		Body: progressPlanBodyE2E,
	})
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}
	accepted, _, err := admin.AcceptDoc(ctx, plan.ID)
	if err != nil {
		t.Fatalf("accept plan: %v", err)
	}
	if len(accepted.Tasks) != 2 {
		t.Fatalf("plan minted %d tasks, want 2: %+v", len(accepted.Tasks), accepted.Tasks)
	}
	prTask, otherTask := accepted.Tasks[0], accepted.Tasks[1]

	// 2. A PR on the first task, correlated by its branch, and an approval on
	// that PR required of ada.
	const prNumber = 9
	deliverGitHub(t, srv.URL, "pull_request", "e2e-spec-progress-pr", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": repo},
		"pull_request": map[string]any{
			"number":     prNumber,
			"title":      "Build the widget",
			"state":      "open",
			"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", repo, prNumber),
			"created_at": "2026-12-24T10:00:00Z",
			"head":       map[string]any{"ref": prTask.ID + "-build-the-widget", "sha": headSHA},
			"user":       map[string]any{"login": "author-ann"},
		},
	})
	if _, _, err := admin.RequireApproval(ctx, model.RequireApprovalInput{
		EntityKind: "pr", EntityID: fmt.Sprintf("%s#%d", repo, prNumber), Actor: "ada",
	}); err != nil {
		t.Fatalf("require approval of ada: %v", err)
	}

	// 3. The read as ada, polled against the commit horizon the way
	// pollProgressRow is, then as bob.
	stalls := func(who string) map[string]string {
		sp, _, err := clients[who].SpecProgress(ctx, spec.ID)
		if err != nil {
			t.Fatalf("GET /api/v1/docs/%d/progress as %s: %v", spec.ID, who, err)
		}
		out := map[string]string{}
		for _, p := range sp.Plans {
			for _, task := range p.Tasks {
				out[task.ID] = task.Stall
			}
		}
		return out
	}
	deadline := time.Now().Add(20 * time.Second)
	ada := stalls("ada")
	for ada[prTask.ID] != "your_turn" {
		if time.Now().After(deadline) {
			t.Fatalf("ada's stall for %s never became your_turn after 20s: %v", prTask.ID, ada)
		}
		time.Sleep(20 * time.Millisecond)
		ada = stalls("ada")
	}
	if ada[otherTask.ID] != "idle" {
		t.Fatalf("ada's stall for %s = %q, want idle", otherTask.ID, ada[otherTask.ID])
	}
	bob := stalls("bob")
	if got := bob[prTask.ID]; got == "your_turn" || got == "" {
		t.Fatalf("bob's stall for %s = %q, want an open reason other than your_turn", prTask.ID, got)
	}
	if bob[otherTask.ID] != "idle" {
		t.Fatalf("bob's stall for %s = %q, want idle", otherTask.ID, bob[otherTask.ID])
	}

	// 4. ada's Progress page gets the counts on the spec's row.
	status, body := getPageAs(t, fmt.Sprintf("%s/api/v1/projects/turns/progress/spec/%d", srv.URL, spec.ID), sessions["ada"])
	if status != 200 {
		t.Fatalf("GET progress row as ada status = %d", status)
	}
	var row model.ProgressSpec
	if err := json.Unmarshal([]byte(body), &row); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if want := []model.ProgressSlice{{State: "your_turn", Count: 1}, {State: "idle", Count: 1}}; !slices.Equal(row.Counts, want) {
		t.Fatalf("ada's counts = %+v, want %+v", row.Counts, want)
	}
}
