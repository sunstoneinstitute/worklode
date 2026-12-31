package runner_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

const (
	repoPath = "/repos/o/r"
	ghToken  = "ghs_nobodymayseethis"
	headSHA  = "1111111111111111111111111111111111111111"
	mainSHA  = "2222222222222222222222222222222222222222"
	ourApp   = "our-app[bot]"
)

// hub answers with canned bodies, by "METHOD path" or "METHOD path?query",
// and keeps what it was asked.
type hub struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	reply map[string]any // a string, or anything to encode
	code  map[string]int
	seen  []string
	sent  map[string]string // the last body, by the same key
	now   time.Time
	extra func(w http.ResponseWriter, r *http.Request) bool // true when it answered
}

func newHub(t *testing.T) *hub {
	h := &hub{
		t: t, code: map[string]int{}, sent: map[string]string{}, now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC),
		reply: map[string]any{
			"POST /graphql":   `{"data":{"viewer":{"login":"` + ourApp + `"}}}`,
			"GET " + repoPath: `{"default_branch":"main","allow_squash_merge":true,"allow_merge_commit":true}`,
			"GET " + repoPath + "/rules/branches/main":                         `[]`,
			"GET " + repoPath + "/pulls":                                       `[{"number":7}]`,
			"GET " + repoPath + "/pulls/7":                                     pullBody(`"state":"open"`),
			"GET " + repoPath + "/pulls/7/reviews":                             `[]`,
			"GET " + repoPath + "/commits/" + headSHA + "/check-runs":          `{"check_runs":[]}`,
			"GET " + repoPath + "/commits/" + headSHA + "/statuses":            `[]`,
			"GET " + repoPath + "/commits/" + headSHA + "/check-suites":        `{"check_suites":[]}`,
			"GET " + repoPath + "/compare/main..." + headSHA:                   `{"behind_by":0}`,
			"GET " + repoPath + "/compare/" + mainSHA + "..." + headSHA:        `{"behind_by":0}`,
			"GET " + repoPath + "/issues/7/events":                             `[]`,
			"GET " + repoPath + "/branches/main":                               `{"commit":{"sha":"` + mainSHA + `"}}`,
			"GET " + repoPath + "/actions/runs?event=merge_group&per_page=100": `{"workflow_runs":[]}`,
		},
	}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

