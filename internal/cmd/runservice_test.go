package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	rules "github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// serveRuns is a server with several runs in two projects. No task is ready.
type serveRuns struct {
	t     *testing.T
	clock *runnertest.Clock

	mu     sync.Mutex
	runs   map[int64]*runnertest.Server
	down   bool
	no     string // the part of GitHub's paths that it refuses
	busy   bool   // says that it cannot hand out a task now, so that no run ends
	mute   string // the path that it cannot answer
	taken  func() // called when a runner takes a run, before the answer
	theirs int64  // the run that this machine's token may not take up
	token  string // what it lets in
	asked  int    // how often for the list

	wanted int           // how often a runner wanted a task
	behind time.Duration // how far its clock is behind this machine's

	metrics runMetrics  // what a service that is started next records into
	plan    planOptions // and how it pays
}

func (n *serveRuns) add(id int64, change func(*model.Run)) {
	s := runnertest.NewServer(&runnertest.Calls{}, n.clock, runnertest.Limits())
	s.Change(func(r *model.Run) {
		r.ID, r.PolicyVersion, r.Limits.Projects, r.Limits.BudgetMicros = id, rules.PolicyVersion, []string{"here"}, 10_000_000
		if change != nil {
			change(r)
		}
	})
	n.set(func() { n.runs[id] = s })
}

func (n *serveRuns) set(fn func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	fn()
}

func (n *serveRuns) state(id int64) model.RunState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.runs[id].Record().State
}

