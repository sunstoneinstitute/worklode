//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// workflowStack is a full server with its background loops and both webhook
// endpoints, and an agent's client on it.
type workflowStack struct {
	t     *testing.T
	ctx   context.Context
	url   string
	admin *cli.Client
	agent *cli.Client
	// Shared by the copies the subtests make: webhook deliveries sent, and
	// workflow writes accepted.
	deliveries, writes *int
}

func newWorkflowStack(t *testing.T) *workflowStack {
	t.Helper()
	st := store.OpenTestStore(t)
	loopCtx, stopLoops := context.WithCancel(context.Background())
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		GitHubWebhookSecret: githubSecret,
		FluxWebhookSecret:   fluxSecret,
		ClusterEnvMap:       map[string]string{"devcluster": "dev", "prodcluster": "prod"},
		BackgroundCtx:       loopCtx,
		EventPoll:           20 * time.Millisecond,
		WebOpen:             true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(func() {
		stopLoops()
		srv.Close()
	})

	s := &workflowStack{t: t, deliveries: new(int), writes: new(int), ctx: context.Background(), url: srv.URL,
		admin: cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})}
	if _, _, err := s.admin.CreateActor(s.ctx, model.CreateActorInput{ID: "agent-1", Kind: "agent", DisplayName: "Agent One"}); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	tok, _, err := s.admin.CreateToken(s.ctx, "agent-1", "e2e workflows", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	s.agent = cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})
	return s
}

func (s *workflowStack) project(id string) {
	s.t.Helper()
	if _, _, err := s.admin.CreateProject(s.ctx, model.CreateProjectInput{ID: id, Name: id, Key: strings.ToUpper(id)}); err != nil {
		s.t.Fatalf("create project %s: %v", id, err)
	}
}

// set writes a project's workflows as the agent: no role gates it, the review
// task does (WL-REQ-1617).
func (s *workflowStack) set(project, body string) model.ProjectWorkflowsResponse {
	s.t.Helper()
	resp, err := s.trySet(project, body)
	if err != nil {
		s.t.Fatalf("set workflows of %s: %v", project, err)
	}
	return resp
}

func (s *workflowStack) trySet(project, body string) (model.ProjectWorkflowsResponse, error) {
	s.t.Helper()
	var pw model.ProjectWorkflows
	if err := json.Unmarshal([]byte(body), &pw); err != nil {
		s.t.Fatalf("workflows of %s: %v", project, err)
	}
	resp, _, err := s.agent.SetProjectWorkflows(s.ctx, project, pw)
	if err == nil {
		*s.writes++
	}
	return resp, err
}

// claimed files a task and claims it, returning its id and branch.
func (s *workflowStack) claimed(project, workflow string) (id, branch string) {
	s.t.Helper()
	task, _, err := s.agent.CreateTask(s.ctx, model.CreateTaskInput{
		Project: project, Title: "Do the thing", Priority: "medium", Kind: "feature", Workflow: workflow,
	})
	if err != nil {
		s.t.Fatalf("create task in %s: %v", project, err)
	}
	claim, _, err := s.agent.ClaimTask(s.ctx, task.ID, "e2e-"+task.ID, 0)
	if err != nil {
		s.t.Fatalf("claim %s: %v", task.ID, err)
	}
	return task.ID, claim.Branch
}

func (s *workflowStack) state(id string) string {
	s.t.Helper()
	task, _, err := s.agent.GetTask(s.ctx, id)
	if err != nil {
		s.t.Fatalf("get %s: %v", id, err)
	}
	return task.State
}

func (s *workflowStack) wantState(id, want, when string) {
	s.t.Helper()
	if got := s.state(id); got != want {
		s.t.Fatalf("%s: %s is %s, want %s", when, id, got, want)
	}
}

// move is one of the client's task transitions.
type move func(context.Context, string) (model.Task, []byte, error)