// pullBody is a pull request of the run, unless fields names another user.
func pullBody(fields string) string {
	if !strings.Contains(fields, `"user":`) {
		fields += `,"user":{"login":"` + ourApp + `"}`
	}
	return fmt.Sprintf(`{"number":7,"node_id":"PR_7","title":"T","body":"B","mergeable":true,"mergeable_state":"clean",
		"updated_at":"2026-01-02T03:00:00Z","head":{"sha":%q},"base":{"ref":"main"},%s}`, headSHA, fields)
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, r.Method+" "+r.URL.RequestURI())
	h.sent[key] = string(body)
	if got := r.Header.Get("Authorization"); got != "Bearer "+ghToken && !strings.HasPrefix(r.URL.Path, "/storage") {
		h.t.Errorf("%s came with the authorization %q", key, got)
	}
	if h.extra != nil && h.extra(w, r) {
		return
	}
	full := r.Method + " " + r.URL.RequestURI()
	if _, ok := h.reply[full]; ok {
		key = full
	}
	reply, ok := h.reply[key]
	if !ok {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	if code := h.code[key]; code != 0 {
		w.WriteHeader(code)
	}
	if s, ok := reply.(string); ok {
		_, _ = io.WriteString(w, s)
		return
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func (h *hub) client(env string) *runner.GitHubREST { return h.deploysWith(env, "") }

func (h *hub) deploysWith(env, workflow string) *runner.GitHubREST {
	h.t.Helper()
	g, err := runner.NewGitHub(runner.GitHubConfig{
		Repository: "o/r", Token: runner.FixedToken(ghToken), BaseURL: h.srv.URL, Environment: env, DeployWorkflow: workflow, Now: func() time.Time { return h.now },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return g
}

func (h *hub) asked(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, s := range h.seen {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func (h *hub) pr(g *runner.GitHubREST) *run.PullRequest {
	h.t.Helper()
	pr, err := g.PullRequest(h.t.Context(), "b", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return pr
}

func requires(names ...string) string {
	var cs []string
	for _, n := range names {
		cs = append(cs, fmt.Sprintf(`{"context":%q,"integration_id":15368}`, n))
	}
	return `[{"type":"required_status_checks","parameters":{"required_status_checks":[` + strings.Join(cs, ",") + `]}}]`
}

func job(id int64, name, conclusion string, suite int64) string {
	state, end := "completed", `"2026-01-02T02:00:00Z"`
	if conclusion == "" {
		state, end = "in_progress", "null"
	}
	return fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"conclusion":%q,"completed_at":%s,
		"details_url":"https://github.com/o/r/actions/runs/%d/job/%d","app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":%d}}`,
		id, name, state, conclusion, end, 9000+suite, id, suite)
}

func jobs(js ...string) string { return `{"check_runs":[` + strings.Join(js, ",") + `]}` }

func TestNoPullRequest(t *testing.T) {
	h := newHub(t)
	h.reply["GET "+repoPath+"/pulls"] = `[]`
	if pr := h.pr(h.client("")); pr != nil {
		t.Errorf("got %+v", pr)
	}
	if h.asked("GET "+repoPath+"/pulls?direction=desc&head=o%3Ab&") != 1 {
		t.Errorf("asked %q", h.seen)
	}
}

func TestChecks(t *testing.T) {
	runs := "GET " + repoPath + "/commits/" + headSHA + "/check-runs"
	for name, tc := range map[string]struct {
		rules, runs, statuses, suites, run string
		age                                time.Duration // of the pull request's last change; 0 is long ago
		done                               bool
		want, order                        string
	}{
		"required, and the one that only sums up failed": {
			rules: requires("checks"), runs: jobs(job(1, "checks", "failure", 5), job(2, "unit", "failure", 5), job(3, "lint", "success", 5),
				job(4, "e2e", "cancelled", 5), job(5, "docs", "failure", 6)),
			done: true, want: "checks#1=failure e2e#1=cancelled unit#1=failure",
		},
		"required and passed, another of its run failed": {
			rules: requires("checks"), runs: jobs(job(1, "checks", "success", 5), job(2, "may fail", "failure", 5)),
			done: true, want: "checks#1=success",
		},
		"required and skipped, because another of its run failed": {
			rules: requires("gate"), runs: jobs(job(1, "gate", "skipped", 5), job(2, "unit", "failure", 5), job(3, "docs", "failure", 6)),
			done: true, want: "gate#1=skipped unit#1=failure",
		},
		"required and skipped, and nothing failed": {
			rules: requires("gate"), runs: jobs(job(1, "gate", "skipped", 5), job(2, "unit", "success", 5)),
			done: true, want: "gate#1=skipped",
		},
		"required and failed, another of its run goes on": {
			rules: requires("test"), runs: jobs(job(1, "test", "failure", 5), job(2, "slow", "", 5)),
			done: true, want: "test#1=failure(busy)",
		},
		"required and failed, a job of its run is still to come": {
			rules: requires("test"), runs: jobs(job(1, "test", "failure", 5)), run: `{"status":"in_progress","conclusion":null}`,
			done: true, want: "test#1=failure(busy)",
		},
		"required and failed, its run is over": {
			rules: requires("test"), runs: jobs(job(1, "test", "failure", 5)), run: `{"status":"completed","conclusion":"failure"}`,
			done: true, want: "test#1=failure",
		},
		"required, one missing": {
			rules: requires("test", "lint"), runs: jobs(job(1, "test", "success", 5), job(2, "docs", "failure", 5)),
			want: "test#1=success lint#0=",
		},
		"required and done, another still runs": {
			rules: requires("test"), runs: jobs(job(1, "test", "success", 5), job(2, "slow", "", 5)),
			done: true, want: "test#1=success",
		},
		"required, from another app": {
			rules: requires("test"), runs: strings.ReplaceAll(jobs(job(1, "test", "success", 5)), `"id":15368`, `"id":4`),
			want: "test#0=",
		},
		"required as a commit status": {
			rules: requires("cla"), statuses: `[{"state":"success","context":"cla","updated_at":"2026-01-02T02:00:00Z"},{"state":"failure","context":"cla"}]`,
			done: true, want: "cla#2=success",
		},
		"repeated in place": {
			rules: requires("test"), runs: jobs(job(3, "test", "", 5), job(1, "test", "success", 5), job(2, "test", "failure", 5)),
			want: "test#3=+",
		},
		"the same name in two workflows": {
			rules: requires("test"), runs: jobs(job(1, "test", "success", 5), job(2, "test", "failure", 6)),
			done: true, want: "test#1=success test#1=failure",
		},
		"none required": {
			runs: jobs(job(1, "test", "success", 5)), suites: `{"check_suites":[{"status":"completed","latest_check_runs_count":1,"app":{"slug":"github-actions"}},{"status":"queued","latest_check_runs_count":0,"app":{"slug":"some-app"}}]}`,
			done: true, want: "test#1=success",
		},
		"none required, a job waits for another": {
			runs: jobs(job(1, "test", "success", 5)), suites: `{"check_suites":[{"status":"in_progress","latest_check_runs_count":1,"app":{"slug":"github-actions"}}]}`,
			want: "test#1=success",
		},
		"none required, and another may still come": {
			runs: jobs(job(1, "test", "success", 5)), suites: `{"check_suites":[]}`, age: 59 * time.Second,
			want: "test#1=success",
		},
		"none required, a workflow is about to start": {suites: `{"check_suites":[{"status":"queued","latest_check_runs_count":0,"app":{"slug":"github-actions"}}]}`},
		"none required, and there is none":            {done: true}, // which the rules do not take for a pass
		"none required, and another task goes first": {
			runs: jobs(job(1, "test", "success", 5)), statuses: `[{"state":"pending","context":"worklode/deploy-order"},{"state":"success","context":"worklode/deploy-order"}]`,
			done: true, want: "test#1=success", order: "pending",
		},
		"none required, and only the deploy order is known": {
			statuses: `[{"state":"success","context":"worklode/deploy-order"}]`, done: true, order: "success",
		},
		"required, and another task goes first": {
			rules: requires("test", "worklode/deploy-order"), runs: jobs(job(1, "test", "success", 5)),
			statuses: `[{"state":"pending","context":"worklode/deploy-order"}]`, done: true, want: "test#1=success", order: "pending",
		},
		"required, and nothing goes first": {
			rules: requires("worklode/deploy-order", "test"), runs: jobs(job(1, "test", "success", 5)),
			statuses: `[{"state":"success","context":"worklode/deploy-order"},{"state":"pending","context":"worklode/deploy-order"}]`,
			done:     true, want: "test#1=success", order: "success",
		},
		"required, and the server has not said yet": {
			rules: requires("test", "worklode/deploy-order"), runs: jobs(job(1, "test", "success", 5)),
			done: true, want: "test#1=success", order: "pending",
		},
		"only the deploy order is required": {
			rules: requires("worklode/deploy-order"), runs: jobs(job(1, "test", "failure", 5)),
			statuses: `[{"state":"success","context":"worklode/deploy-order"}]`, done: true, want: "test#1=failure", order: "success",
		},
		"only the deploy order is required, and a check may still come": {
			rules: requires("worklode/deploy-order"), runs: jobs(job(1, "test", "success", 5)), age: 59 * time.Second,
			statuses: `[{"state":"success","context":"worklode/deploy-order"}]`, want: "test#1=success", order: "success",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			set := func(key, v string) {
				if v != "" {
					h.reply["GET "+repoPath+key] = v
				}
			}
			set("/rules/branches/main", tc.rules)
			set("/commits/"+headSHA+"/statuses", tc.statuses)
			set("/commits/"+headSHA+"/check-suites", tc.suites)
			set("/actions/runs/9005", tc.run)
			h.now = h.now.Add(cmp.Or(tc.age, time.Hour)) // the pull request changed at h.now
			if tc.runs != "" {
				h.reply[runs] = tc.runs
			}
			pr := h.pr(h.client(""))
			var got []string
			for _, c := range pr.Checks {
				s := fmt.Sprintf("%s#%d=%s", c.Name, c.Attempt, c.Conclusion)
				if c.PassedBefore {
					s += "+"
				}
				if c.RunBusy {
					s += "(busy)"
				}
				got = append(got, s)
			}
			if strings.Join(got, " ") != tc.want || pr.ChecksDone != tc.done || pr.DeployOrder != tc.order {
				t.Errorf("got %q, done %v, order %q; want %q, done %v, order %q", strings.Join(got, " "), pr.ChecksDone, pr.DeployOrder, tc.want, tc.done, tc.order)
			}
		})
	}
}

// TestFailedJobLog reads a log that GitHub keeps elsewhere, and fails to.
func TestFailedJobLog(t *testing.T) {
	h := newHub(t)
	h.reply["GET "+repoPath+"/rules/branches/main"] = requires("test")
	h.reply["GET "+repoPath+"/commits/"+headSHA+"/check-runs"] = jobs(job(1, "test", "failure", 5))
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token went to the storage")
		}
		if r.URL.Path == "/broken" {
			http.Error(w, "x", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, strings.Repeat("early\n", 400_000)+"2026-01-02T02:00:00.1234567Z ##[error]it broke\n")
	}))
	defer storage.Close()
	h.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == repoPath+"/actions/jobs/1/logs" {
			http.Redirect(w, r, storage.URL+"/broken?sig=secretsig", http.StatusFound)
			return true
		}
		return false
	}
	g := h.client("")
	// A log nobody can read is no reason to know nothing about the change, and
	// the next look tries again.
	if pr, err := g.PullRequest(t.Context(), "b", 0); err != nil || pr.Checks[0].Log != "" || pr.Checks[0].Conclusion != "failure" || !pr.ChecksDone {
		t.Errorf("with a log nobody can read: %+v, %v", pr, err)
	}
	h.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == repoPath+"/actions/jobs/1/logs" {
			http.Redirect(w, r, storage.URL+"/log", http.StatusFound)
			return true
		}
		return false
	}
	for range 2 {
		pr := h.pr(g)
		c := pr.Checks[0]
		if !strings.HasSuffix(c.Log, "##[error]it broke\n") || len(c.Log) != 1<<20 || c.JobID != 1 || c.RunID != 9005 {
			t.Errorf("job %d of run %d, log of %d bytes ending in %q", c.JobID, c.RunID, len(c.Log), c.Log[max(0, len(c.Log)-40):])
		}
	}
	if n := h.asked("GET " + repoPath + "/actions/jobs/1/logs"); n != 2 {
		t.Errorf("read the log %d times", n)
	}
	// One that has expired is no reason to know nothing about the change.
	h.extra = nil
	if pr := h.pr(h.client("")); pr.Checks[0].Log != "" || !pr.ChecksDone {
		t.Errorf("with the log gone: %+v", pr)
	}
}

func queueRules(h *hub) {
	h.reply["GET "+repoPath+"/rules/branches/main"] = strings.Replace(requires("test"), "[{", `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}},{`, 1)
	h.reply["GET "+repoPath+"/commits/"+headSHA+"/check-runs"] = jobs(job(1, "test", "success", 5))
}

func TestMergeQueueFacts(t *testing.T) {
	const added, out, byPerson, byUs = `{"event":"added_to_merge_queue","actor":{"login":"x"}}`,
		`{"event":"removed_from_merge_queue","actor":{"login":"github-merge-queue[bot]"}}`,
		`{"event":"removed_from_merge_queue","created_at":"2026-12-01T22:30:00Z","actor":{"login":"ann"}}`,
		`{"event":"removed_from_merge_queue","actor":{"login":"our-app[bot]"}}`
	for name, tc := range map[string]struct {
		events           string
		queued, dequeued bool
		times, fromQueue int
		takenOut         bool
	}{
		"never queued":         {``, false, false, 0, 0, false},
		"queued":               {added, true, false, 0, 0, false},
		"thrown out":           {added + "," + out, false, true, 1, 1, false},
		"thrown out and again": {added + "," + out + "," + added, true, false, 1, 0, false},
		"taken out":            {added + "," + byPerson, false, true, 0, 1, true},
		"taken out, and again": {added + "," + byPerson + "," + added, true, false, 0, 0, false},
		"taken out by us":      {added + "," + byUs, false, true, 0, 1, false},
		"thrown out last":      {added + "," + byPerson + "," + added + "," + out, false, true, 1, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			queueRules(h)
			h.reply["GET "+repoPath+"/issues/7/events"] = "[" + tc.events + "]"
			h.reply["GET "+repoPath+"/actions/runs"] = `{"workflow_runs":[
				{"head_branch":"gh-readonly-queue/main/pr-77-aaa","head_sha":"7777"},
				{"head_branch":"gh-readonly-queue/main/pr-7-bbb","head_sha":"3333"},
				{"head_branch":"gh-readonly-queue/main/pr-7-ccc","head_sha":"4444"}]}`
			delete(h.reply, "GET "+repoPath+"/actions/runs?event=merge_group&per_page=100")
			h.reply["GET "+repoPath+"/commits/3333/check-runs"] = jobs(job(8, "test", "failure", 6))
			h.reply["GET "+repoPath+"/commits/3333/statuses"] = `[]`
			pr := h.pr(h.client(""))
			n := 0
			for _, c := range pr.Checks {
				if c.FromQueue {
					n++
					if c.Conclusion != "failure" || c.JobID != 8 {
						t.Errorf("the queue's check is %+v", c)
					}
				}
			}
			if pr.Queued != tc.queued || pr.Dequeued != tc.dequeued || pr.Dequeues != tc.times || pr.TakenOut != tc.takenOut || n != tc.fromQueue || !pr.ChecksDone {
				t.Errorf("got %+v", pr)
			}
			if tc.takenOut && !pr.LeftQueueAt.Equal(time.Date(2026, 12, 1, 22, 30, 0, 0, time.UTC)) {
				t.Errorf("it left the queue at %s", pr.LeftQueueAt)
			}
		})
	}
}

func TestPullRequestStates(t *testing.T) {
	for name, tc := range map[string]struct {
		fields string
		change func(h *hub)
		ok     func(p *run.PullRequest) bool
	}{
		"open":             {`"state":"open"`, nil, func(p *run.PullRequest) bool { return p.Open && !p.Behind && !p.ReviewOpen && !p.Conflicting }},
		"merged":           {`"state":"closed","merged":true,"merge_commit_sha":"abc"`, nil, func(p *run.PullRequest) bool { return p.Merged && !p.Open && p.MergeSHA == "abc" }},
		"closed":           {`"state":"closed","merge_commit_sha":"abc"`, nil, func(p *run.PullRequest) bool { return !p.Merged && !p.Open && p.MergeSHA == "" }},
		"conflict":         {`"state":"open","mergeable_state":"dirty"`, nil, func(p *run.PullRequest) bool { return p.Conflicting }},
		"review asked for": {`"state":"open","requested_reviewers":[{"login":"ann"}]`, nil, func(p *run.PullRequest) bool { return p.ReviewOpen }},
		"changes asked for": {`"state":"open"`, func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7/reviews"] = `[{"state":"APPROVED","user":{"login":"ann"}},{"state":"CHANGES_REQUESTED","user":{"login":"ann"}},{"state":"COMMENTED","user":{"login":"ann"}}]`
		}, func(p *run.PullRequest) bool { return p.ReviewOpen }},
		"changes made and approved": {`"state":"open"`, func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7/reviews"] = `[{"state":"CHANGES_REQUESTED","user":{"login":"ann"}},{"state":"APPROVED","user":{"login":"ann"}}]`
		}, func(p *run.PullRequest) bool { return !p.ReviewOpen }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.reply["GET "+repoPath+"/pulls/7"] = strings.Replace(pullBody(tc.fields), `"mergeable_state":"clean",`, "", 1)
			if tc.change != nil {
				tc.change(h)
			}
			if pr := h.pr(h.client("")); !tc.ok(pr) {
				t.Errorf("got %+v", pr)
			}
		})
	}
}

// TestWhatLandedSince reads what the rules need to merge on old checks, or not.
func TestWhatLandedSince(t *testing.T) {
	const strict = `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"test"}]}}]`
	many := "[" + strings.Repeat(`{"filename":"x"},`, 299) + `{"filename":"x"}]`
	for name, tc := range map[string]struct {
		rules, state, files string // no files: the change is not behind
		running             bool
		want                run.PullRequest
	}{
		"on top of main":           {rules: strict, want: run.PullRequest{Main: mainSHA, Since: []string{}}},
		"behind":                   {rules: requires("test"), files: `[{"filename":"a.go"},{"filename":"b.go","previous_filename":"c.go"}]`, want: run.PullRequest{Behind: true, Main: mainSHA, Since: []string{"a.go", "b.go", "c.go"}}},
		"behind, by empty commits": {rules: requires("test"), files: `[]`, want: run.PullRequest{Behind: true, Main: mainSHA, Since: []string{}}},
		"behind by too much":       {rules: requires("test"), files: many, want: run.PullRequest{Behind: true, Main: mainSHA}},
		"a ruleset wants it new":   {rules: strict, files: `[{"filename":"a.go"}]`, want: run.PullRequest{Behind: true, Outdated: true, Main: mainSHA, Since: []string{"a.go"}}},
		"an older rule wants it":   {rules: requires("test"), state: "behind", files: `[{"filename":"a.go"}]`, want: run.PullRequest{Behind: true, Outdated: true, Main: mainSHA, Since: []string{"a.go"}}},
		"its checks still run":     {rules: requires("test"), files: `[{"filename":"a.go"}]`, running: true, want: run.PullRequest{Behind: true}},
		"a merge queue":            {rules: strings.Replace(strict, "[{", `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}},{`, 1), files: `[{"filename":"a.go"}]`, want: run.PullRequest{Behind: true, Queue: true}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.reply["GET "+repoPath+"/rules/branches/main"] = tc.rules
			h.reply["GET "+repoPath+"/commits/"+headSHA+"/check-runs"] = jobs(job(1, "test", "success", 5))
			if tc.running {
				h.reply["GET "+repoPath+"/commits/"+headSHA+"/check-runs"] = jobs(job(1, "test", "", 5))
			}
			if tc.state != "" {
				h.reply["GET "+repoPath+"/pulls/7"] = strings.Replace(pullBody(`"state":"open"`), `"mergeable_state":"clean"`, fmt.Sprintf(`"mergeable_state":%q`, tc.state), 1)
			}
			if tc.files != "" {
				h.reply["GET "+repoPath+"/compare/main..."+headSHA] = `{"behind_by":2}`
				h.reply["GET "+repoPath+"/compare/"+mainSHA+"..."+headSHA] = `{"behind_by":2}`
				h.reply["GET "+repoPath+"/compare/"+headSHA+"..."+mainSHA] = `{"files":` + tc.files + `}`
			}
			pr := h.pr(h.client(""))
			got := run.PullRequest{Behind: pr.Behind, Queue: pr.Queue, Outdated: pr.Outdated, Main: pr.Main, Since: pr.Since}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestOpenPullRequest(t *testing.T) {
	h := newHub(t)
	g := h.client("")
	pulls := "POST " + repoPath + "/pulls"
	patch := "PATCH " + repoPath + "/pulls/7"
	h.reply[pulls] = pullBody(`"state":"open"`)
	h.reply[patch] = pullBody(`"state":"open"`)

	if pr, err := g.OpenPullRequest(t.Context(), "b", "T", "B", runner.Own{}); err != nil || pr.Number != 7 {
		t.Fatalf("%+v, %v", pr, err)
	}
	if h.sent[pulls]+h.sent[patch] != "" {
		t.Error("it wrote although nothing had to change")
	}
	if _, err := g.OpenPullRequest(t.Context(), "b", "New", "B", runner.Own{}); err != nil || !strings.Contains(h.sent[patch], `"title":"New"`) {
		t.Errorf("update: %v, sent %s", err, h.sent[patch])
	}
	sent := h.sent[patch]
	for by, want := range map[string]string{`{"login":"carol"}`: "carol", `{"login":"another-app[bot]"}`: "another-app[bot]", `null`: "somebody"} {
		h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","user":` + by)
		if pr, err := g.OpenPullRequest(t.Context(), "b", "Newer", "B", runner.Own{}); err != nil || pr.OpenedBy != want || h.sent[pulls]+h.sent[patch] != sent {
			t.Errorf("one that %s has opened: %+v, %v, sent %s", want, pr, err, h.sent[patch])
		}
		if pr := h.pr(g); pr.OpenedBy != want || len(pr.Checks) > 0 {
			t.Errorf("one that %s has opened is %+v", want, pr)
		}
	}
	h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed"`)
	if _, err := g.OpenPullRequest(t.Context(), "b", "T", "B", runner.Own{}); err != nil || !strings.Contains(h.sent[pulls], `"head":"b"`) || !strings.Contains(h.sent[pulls], `"base":"main"`) || !strings.Contains(h.sent[pulls], `"draft":true`) {
		t.Errorf("open after a closed one: %v, sent %s", err, h.sent[pulls])
	}
	at := time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)
	h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","merged":true,"created_at":"2026-01-02T02:00:00Z"`)
	for what, own := range map[string]runner.Own{"its number": {Number: 7}, "its commit": {Heads: []string{headSHA}}, "its time": {Since: at}} {
		delete(h.sent, pulls)
		if pr, err := g.OpenPullRequest(t.Context(), "b", "New", "B", own); err != nil || pr.Number != 7 || pr.Open || !pr.Merged || h.sent[pulls]+h.sent[patch] != sent {
			t.Errorf("known by %s, the attempt's own that merged: %+v, %v, sent %s", what, pr, err, h.sent[pulls])
		}
	}
	if (runner.Own{Number: 8, Since: at, Heads: []string{headSHA}}).Is(7, headSHA, at) || (runner.Own{Since: at.Add(1)}).Is(7, headSHA, at) {
		t.Error("somebody else's counts as the attempt's own")
	}
	h.code[pulls], h.reply[pulls] = 422, `{"message":"Validation Failed","errors":[{"message":"No commits between main and b"}]}`
	var re *runner.RefusedError
	if _, err := g.OpenPullRequest(t.Context(), "b", "T", "B", runner.Own{}); !errors.As(err, &re) || !strings.Contains(err.Error(), "No commits between") {
		t.Errorf("refused: %v", err)
	}
}