func (n *serveRuns) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.behind != 0 {
		w.Header().Set("Date", time.Now().Add(-n.behind).UTC().Format(http.TimeFormat))
	}
	switch {
	case n.down, n.mute != "" && n.mute == r.URL.Path:
		w.WriteHeader(http.StatusBadGateway)
		return
	case r.Header.Get("Authorization") != "Bearer "+n.token:
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	answer := func(v any, err error) {
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			v = model.ErrorResponse{Error: err.Error()}
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/api/v1/model-prices":
		answer(model.ModelPriceListResponse{Prices: []model.ModelPrice{{Model: "m", Speed: "standard", Currency: "USD", InputMicros: 1, OutputMicros: 1}}}, nil)
		return
	case "/api/v1/projects":
		answer(model.ProjectListResponse{Projects: []model.Project{
			{ID: "here", Repos: []model.RepoMapping{{Repo: "O/r"}}}, {ID: "there", Repos: []model.RepoMapping{{Repo: "o/other"}}}}}, nil)
		return
	case "/api/v1/runs":
		project := r.URL.Query().Get("project")
		if project == "" {
			n.asked++
		}
		var out model.RunListResponse
		for _, s := range n.runs {
			run := s.Record()
			if project != "" && !slices.Contains(run.Limits.Projects, project) {
				continue
			}
			for _, a := range run.Attempts {
				if a.EndedAt == nil {
					run.OpenAttempts++
				}
			}
			run.Attempts = nil
			out.Runs = append(out.Runs, run)
		}
		slices.SortFunc(out.Runs, func(a, b model.Run) int { return int(b.ID - a.ID) }) // newest first
		answer(out, nil)
		return
	}
	var id int64
	var rest string
	if _, err := fmt.Sscanf(r.URL.Path+"/", "/api/v1/runs/%d/%s", &id, &rest); err != nil && id == 0 || n.runs[id] == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	s := n.runs[id]
	switch strings.Trim(rest, "/") {
	case "":
		answer(s.Run(r.Context(), id))
	case "runner":
		var in model.RunnerInput
		_ = json.Unmarshal(body, &in)
		if in.Epoch == 0 && id == n.theirs {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"ann started it: forbidden"}`)
			return
		}
		if in.Epoch == 0 && n.taken != nil {
			n.taken()
		}
		answer(s.RunnerBeat(r.Context(), id, in))
	case "attempts":
		n.wanted++
		if n.busy {
			answer(nil, errors.New("not now"))
			return
		}
		var in model.NextAttemptInput
		_ = json.Unmarshal(body, &in)
		answer(s.NextAttempt(r.Context(), id, in))
	case "stop":
		var in model.EndRunInput
		_ = json.Unmarshal(body, &in)
		answer(s.EndRun(r.Context(), id, in))
	default:
		n.t.Errorf("nobody expected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// github answers what the runner reads before it begins.
func (n *serveRuns) github(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	reply := "[]"
	switch path := strings.TrimPrefix(r.URL.Path, "/repos/o/r"); {
	case n.no != "" && strings.Contains(path, n.no):
		w.WriteHeader(http.StatusForbidden)
		reply = `{"message":"Resource not accessible by integration"}`
	case path == "":
		reply = `{"default_branch":"main"}`
	case path == "/branches/main":
		reply = `{"commit":{"sha":"1111111111111111111111111111111111111111"}}`
	case strings.HasSuffix(path, "/check-runs"), strings.HasSuffix(path, "/check-suites"), path == "/actions/runs":
		reply = "{}"
	case path == "/graphql":
		reply = `{"data":{"viewer":{"login":"night[bot]"},"repository":{"planFeatures":{"draftPullRequests":true}}}}`
	}
	_, _ = io.WriteString(w, reply)
}

// serving is a service that runs beside the test.
type serving struct {
	t    *testing.T
	sigs chan os.Signal
	done chan error
	mu   sync.Mutex
	said []string
}

func (s *serving) say(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said = append(s.said, line)
}

func (s *serving) story() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.said, "\n")
}

func (s *serving) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("no %s:\n%s", what, s.story())
		}
	}
}

func (s *serving) leave(sig os.Signal) {
	s.t.Helper()
	s.sigs <- sig
	select {
	case err := <-s.done:
		if err != nil {
			s.t.Errorf("it left with %v\n%s", err, s.story())
		}
	case <-time.After(20 * time.Second):
		s.t.Fatalf("it did not leave:\n%s", s.story())
	}
}

// drove returns the runs in the order in which they were driven.
func (s *serving) drove() (ids []string) {
	for line := range strings.SplitSeq(s.story(), "\n") {
		if _, rest, ok := strings.Cut(line, "drives run "); ok {
			ids = append(ids, strings.TrimSuffix(rest, " now."))
		}
	}
	return ids
}

func serviceBed(t *testing.T, starters ...string) (n *serveRuns, creds, state string, start func(model string) *serving) {
	clearCredentials(t)
	t.Setenv("HOME", t.TempDir())
	n = &serveRuns{t: t, clock: runnertest.NewClock(), runs: map[int64]*runnertest.Server{}, token: "wl_runner"}
	_ = n.clock.Sleep(t.Context(), time.Until(n.clock.Now())*-1) // the runs begin now
	srv := httptest.NewServer(n)
	t.Cleanup(srv.Close)
	hub := httptest.NewServer(http.HandlerFunc(n.github))
	t.Cleanup(hub.Close)
	t.Setenv("LODE_SERVER", srv.URL)
	creds = t.TempDir()
	put(t, filepath.Join(creds, "lode-token"), "wl_runner")
	put(t, filepath.Join(creds, "provider-key"), "provider-secret")
	state = t.TempDir()
	return n, creds, state, func(model string) *serving {
		// One credential comes from the environment, which is empty after that.
		t.Setenv(credGitHubToken, "ghs_secret")
		s := &serving{t: t, sigs: make(chan os.Signal, 4), done: make(chan error, 1)}
		o := serveOptions{stateDir: state, githubRepo: "o/r", githubURL: hub.URL, gitURL: filepath.Join(state, "no-such-origin"), sandbox: "process", model: model, providerURL: "https://provider.example", askEvery: 20 * time.Millisecond, maxBudget: 50_000_000, starters: starters,
			author: "Agents <agents@example.com>", credentials: creds, parallel: 1, interval: 10 * time.Millisecond, stop: stopOptions{within: time.Minute}, metrics: n.metrics, plan: n.plan}
		getenv := credentialVariables()
		cmd := newRunServeCmd()
		cmd.SetContext(t.Context())
		go func() { s.done <- serveAll(t.Context(), cmd, o, getenv, s.sigs, s.say) }()
		return s
	}
}

// TestRunServeWithoutARun drives what is meant for its repository, one after
// another, and names once what it must refuse.
func TestRunServeWithoutARun(t *testing.T) {
	n, creds, state, start := serviceBed(t)
	now := time.Now()
	n.add(2, func(r *model.Run) { r.PolicyVersion = "0" })
	n.add(3, func(r *model.Run) { r.Limits.Projects = []string{"there"} })
	n.add(4, func(r *model.Run) { r.Runner, r.RunnerSeenAt = "somebody-else", &now })
	n.add(5, func(r *model.Run) { r.State = model.RunEnded })
	n.add(7, nil)
	n.add(6, nil)
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	if got := s.drove(); !slices.Equal(got, []string{"6", "7"}) || n.state(6) != model.RunEnded || n.state(7) != model.RunEnded {
		t.Errorf("it drove %v\n%s", got, s.story())
	}

	// A person starts another one. Meanwhile somebody changed the token.
	put(t, filepath.Join(creds, "lode-token"), "wl_other")
	n.set(func() { n.token = "wl_other" })
	n.add(8, nil)
	s.until("run 8", func() bool { return strings.Count(s.story(), "Waiting") == 2 })
	if n.state(8) != model.RunEnded {
		t.Errorf("run 8 is not over:\n%s", s.story())
	}

	// The server is away for a moment.
	n.set(func() { n.down = true })
	time.Sleep(100 * time.Millisecond)
	n.set(func() { n.down, n.asked = false, 0 })
	s.until("question", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 1 })
	if got := s.drove(); !slices.Equal(got, []string{"6", "7", "8"}) {
		t.Errorf("it drove %v", got)
	}
	s.leave(syscall.SIGTERM)
	story := strings.ReplaceAll(s.story(), state, "") // its name has a random number
	if strings.Count(story, "Run 2 is skipped") != 1 || !strings.Contains(story, `authorized under version "0"`) {
		t.Errorf("run 2 is not named once:\n%s", story)
	}
	if strings.Contains(story, "Trouble: the server") || strings.Contains(story, "502") {
		t.Errorf("it speaks of a short outage:\n%s", story)
	}
	if got := strings.Count(story, "Waiting"); got != 2 {
		t.Errorf("it says %d times that it waits:\n%s", got, story)
	}
	if strings.Contains(story, "secret") || strings.Contains(story, "wl_") {
		t.Errorf("it printed a credential:\n%s", story)
	}
}

// TestRunServeOnAPersonsLogin skips a run that the server lets only somebody
// else take up, and drives the next one.
func TestRunServeOnAPersonsLogin(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.theirs = 6
	n.add(6, nil)
	n.add(7, nil)
	s := start("m")
	s.until("run 7", func() bool { return n.state(7) == model.RunEnded && strings.Contains(s.story(), "Waiting") })
	s.leave(syscall.SIGTERM)
	if got := strings.Count(s.story(), "Run 6 is skipped: report to the server: the Worklode token of this machine may not take up the run"); got != 1 || !strings.Contains(s.story(), "ann started it") {
		t.Errorf("run 6 is named %d times:\n%s", got, s.story())
	}
}

// TestRunServeAfterARestart goes on with its own run first, and not with an
// older one.
func TestRunServeAfterARestart(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.set(func() { n.busy = true })
	n.add(9, nil)
	s := start("m")
	s.until("run 9", func() bool { return len(s.drove()) == 1 })
	s.leave(os.Interrupt)
	if n.state(9) != model.RunActive {
		t.Fatalf("leaving ended the run:\n%s", s.story())
	}
	n.set(func() { n.busy = false })
	n.add(1, nil)
	s = start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	if got := s.drove(); !slices.Equal(got, []string{"9", "1"}) {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	s.leave(os.Interrupt)
}

// TestRunServeAfterARestartWithoutTheServer takes up what the last runner left
// open here before the server can say anything: its agents wait for a runner.
func TestRunServeAfterARestartWithoutTheServer(t *testing.T) {
	n, _, state, start := serviceBed(t)
	n.set(func() { n.busy = true })
	n.add(9, nil)
	s := start("m")
	s.until("run 9", func() bool { return len(s.drove()) == 1 })
	s.leave(os.Interrupt)

	file := filepath.Join(state, "runs", "9", "state.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var kept map[string]any
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	kept["next"] = "a-request-without-an-answer"
	if raw, err = json.Marshal(kept); err != nil {
		t.Fatal(err)
	}
	put(t, file, string(raw))

	n.add(1, nil)
	n.set(func() { n.down, n.busy = true, false })
	s = start("m")
	s.until("runner", func() bool { return strings.Contains(s.story(), "Using the last ones") })
	n.set(func() { n.down = false })
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	if got := s.drove(); !slices.Equal(got, []string{"9", "1"}) || strings.Contains(s.story(), "skipped") {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	s.leave(os.Interrupt)
}

// TestRunServeWithoutAPrice names each run once that it cannot drive, and stays.
func TestRunServeWithoutAPrice(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.add(1, nil)
	n.add(2, nil)
	s := start("other")
	s.until("questions", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 3 })
	s.leave(os.Interrupt)
	for _, id := range []string{"1", "2"} {
		if got := strings.Count(s.story(), "Run "+id+" is skipped: the server has no price for the model other"); got != 1 {
			t.Errorf("run %s is named %d times\n%s", id, got, s.story())
		}
	}
	if n.state(1) != model.RunActive {
		t.Error("a run ended that nobody drove")
	}
}

// TestRunServeWithoutARunRefuses says at once what no waiting will change.
func TestRunServeWithoutARunRefuses(t *testing.T) {
	_, creds, _, start := serviceBed(t)
	if err := os.Remove(filepath.Join(creds, "provider-key")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-start("m").done:
		if err == nil || !strings.Contains(err.Error(), "the model provider's key") {
			t.Errorf("got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("it waits without a key")
	}
}

// TestRunServeWithoutAPermission ends at the start, and later drives nothing
// until GitHub allows it again.
func TestRunServeWithoutAPermission(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.set(func() { n.no = "/check-runs" })
	select {
	case err := <-start("m").done:
		if err == nil || !strings.Contains(err.Error(), "Checks (read)") || !strings.Contains(err.Error(), "Resource not accessible") {
			t.Errorf("got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it waits without the permission")
	}
	n.set(func() { n.no = "" })
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	n.set(func() { n.no = "/pulls" })
	n.add(1, nil)
	s.until("trouble", func() bool { return strings.Contains(s.story(), "Pull requests (read and write)") })
	n.set(func() { n.asked = 0 })
	s.until("questions", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 2 })
	if got := strings.Count(s.story(), "Pull requests (read and write)"); got != 1 || len(s.drove()) != 0 {
		t.Errorf("said %d times, and it drove %v\n%s", got, s.drove(), s.story())
	}
	n.set(func() { n.no = "" })
	s.until("run 1", func() bool { return n.state(1) == model.RunEnded })
	s.leave(os.Interrupt)
}

// TestRunServeWithinItsLimits skips what is too dear and what a stranger
// started, and names each once. A run that is over is cleaned up all the same.
func TestRunServeWithinItsLimits(t *testing.T) {
	n, _, _, start := serviceBed(t, "alice", "bob")
	by := func(who string, budget int64) func(*model.Run) {
		return func(r *model.Run) { r.AuthorizedBy, r.Limits.BudgetMicros = who, budget }
	}
	n.add(1, by("alice", 1_000_000_000_000))
	n.add(2, by("mallory", 10_000_000))
	n.add(3, by("alice", 50_000_000))
	n.add(4, by("bob", 1_000_000))
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	n.set(func() { n.asked = 0 })
	s.until("questions", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 2 })
	s.leave(os.Interrupt)
	if got := s.drove(); !slices.Equal(got, []string{"3", "4"}) || n.state(1) != model.RunActive || n.state(2) != model.RunActive {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	for _, want := range []string{"Run 1 is skipped: its budget is $1000000.00", "Run 2 is skipped: mallory started it"} {
		if strings.Count(s.story(), want) != 1 {
			t.Errorf("it does not say once %q:\n%s", want, s.story())
		}
	}
}
