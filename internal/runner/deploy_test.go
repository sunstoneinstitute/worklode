package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

const later, older = "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444"

// TestDeployByOtherMeans reads deployments that no workflow made.
func TestDeployByOtherMeans(t *testing.T) {
	list := func(shas ...string) string {
		var ds []string
		for i, s := range shas {
			ds = append(ds, fmt.Sprintf(`{"id":%d,"sha":%q}`, len(shas)-i, s))
		}
		return "[" + strings.Join(ds, ",") + "]"
	}
	for name, tc := range map[string]struct {
		list     string
		statuses map[int]string
		want     run.DeployState
		newer    bool
	}{
		"nothing yet":                {list(), nil, run.DeployPending, false},
		"an older one only":          {list(older), map[int]string{1: "success"}, run.DeployPending, false},
		"it runs":                    {list(headSHA, older), map[int]string{2: "in_progress", 1: "success"}, run.DeployPending, false},
		"it failed":                  {list(headSHA), map[int]string{1: "failure"}, run.DeployFailed, false},
		"it worked":                  {list(headSHA), map[int]string{1: "success"}, run.DeployConfirmed, false},
		"worked, since replaced":     {list(later, headSHA), map[int]string{2: "in_progress", 1: "inactive,success"}, run.DeployConfirmed, true},
		"failed, a later one works":  {list(later, headSHA), map[int]string{2: "success", 1: "failure"}, run.DeployConfirmed, true},
		"failed, a later one runs":   {list(later, headSHA), map[int]string{2: "in_progress", 1: "failure"}, run.DeployPending, true},
		"worked, a later one failed": {list(later, headSHA), map[int]string{2: "failure", 1: "success"}, run.DeployConfirmed, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.reply["GET "+repoPath+"/deployments"] = tc.list
			h.reply["GET "+repoPath+"/compare/"+headSHA+"..."+later] = `{"status":"ahead"}`
			h.reply["GET "+repoPath+"/compare/"+headSHA+"..."+older] = `{"status":"behind"}`
			for id, s := range tc.statuses {
				var ss []string
				for _, one := range strings.Split(s, ",") {
					ss = append(ss, fmt.Sprintf(`{"state":%q}`, one))
				}
				h.reply[fmt.Sprintf("GET %s/deployments/%d/statuses", repoPath, id)] = "[" + strings.Join(ss, ",") + "]"
			}
			got, err := h.client("dev").Deploy(t.Context(), headSHA)
			if err != nil || got.State != tc.want || got.Run != nil || got.Newer != tc.newer {
				t.Errorf("got %+v, %v; want %q and %t", got, err, tc.want, tc.newer)
			}
		})
	}
	if got, err := newHub(t).client("").Deploy(t.Context(), headSHA); err != nil || got.State != run.DeployConfirmed {
		t.Errorf("without an environment: %+v, %v", got, err)
	}
}

// deployHub is GitHub with a workflow that deploys, whose runs are given as
// "sha status conclusion", newest first. Their ids count down to 1.
func deployHub(t *testing.T, runs ...string) *hub {
	h := newHub(t)
	h.reply["GET "+repoPath+"/compare/"+headSHA+"..."+later] = `{"status":"ahead"}`
	h.reply["GET "+repoPath+"/compare/"+headSHA+"..."+older] = `{"status":"behind"}`
	h.reply["GET "+repoPath+"/deployments"] = `[]`
	var list []map[string]any
	for i, r := range runs {
		f := append(strings.Fields(r), "")
		one := map[string]any{"id": len(runs) - i, "workflow_id": 9, "name": "Deploy", "head_sha": f[0], "status": f[1], "conclusion": f[2], "run_attempt": 2}
		list = append(list, one)
		h.reply[fmt.Sprintf("GET %s/actions/runs/%d", repoPath, len(runs)-i)] = one
	}
	for _, of := range []string{"9/runs", "deploy.yml/runs?event=push&branch=main&per_page=50"} {
		h.reply["GET "+repoPath+"/actions/workflows/"+of] = map[string]any{"workflow_runs": list}
	}
	return h
}

// deployments are given as "sha run states", newest first.
func (h *hub) deployments(all ...string) {
	var list []map[string]any
	for i, d := range all {
		f := strings.Fields(d)
		id := len(all) - i
		list = append(list, map[string]any{"id": id, "sha": f[0]})
		var ss []map[string]any
		for _, s := range strings.Split(f[2], ",") {
			ss = append(ss, map[string]any{"state": s, "log_url": "https://github.com/o/r/actions/runs/" + f[1] + "/job/5"})
		}
		h.reply[fmt.Sprintf("GET %s/deployments/%d/statuses", repoPath, id)] = ss
	}
	h.reply["GET "+repoPath+"/deployments"] = list
}

func (h *hub) jobs(id int, jobs ...string) {
	var list []map[string]any
	for i, j := range jobs {
		f := strings.Fields(j)
		list = append(list, map[string]any{"id": 100*id + i, "name": f[0], "conclusion": f[1], "completed_at": "2026-01-02T03:0" + f[2] + ":00Z"})
		h.reply[fmt.Sprintf("GET %s/actions/jobs/%d/logs", repoPath, 100*id+i)] = "log of " + f[0]
	}
	h.reply[fmt.Sprintf("GET %s/actions/runs/%d/jobs", repoPath, id)] = map[string]any{"jobs": list}
}