// TestOtherBase is a pull request that a person has pointed at another branch
// than the default one.
func TestOtherBase(t *testing.T) {
	const pull, put = "GET " + repoPath + "/pulls/7", "PUT " + repoPath + "/pulls/7/merge"
	for what, state := range map[string]string{
		"open": `"state":"open"`, "closed": `"state":"closed"`, "merged": `"state":"closed","merged":true,"merge_commit_sha":"abc"`,
	} {
		h := newHub(t)
		h.reply[put] = `{}`
		if pr := h.pr(h.client("")); pr.OtherBase != "" {
			t.Errorf("one to the default branch goes to %q", pr.OtherBase)
		}
		h.reply[pull] = strings.Replace(pullBody(state), `"ref":"main"`, `"ref":"release-1"`, 1)
		if pr := h.pr(h.client("")); pr.OtherBase != "release-1" {
			t.Errorf("%s: it goes to %q", what, pr.OtherBase)
		}
		err := h.client("").Merge(t.Context(), 7, headSHA, time.Time{})
		if !isRefused(err) || !strings.Contains(err.Error(), "merge pull request #7: it goes to release-1, which is not the default branch") || h.sent[put] != "" {
			t.Errorf("%s: the merge says %v, and sent %s", what, err, h.sent[put])
		}
	}
}