func (s *workflowStack) must(m move, id string) {
	s.t.Helper()
	if _, _, err := m(s.ctx, id); err != nil {
		s.t.Fatalf("move %s: %v", id, err)
	}
}

// refused asserts a 422 whose message holds every one of parts.
func (s *workflowStack) refused(err error, what string, parts ...string) {
	s.t.Helper()
	var ce *cli.ClientError
	if !errors.As(err, &ce) || ce.Status != http.StatusUnprocessableEntity {
		s.t.Fatalf("%s = %v, want a 422", what, err)
	}
	for _, part := range parts {
		if !strings.Contains(ce.Msg, part) {
			s.t.Errorf("%s was refused with %q, which does not say %q", what, ce.Msg, part)
		}
	}
}

func (s *workflowStack) github(event, repo string, payload map[string]any) {
	s.t.Helper()
	*s.deliveries++
	payload["repository"] = map[string]any{"full_name": repo, "default_branch": "main"}
	deliverGitHub(s.t, s.url, event, fmt.Sprintf("e2e-workflows-%d", *s.deliveries), payload)
}

// reviewTasks lists the project's review tasks of a workflow change that are
// still open.
func (s *workflowStack) reviewTasks(project string) []model.Task {
	s.t.Helper()
	resp, _, err := s.agent.ListTasks(s.ctx, model.TaskListParams{Project: project, Kind: "review", States: model.OpenTaskStates})
	if err != nil {
		s.t.Fatalf("list review tasks: %v", err)
	}
	return slices.DeleteFunc(resp.Tasks, func(t model.Task) bool {
		return string(t.Title) != "Review workflow change on "+project
	})
}

// settledReviews is reviewTasks once the watcher has acted on every workflow
// write so far. A lag of zero does not say that: the event of a write that just
// returned may still be past the commit horizon, where no reader sees it.
func (s *workflowStack) settledReviews(project string, want int, why string) []model.Task {
	s.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		changes, _, err := s.admin.ListEvents(s.ctx, model.EventListParams{Type: "project.workflows_set"})
		if err != nil {
			s.t.Fatalf("%s: list events: %v", why, err)
		}
		seen := len(changes.Events)
		if seen == *s.writes &&
			docLifecycleStatus(s.t, s.ctx, s.admin).LastAckedOffset >= changes.Events[seen-1].ID {
			break
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: after 20s %d of %d workflow writes are in the log; %s", why, seen, *s.writes,
				describeSubscriber(s.t, s.ctx, s.admin))
		}
		time.Sleep(20 * time.Millisecond)
	}
	got := s.reviewTasks(project)
	if len(got) != want {
		s.t.Fatalf("%s: %d open reviews of the workflow change, want %d (%s)", why, len(got), want, describeTasks(got))
	}
	return got
}