// TestDeploy follows a deploy that a workflow makes, where the job that builds
// comes before the one that has the environment. With the workflow named, the
// answers are the same although GitHub refuses to show deployments. Only the end
// of the whole workflow counts then.
func TestDeploy(t *testing.T) {
	const ok, bad, done = " completed success", " completed failure", " completed cancelled"
	for name, tc := range map[string]struct {
		runs, deployments []string
		jobs              []string // of the commit's own run
		want              run.DeployState
		job               string // that Run names
		newer             bool
	}{
		"it builds": {
			[]string{headSHA + " in_progress", older + ok}, []string{older + " 1 success"}, nil, run.DeployPending, "", false},
		"the build failed": {
			[]string{headSHA + bad, older + ok}, []string{older + " 1 success"},
			[]string{"late failure 7", "build failure 5", "lint success 1"}, run.DeployFailed, "build", false},
		"the deploy failed": {
			[]string{headSHA + bad, older + ok}, []string{headSHA + " 2 failure,in_progress", older + " 1 success"},
			[]string{"build success 1", "deploy failure 5"}, run.DeployFailed, "deploy", false},
		"it is repeated": {
			[]string{headSHA + " queued", older + ok}, []string{headSHA + " 2 failure", older + " 1 success"}, nil, run.DeployPending, "", false},
		"it took too long": {
			[]string{headSHA + done, older + ok}, []string{headSHA + " 2 error", older + " 1 success"},
			[]string{"deploy cancelled 5"}, run.DeployFailed, "deploy", false},
		"it worked, and a job after it failed": {
			[]string{headSHA + bad}, []string{headSHA + " 1 success"}, []string{"tell failure 6"}, run.DeployConfirmed, "tell", false},
		"failed, and a later one carried it": {
			[]string{later + ok, headSHA + bad, older + ok}, []string{later + " 3 success", older + " 1 success"},
			[]string{"build failure 5"}, run.DeployConfirmed, "build", true},
		"failed, and a later one runs": {
			[]string{later + " queued", headSHA + bad, older + ok}, []string{headSHA + " 2 failure", older + " 1 success"},
			[]string{"deploy failure 5"}, run.DeployPending, "deploy", true},
		"both failed": {
			[]string{later + bad, headSHA + bad, older + ok}, []string{later + " 3 failure", headSHA + " 2 failure"},
			[]string{"deploy failure 5"}, run.DeployFailed, "deploy", true},
		"a later one took its place": {
			[]string{later + " in_progress", headSHA + done, older + ok}, []string{older + " 1 success"},
			[]string{"build cancelled 5"}, run.DeployPending, "", true},
		"it landed in a group": {
			[]string{later + bad, older + ok}, []string{older + " 1 success"}, []string{"build failure 5"}, run.DeployFailed, "build", false},
		"it does not start": {
			[]string{headSHA + " completed startup_failure", older + ok}, []string{older + " 1 success"}, nil, run.DeployFailed, "Deploy", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := deployHub(t, tc.runs...)
			h.deployments(tc.deployments...)
			own := len(tc.runs) - slices.IndexFunc(tc.runs, func(r string) bool { return strings.HasPrefix(r, older) })
			if own > len(tc.runs) {
				own = 0
			}
			h.jobs(own+1, tc.jobs...)
			for _, workflow := range []string{"", "deploy.yml"} {
				if workflow != "" {
					h.reply["GET "+repoPath+"/deployments"], h.code["GET "+repoPath+"/deployments"] = `{"message":"Resource not accessible by integration"}`, 403
					if _, err := h.client("dev").Deploy(t.Context(), headSHA); !isRefused(err) {
						t.Errorf("deployments nobody may read: %v", err)
					}
					if tc.job == "tell" {
						tc.want = run.DeployFailed
					}
				}
				got, err := h.deploysWith("dev", workflow).Deploy(t.Context(), headSHA)
				if err != nil || got.State != tc.want || got.Newer != tc.newer || got.Workflow != workflow {
					t.Fatalf("workflow %q: got %+v, %v; want %q and %t", workflow, got, err, tc.want, tc.newer)
				}
				job := ""
				if c := got.Run; c != nil {
					if job = c.Name; c.RunID != int64(own+1) || c.Attempt != 2 || c.JobID != 0 && c.Log != "log of "+c.Name {
						t.Errorf("workflow %q: its job is %+v", workflow, c)
					}
				}
				if job != tc.job {
					t.Errorf("workflow %q: it names the job %q, want %q", workflow, job, tc.job)
				}
			}
		})
	}
}