func TestMergeWithoutQueue(t *testing.T) {
	put := "PUT " + repoPath + "/pulls/7/merge"
	for name, tc := range map[string]struct {
		pull, rules string
		code        int
		msg         string
		head        string
		want        func(error) bool
		method      string
	}{
		"merges":                        {want: func(err error) bool { return err == nil }, method: "squash"},
		"the rules want another method": {rules: `[{"type":"pull_request","parameters":{"allowed_merge_methods":["merge"]}}]`, want: func(err error) bool { return err == nil }, method: "merge"},
		"merged before":                 {pull: `"state":"closed","merged":true`, want: func(err error) bool { return err == nil }},
		"closed":                        {pull: `"state":"closed"`, want: isRefused},
		"another head":                  {head: mainSHA, want: func(err error) bool { return errors.Is(err, runner.ErrHeadMoved) }},
		"another head just now":         {code: 409, msg: "Head branch was modified. Review and try the merge again.", want: func(err error) bool { return errors.Is(err, runner.ErrHeadMoved) }, method: "squash"},
		"not mergeable":                 {code: 405, msg: "Pull Request is not mergeable", want: isRefused, method: "squash"},
		"main moved":                    {code: 405, msg: "Base branch was modified. Review and try the merge again.", want: func(err error) bool { return err != nil && !isRefused(err) }, method: "squash"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			if tc.pull != "" {
				h.reply["GET "+repoPath+"/pulls/7"] = pullBody(tc.pull)
			}
			if tc.rules != "" {
				h.reply["GET "+repoPath+"/rules/branches/main"] = tc.rules
			}
			h.reply[put] = fmt.Sprintf(`{"message":%q}`, tc.msg)
			h.code[put] = tc.code
			head := tc.head
			if head == "" {
				head = headSHA
			}
			if err := h.client("").Merge(t.Context(), 7, head, time.Time{}); !tc.want(err) {
				t.Errorf("got %v", err)
			}
			want := ""
			if tc.method != "" {
				want = fmt.Sprintf(`{"merge_method":%q,"sha":%q}`, tc.method, headSHA)
			}
			if h.sent[put] != want {
				t.Errorf("sent %q, want %q", h.sent[put], want)
			}
		})
	}
}