func coreStatesAnd(optional ...string) string {
	return string(mustMarshal(append([]string{"draft", "ready", "in_progress", "merged", "completed", "abandoned"}, optional...)))
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// TestWorkflowDelivery sends the same GitHub and Flux deliveries through
// projects that differ only in their workflow. The one that never chose goes
// through every step as it always has, beside the ones that did, and each of
// those skips exactly the steps its workflow leaves out (WL-REQ-150).
func TestWorkflowDelivery(t *testing.T) {
	s := newWorkflowStack(t)
	for _, tc := range []struct {
		project, workflows, doneState string
		// The task's state after the PR opens, the PR merges, the merge lands on
		// main, the dev deploy, the prod deploy, and the release.
		want [6]string
	}{
		{"unchosen", "", "",
			[6]string{"in_review", "in_review", "merged", "deployed_dev", "deployed_prod", "deployed_prod"}},
		{"unchosen2", "", "released",
			[6]string{"in_review", "in_review", "merged", "deployed_dev", "deployed_dev", "released"}},
		{"prodonly", `{"default": "service", "workflows": {"service": {"states": ` + coreStatesAnd("deployed_prod") + `}}}`, "deployed_prod",
			[6]string{"in_progress", "in_progress", "merged", "merged", "deployed_prod", "deployed_prod"}},
		{"relonly", `{"default": "tool", "workflows": {"tool": {"states": ` + coreStatesAnd("released") + `}}}`, "released",
			[6]string{"in_progress", "in_progress", "merged", "merged", "merged", "released"}},
		{"everystep", `{"default": "all", "workflows": {"all": {"states": ` + coreStatesAnd("deployed_dev", "deployed_prod", "released") + `}}}`, "released",
			[6]string{"in_progress", "in_progress", "merged", "deployed_dev", "deployed_dev", "released"}},
		{"nodelivery", `{"default": "bare", "workflows": {"bare": {"states": ` + coreStatesAnd() + `}}}`, "",
			[6]string{"in_progress", "in_progress", "merged", "merged", "merged", "merged"}},
	} {
		t.Run(tc.project, func(t *testing.T) {
			s := *s
			s.t = t
			repo := "acme/" + tc.project
			s.project(tc.project)
			if _, _, err := s.admin.AddRepo(s.ctx, tc.project, repo, tc.doneState); err != nil {
				t.Fatalf("add repo: %v", err)
			}
			if tc.workflows != "" {
				s.set(tc.project, tc.workflows)
			}
			id, branch := s.claimed(tc.project, "")
			// Every commit differs per project: a sha is looked up by itself.
			head := (fmt.Sprintf("%x", "h"+tc.project) + strings.Repeat("0", 40))[:40]
			merge := (fmt.Sprintf("%x", "m"+tc.project) + strings.Repeat("0", 40))[:40]
			created := time.Now().UTC().Format(time.RFC3339Nano)
			pr := func(action, state string, merged bool) {
				payload := map[string]any{
					"number": 7, "title": "Do the thing", "state": state, "merged": merged,
					"created_at": created, "head": map[string]any{"ref": branch, "sha": head},
				}
				if merged {
					payload["merge_commit_sha"] = merge
					payload["merged_at"] = time.Now().UTC().Format(time.RFC3339Nano)
				}
				s.github("pull_request", repo, map[string]any{"action": action, "pull_request": payload})
			}
			deploy := func(cluster, env string) {
				deliverFlux(t, s.url, map[string]any{
					"involvedObject": map[string]any{"kind": "Kustomization", "namespace": "flux-system", "name": tc.project},
					"severity":       "info",
					"timestamp":      time.Now().UTC().Format(time.RFC3339Nano),
					"message":        "Applied revision: main@sha1:" + merge,
					"reason":         "ReconciliationSucceeded",
					"metadata":       map[string]any{"revision": "main@sha1:" + merge, "cluster": cluster},
				})
				s.github("deployment_status", repo, map[string]any{
					"action":            "created",
					"deployment":        map[string]any{"environment": env, "sha": merge},
					"deployment_status": map[string]any{"state": "success"},
				})
			}
			for i, step := range []struct {
				when string
				do   func()
			}{
				{"the PR opened", func() { pr("opened", "open", false) }},
				{"the PR merged", func() { pr("closed", "closed", true) }},
				{"the merge landed on main", func() {
					s.github("push", repo, map[string]any{
						"ref":     "refs/heads/main",
						"commits": []any{map[string]any{"id": merge, "message": "Do the thing (#7)"}},
					})
				}},
				{"the dev deploy", func() { deploy("devcluster", "dev") }},
				{"the prod deploy", func() { deploy("prodcluster", "production") }},
				{"the release", func() {
					s.github("release", repo, map[string]any{"action": "published", "release": map[string]any{
						"tag_name": "v1.0.0", "target_commitish": merge,
						"published_at": time.Now().UTC().Format(time.RFC3339Nano),
					}})
				}},
			} {
				step.do()
				s.wantState(id, tc.want[i], "after "+step.when)
			}
			s.must(s.agent.ReopenTask, id)
			s.wantState(id, "ready", "after reopen")
		})
	}

	// The project that never chose carries no trace of the feature.
	if _, raw, err := s.agent.GetProjectWorkflows(s.ctx, "unchosen"); err != nil || !strings.Contains(string(raw), `"default":"default"`) {
		t.Errorf("workflows of a project that chose nothing = %s, %v", raw, err)
	}
	if _, raw, err := s.agent.GetTask(s.ctx, "UNCHOSEN-1"); err != nil || strings.Contains(string(raw), `"workflow"`) {
		t.Errorf("a task of a project that chose nothing = %s, %v", raw, err)
	}
	s.settledReviews("unchosen", 0, "a project that chose nothing")
}

// TestWorkflowResearchProject: a project of research and datasets works by its
// own steps, a task can follow another of its workflows, and what neither has is
// refused with the workflow and the step named (WL-REQ-146, WL-REQ-147).
func TestWorkflowResearchProject(t *testing.T) {
	s := newWorkflowStack(t)
	s.project("res")
	written := s.set("res", `{"default": "research", "workflows": {
		"research": {"description": "reviewed, then finished", "states": `+coreStatesAnd("in_review")+`},
		"dataset": {"states": `+coreStatesAnd("released")+`, "transitions": [["merged", "released"]]}}}`)
	if written.Default != "research" || len(written.Workflows) != 2 {
		t.Fatalf("the write answered %+v", written)
	}

	finding, _ := s.claimed("res", "")
	s.must(s.agent.SubmitTask, finding)
	s.wantState(finding, "in_review", "after submit")
	s.must(s.agent.ReworkTask, finding)
	s.must(s.agent.SubmitTask, finding)
	if _, _, err := s.agent.CompleteTask(s.ctx, finding, "written up"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	s.wantState(finding, "completed", "after complete")

	dataset, _ := s.claimed("res", "dataset")
	_, _, err := s.agent.SubmitTask(s.ctx, dataset)
	s.refused(err, "submitting a dataset", dataset, "in_progress -> in_review", `workflow "dataset"`)
	s.wantState(dataset, "in_progress", "after the refused submit")
	setState := func(id, state string) error {
		_, _, err := s.agent.SetTaskState(s.ctx, id, state)
		return err
	}
	for _, state := range []string{"merged", "released"} {
		if err := setState(dataset, state); err != nil {
			t.Fatalf("dataset to %s: %v", state, err)
		}
	}

	paper, _ := s.claimed("res", "")
	if err := setState(paper, "merged"); err != nil {
		t.Fatalf("merged: %v", err)
	}
	s.refused(setState(paper, "released"), "releasing a paper", paper, "merged -> released", `workflow "research"`)
	// Under the other workflow the same move holds at once.
	name := "dataset"
	if _, _, err := s.agent.EditTask(s.ctx, paper, model.EditTaskInput{Workflow: &name}); err != nil {
		t.Fatalf("change the task's workflow: %v", err)
	}
	s.wantState(paper, "merged", "after its workflow changed")
	if err := setState(paper, "released"); err != nil {
		t.Fatalf("released under dataset: %v", err)
	}

	name = "nope"
	_, _, err = s.agent.EditTask(s.ctx, paper, model.EditTaskInput{Workflow: &name})
	s.refused(err, "an unknown workflow", `"nope"`)
	_, err = s.trySet("res", `{"default": "research", "workflows": {"research": {"states": ["draft", "ready"]}}}`)
	s.refused(err, "a workflow without the core states", `workflow "research"`, "in_progress")
	if now, _, err := s.agent.GetProjectWorkflows(s.ctx, "res"); err != nil || string(mustMarshal(now)) != string(mustMarshal(written)) {
		t.Errorf("after the refused write the project has %+v (%v), want %+v", now, err, written)
	}
}

// TestWorkflowChangedUnderWork changes a workflow while a task sits in a state
// the new one drops. The task stays and leaves by a core step (WL-REQ-143), a
// workflow an open task names cannot go (WL-REQ-149), and each change nobody is
// reviewing yet mints one review task (WL-REQ-1617).
func TestWorkflowChangedUnderWork(t *testing.T) {
	s := newWorkflowStack(t)
	s.project("res")
	reviewed := `{"default": "a", "workflows": {"a": {"states": ` + coreStatesAnd("in_review") + `}}}`
	bare := `{"default": "a", "workflows": {"a": {"states": ` + coreStatesAnd() + `}}}`

	s.set("res", reviewed)
	first := s.settledReviews("res", 1, "the first choice of a workflow")[0]
	if first.State != "ready" {
		t.Errorf("the review task is %s, want ready", first.State)
	}
	if detail, _, err := s.agent.GetTask(s.ctx, first.ID); err != nil ||
		!strings.Contains(string(detail.Body), "Workflows changed: a") ||
		!strings.Contains(string(detail.Body), "Default workflow: a, was default") {
		t.Errorf("the review task does not say what changed (%v):\n%s", err, detail.Body)
	}
	events, _, err := s.agent.ListEvents(s.ctx, model.EventListParams{Type: "project.workflows_set"})
	if err != nil || len(events.Events) != 1 {
		t.Fatalf("project.workflows_set events = %+v, %v, want one", events.Events, err)
	}
	var payload struct {
		Actor     string
		Project   string
		Workflows model.ProjectWorkflows
	}
	if err := json.Unmarshal(events.Events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Actor != "agent-1" || payload.Project != "res" || payload.Workflows.Default != "a" {
		t.Errorf("the event carries %+v", payload)
	}

	stays, _ := s.claimed("res", "")
	leaves, _ := s.claimed("res", "")
	s.must(s.agent.SubmitTask, stays)
	s.must(s.agent.SubmitTask, leaves)
	s.set("res", bare)
	s.wantState(stays, "in_review", "after its state was dropped")
	s.settledReviews("res", 1, "a second change while the first is unreviewed")

	s.must(s.agent.ReworkTask, stays)
	_, _, err = s.agent.SubmitTask(s.ctx, stays)
	s.refused(err, "going back into the dropped state", stays, "in_progress -> in_review", `workflow "a"`)
	if _, _, err := s.agent.CompleteTask(s.ctx, leaves, ""); err != nil {
		t.Fatalf("complete a task in the dropped state: %v", err)
	}

	// Once the review is done, writing back what a read answers changes nothing
	// and asks for nothing. The next change is reviewed again.
	if _, _, err := s.agent.CompleteTask(s.ctx, first.ID, "looks right"); err != nil {
		t.Fatalf("complete the review: %v", err)
	}
	current, raw, err := s.agent.GetProjectWorkflows(s.ctx, "res")
	if err != nil {
		t.Fatal(err)
	}
	if again := s.set("res", string(raw)); string(mustMarshal(again)) != string(mustMarshal(current)) {
		t.Errorf("wrote back %+v and got %+v", current, again)
	}
	s.settledReviews("res", 0, "writing back the same workflows")
	s.set("res", `{"default": "a", "workflows": {"a": {"states": `+coreStatesAnd()+`}, "b": {"states": `+coreStatesAnd("in_review")+`}}}`)
	if next := s.settledReviews("res", 1, "a change after the review closed")[0]; next.ID == first.ID {
		t.Errorf("the change reused the closed review task %s", first.ID)
	}

	named, _ := s.claimed("res", "b")
	_, err = s.trySet("res", bare)
	s.refused(err, "removing a workflow an open task names", named+" (b)")
	if _, _, err := s.agent.CompleteTask(s.ctx, named, ""); err != nil {
		t.Fatal(err)
	}
	s.set("res", bare)
}