// TestDeployAsksLittle: what cannot change is asked for once.
func TestDeployAsksLittle(t *testing.T) {
	h := deployHub(t, headSHA+" in_progress", older+" completed success")
	h.deployments(older + " 1 success")
	g := h.client("dev")
	for range 3 {
		if _, err := g.Deploy(t.Context(), headSHA); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, s := range h.seen {
		if strings.Contains(s, "/compare/") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("it asked %d times whether one commit contains the other", n)
	}
}

func TestLanded(t *testing.T) {
	h := newHub(t)
	h.reply["GET "+repoPath+"/pulls/7"] = `{"number":7,"state":"closed","merged":true,"merged_at":"2026-01-02T03:04:05Z"}`
	h.reply["GET "+repoPath+"/pulls/7/files"] = `[{"filename":"a","status":"added"},{"filename":"b","status":"removed"},
		{"filename":"d","status":"renamed","previous_filename":"c"},{"filename":"e","status":"changed"}]`
	at, files, err := h.client("").Landed(t.Context(), 7)
	want := []run.DiffFile{{Path: "a", Status: "A"}, {Path: "b", Status: "D"}, {Path: "d", OldPath: "c", Status: "R"}, {Path: "e", Status: "M"}}
	got, _ := json.Marshal(files)
	if w, _ := json.Marshal(want); err != nil || string(got) != string(w) || !at.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("%s, %s, %v", at, got, err)
	}
}

// TestDeployThatFailsTwice is repeated right away and ten minutes later.
func TestDeployThatFailsTwice(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Deploys = func(_ string, try int) run.DeployState {
		if try < 3 {
			return run.DeployFailed
		}
		return run.DeployConfirmed
	}
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptLanded || !strings.Contains(a.Note, "passed when it was repeated") || n.hub.Redeploys() != 2 || a.Reruns != 0 {
		t.Errorf("%s after %d repeats, %d of them counted: %q\n%s", a.State, n.hub.Redeploys(), a.Reruns, a.Note, n.story())
	}
}

// TestDeployOfALaterMerge: the change reaches dev with the deploy of somebody
// else's, which started while the runner was away. Its own is not repeated.
func TestDeployOfALaterMerge(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerged })
	odd := &oddDeploy{Hub: n.hub, now: runner.Deploy{
		State: run.DeployPending, Newer: true, Run: &run.Check{Name: "deploy", RunID: 5, Attempt: 1, Conclusion: "failure", FinishedAt: n.clock.Now()},
	}}
	n.cfg.GitHub = odd
	n.start()
	n.minutes(20)
	if a := n.attempt("WL-1"); a.State != model.AttemptMerged || n.hub.Redeploys() != 0 {
		t.Errorf("%s after %d repeats\n%s", a.State, n.hub.Redeploys(), n.story())
	}
	odd.now.State = run.DeployConfirmed
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || !strings.Contains(a.Note, "a later one carried it") {
		t.Errorf("%s: %q\n%s", a.State, a.Note, n.story())
	}
}

// TestDeployByTheWorkflowsWord: the note says what is known, and no more.
func TestDeployByTheWorkflowsWord(t *testing.T) {
	for state, want := range map[run.DeployState]string{
		run.DeployConfirmed: "the workflow deploy.yml succeeded, and that counts as its deploy to dev",
		run.DeployPending:   "the workflow deploy.yml that deploys to dev is not confirmed after 30 minutes",
	} {
		n := one(t, nil, good)
		n.cfg.GitHub = &oddDeploy{Hub: n.hub, now: runner.Deploy{State: state, Workflow: "deploy.yml"}}
		n.start()
		n.play()
		if a := n.attempt("WL-1"); !strings.Contains(a.Note, want) || (a.State == model.AttemptLanded) != (state == run.DeployConfirmed) {
			t.Errorf("%s: %s: %q\n%s", state, a.State, a.Note, n.story())
		}
	}
}

// oddDeploy is GitHub with something to say about deploys.
type oddDeploy struct {
	*runnertest.Hub
	now runner.Deploy
}

func (o *oddDeploy) Deploy(context.Context, string) (runner.Deploy, error) { return o.now, nil }

// TestNewerDeployStopsTheRepeat has somebody merge between the look at the
// deploy and its repeat.
func TestNewerDeployStopsTheRepeat(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerged })
	odd := &oddDeploy{Hub: n.hub, now: runner.Deploy{
		State: run.DeployFailed, Run: &run.Check{Name: "deploy", RunID: 5, Attempt: 1, Conclusion: "failure", FinishedAt: n.clock.Now()},
	}}
	looks := 0
	n.cfg.GitHub = &onLook{oddDeploy: odd, look: func() {
		if looks++; looks == 2 {
			odd.now.State, odd.now.Newer = run.DeployPending, true
		}
	}}
	reruns := 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "github.RerunFailed" {
			reruns++
		}
		return runnertest.None
	}
	n.start()
	n.minutes(5)
	if looks < 2 || reruns != 0 {
		t.Errorf("it looked %d times and repeated the deploy %d times\n%s", looks, reruns, n.story())
	}
	n.r.Close()
}

type onLook struct {
	*oddDeploy
	look func()
}

func (o *onLook) Deploy(ctx context.Context, sha string) (runner.Deploy, error) {
	o.look()
	return o.oddDeploy.Deploy(ctx, sha)
}