func isRefused(err error) bool {
	var re *runner.RefusedError
	return errors.As(err, &re)
}

// TestNoMergeBeginsAfterTheEnd asks for a merge when the run's time is up:
// what has merged before is fine, and nothing new is asked for.
func TestNoMergeBeginsAfterTheEnd(t *testing.T) {
	for name, rules := range map[string]func(*hub){"queue": queueRules, "no queue": func(*hub) {}} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			rules(h)
			h.reply["POST /graphql"], h.reply["PUT "+repoPath+"/pulls/7/merge"] = `{"data":{}}`, `{}`
			if err := h.client("").Merge(t.Context(), 7, headSHA, h.now); !errors.Is(err, runner.ErrTooLate) {
				t.Errorf("got %v", err)
			}
			if n := h.asked("POST") + h.asked("PUT"); n != 0 {
				t.Errorf("asked %q", h.seen)
			}
			if err := h.client("").Merge(t.Context(), 7, headSHA, h.now.Add(1)); err != nil || h.asked("POST")+h.asked("PUT") != 1 {
				t.Errorf("just before the end: %v, asked %q", err, h.seen)
			}
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","merged":true`)
			if err := h.client("").Merge(t.Context(), 7, headSHA, h.now); err != nil {
				t.Errorf("it has merged already: %v", err)
			}
		})
	}
}

// TestRepositoryWithoutRules is a private one on a plan that has none. GitHub
// refuses to say so in any other way.
func TestRepositoryWithoutRules(t *testing.T) {
	h := newHub(t)
	const rules = "GET " + repoPath + "/rules/branches/main"
	h.reply[rules] = `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`
	h.code[rules] = http.StatusForbidden
	h.reply["GET "+repoPath+"/commits/"+headSHA+"/check-runs"] = jobs(job(1, "test", "success", 5))
	h.now = h.now.Add(time.Hour)
	if pr := h.pr(h.client("")); !pr.ChecksDone || len(pr.Checks) != 1 {
		t.Errorf("got %+v", pr)
	}
	h.reply[rules] = `{"message":"Resource not accessible by integration"}`
	if _, err := h.client("").PullRequest(t.Context(), "b", 0); err == nil {
		t.Error("a token that may not read the rules passed for a repository without any")
	}
}

func TestMergeWithQueue(t *testing.T) {
	h := newHub(t)
	queueRules(h)
	g := h.client("")
	const post = "POST /graphql"
	h.reply[post] = `{"data":{}}`
	if err := g.Merge(t.Context(), 7, headSHA, h.now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if s := h.sent[post]; !strings.Contains(s, "enqueuePullRequest") || !strings.Contains(s, `"head":"`+headSHA) || !strings.Contains(s, "PR_7") {
		t.Errorf("sent %s", s)
	}

	// GitHub refuses in words that nobody knows. Only what it shows counts.
	head, in := headSHA, false
	h.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path != "/graphql":
			return false
		case strings.Contains(h.sent[post], "isInMergeQueue"):
			fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"id":"PR_7","headRefOid":%q,"isInMergeQueue":%t}}}}`, head, in)
		default:
			fmt.Fprint(w, `{"errors":[{"message":"Pull request is not eligible"}]}`)
		}
		return true
	}
	merge := func() error { return g.Merge(t.Context(), 7, headSHA, h.now.Add(time.Second)) }
	if err := merge(); !isRefused(err) {
		t.Errorf("refused: %v", err)
	}
	if in = true; merge() != nil {
		t.Errorf("queued before: %v", merge())
	}
	if head = mainSHA; !errors.Is(merge(), runner.ErrHeadMoved) {
		t.Errorf("something else is queued: %v", merge())
	}
	if h.asked("PUT ") != 0 {
		t.Error("it merged past the queue")
	}
}

// TestUnqueue always tells GitHub to take it out. Whether it is in the queue GitHub
// may show late, so that only explains a refusal: also of what is closed or merged by
// then, which is in no queue either.
func TestUnqueue(t *testing.T) {
	const post = "POST /graphql"
	for _, in := range []string{"true", "false", "null"} {
		for _, refuses := range []bool{false, true} {
			h, sent := newHub(t), 0
			queueRules(h)
			h.extra = func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.URL.Path != "/graphql":
					return false
				case strings.Contains(h.sent[post], "isInMergeQueue"):
					fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"id":"PR_7","headRefOid":%q,"isInMergeQueue":%s}}}}`, headSHA, in)
					return true
				case strings.Contains(h.sent[post], "dequeuePullRequest") && strings.Contains(h.sent[post], "PR_7"):
					sent++
				}
				if refuses {
					fmt.Fprint(w, `{"errors":[{"message":"Pull request is not eligible"}]}`)
				} else {
					fmt.Fprint(w, `{"data":{}}`)
				}
				return true
			}
			err := h.client("").Unqueue(t.Context(), 7)
			if sent != 1 || isRefused(err) != (refuses && in != "false") || err != nil && !isRefused(err) {
				t.Errorf("in the queue %s, refused %t: told GitHub %d times, %v", in, refuses, sent, err)
			}
		}
	}
}

func TestRerunFailed(t *testing.T) {
	path := repoPath + "/actions/runs/9005"
	for name, tc := range map[string]struct{ state, want string }{
		"failed":         {`{"status":"completed","conclusion":"failure"}`, "/rerun-failed-jobs"},
		"never started":  {`{"status":"completed","conclusion":"startup_failure"}`, "/rerun"},
		"still runs":     {`{"status":"in_progress","conclusion":null}`, "busy"},
		"passed already": {`{"status":"completed","conclusion":"success"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.reply["GET "+path] = tc.state
			h.reply["POST "+path+"/rerun"], h.reply["POST "+path+"/rerun-failed-jobs"] = `{}`, `{}`
			err := h.client("").RerunFailed(t.Context(), 9005)
			var got []string
			if errors.Is(err, runner.ErrRunBusy) {
				got = append(got, "busy")
			} else if err != nil {
				t.Fatal(err)
			}
			for _, s := range h.seen {
				if rest, ok := strings.CutPrefix(s, "POST "+path); ok {
					got = append(got, rest)
				}
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

// TestPolite asks for what it knows with the ETag, and stops asking when
// GitHub says so.
func TestPolite(t *testing.T) {
	h := newHub(t)
	unchanged := 0
	limited := ""
	h.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if limited != "" {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(h.now.Add(7*time.Minute).Unix()))
			http.Error(w, `{"message":"`+limited+`"}`, http.StatusForbidden)
			return true
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			unchanged++
			w.WriteHeader(http.StatusNotModified)
			return true
		}
		w.Header().Set("ETag", `"v1"`)
		return false
	}
	g := h.client("")
	first := h.pr(g)
	before := len(h.seen)
	if again := h.pr(g); again.HeadSHA != first.HeadSHA || unchanged != len(h.seen)-before {
		t.Errorf("%d of %d requests were conditional; %+v", unchanged, len(h.seen)-before, again)
	}

	limited = "API rate limit exceeded for " + ghToken
	_, err := g.PullRequest(t.Context(), "b", 0)
	if err == nil || isRefused(err) || strings.Contains(err.Error(), ghToken) {
		t.Errorf("rate limited: %v", err)
	}
	limited = ""
	before = len(h.seen)
	h.now = h.now.Add(6 * time.Minute)
	if _, err := g.PullRequest(t.Context(), "b", 0); err == nil || len(h.seen) != before {
		t.Errorf("it asked before the time GitHub named: %v", err)
	}
	h.now = h.now.Add(2 * time.Minute)
	h.pr(g)
}

func TestWhichErrorsAreFinal(t *testing.T) {
	for code, final := range map[int]bool{401: false, 403: true, 404: true, 422: true, 500: false, 502: false} {
		h := newHub(t)
		h.code["GET "+repoPath+"/pulls"], h.reply["GET "+repoPath+"/pulls"] = code, `{"message":"no `+ghToken+`"}`
		_, err := h.client("").PullRequest(t.Context(), "b", 0)
		if err == nil || isRefused(err) != final || strings.Contains(err.Error(), ghToken) {
			t.Errorf("%d gives %v", code, err)
		}
	}
	h := newHub(t)
	h.srv.Close()
	if _, err := h.client("").PullRequest(t.Context(), "b", 0); err == nil || isRefused(err) {
		t.Errorf("no answer gives %v", err)
	}
}

func TestDefaultBranch(t *testing.T) {
	h := newHub(t)
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/check-runs"] = jobs(job(1, "test", "failure", 5), job(2, "lint", "success", 5), job(3, "e2e", "", 5))
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/statuses"] = `[]`
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/check-suites"] = `{"check_suites":[]}`
	g := h.client("")
	if sha, err := g.DefaultBranchHead(t.Context()); err != nil || sha != mainSHA {
		t.Errorf("%s, %v", sha, err)
	}
	if cs, err := g.DefaultBranchFailures(t.Context()); err != nil || len(cs) != 1 || cs[0].Name != "test" {
		t.Errorf("%+v, %v", cs, err)
	}
}

// TestCutLog has a test fail long before the job ends.
func TestCutLog(t *testing.T) {
	stamp := "2026-01-02T02:00:00.1234567Z "
	var log strings.Builder
	line := func(s string) { log.WriteString(stamp + s + "\n") }
	for i := range 1000 {
		line(fmt.Sprintf("ok package%d", i))
	}
	line("\x1b[31m--- FAIL: TestThing\x1b[0m")
	line("    thing_test.go:7: it is broken")
	for i := range 1000 {
		line(fmt.Sprintf("ok later%d", i))
	}
	line("##[error]Process completed with exit code 1.")
	for range 50 {
		line("Post job cleanup.")
	}
	got := runner.CutLog(log.String())
	for _, want := range []string{"--- FAIL: TestThing\n    thing_test.go:7: it is broken\n", "ok later999\n##[error]Process", "..."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in\n%s", want, got)
		}
	}
	if strings.Contains(got, stamp) || strings.Contains(got, "\x1b") || strings.Contains(got, "ok later500\n") || strings.Count(got, "cleanup") > 10 {
		t.Errorf("too much is left:\n%s", got)
	}
	if n := len(runner.CutLog(strings.Repeat(strings.Repeat("x", 5000)+"\n", 300))); n > 16_000 {
		t.Errorf("a wide log is cut to %d bytes", n)
	}
	if got := runner.CutLog(""); got != "" {
		t.Errorf("no log gives %q", got)
	}
}
