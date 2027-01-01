package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// gatePR is a pull request as the fake GitHub of these tests has it.
type gatePR struct {
	sha, base, mergeable  string
	closed, armed, queued bool
}

// gateLoopEnv is a review gate loop over project proj, with two repositories under
// enforce, and the GitHub it talks to. The test and the loop take turns: a request
// holds mu, and pass takes it once before and once after them all.
type gateLoopEnv struct {
	mu  sync.Mutex
	t   *testing.T
	s   *server
	l   *reviewGateLoop
	reg *prometheus.Registry
	now time.Time
	prs map[int64]*gatePR
	// queue gives main a merge queue, and merges has GitHub merge pull request 1
	// when it is asked whether that is queued.
	queue, merges bool
	// fail answers a request by its method and last path element, or by the
	// first field of its GraphQL, with a code instead of doing it. 200 does it and
	// loses the answer. GraphQL has its errors in a 200, so 422 is one of those.
	fail map[string]int
	// silent has GitHub not answer a request, named as in fail, before the test has
	// closed answer. It says on asked that the request is there.
	silent        string
	asked, answer chan struct{}
	calls         []string // every write, in order
	// reviews are those of every pull request, and readers may not write here.
	reviews    []map[string]any
	readers    []string
	deliveries int
	logs       bytes.Buffer
}

// Both are in proj. Pull request numbers and commits are never used twice, so the
// fake GitHub does not tell the repositories apart.
const (
	gateLoopRepo  = "acme/widgets"
	gateLoopRepo2 = "acme/other"
)

func gateSHA(c string) string { return strings.Repeat(c, 40) }

func newGateLoopEnv(t *testing.T) *gateLoopEnv {
	t.Helper()
	t.Parallel()
	e := &gateLoopEnv{t: t, reg: prometheus.NewRegistry(), now: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), prs: map[int64]*gatePR{}, fail: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(srv.Close)
	st := store.OpenTestStore(t)
	st.SetNowFunc(func() time.Time { return e.now })
	e.s = &server{st: st, log: slog.New(slog.NewTextHandler(&e.logs, nil)), reviewGateKick: make(chan struct{}, 1),
		appAuth: &githubauth.AppAuth{AppID: "1", Key: appTestKey(), BaseURL: srv.URL}}
	e.s.initMetrics(e.reg)
	e.s.reviewMetrics = review.NewMetrics(e.reg)
	e.l = newReviewGateLoop(e.s, reviewGateEvery)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.CreateActor(ctx, "bot", "agent", "bot", false))
	must(st.CreateActor(ctx, "kim", "human", "kim", false))
	must(st.EnsureServiceActor(ctx, store.GateActorID, "Worklode"))
	must(st.CreateProject(ctx, "proj", "Proj", "PR"))
	must(st.AddRepo(ctx, "proj", gateLoopRepo))
	must(st.AddRepo(ctx, "proj", gateLoopRepo2))
	e.gate("enforce")
	return e
}

func (e *gateLoopEnv) gate(mode string) {
	e.t.Helper()
	if err := e.s.st.SetProjectSettings(e.t.Context(), "proj", map[string]json.RawMessage{
		"review_gate": json.RawMessage(`"` + mode + `"`), "review_agent": json.RawMessage(`"bot"`)}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gateLoopEnv) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	defer e.mu.Unlock()
	p := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/repos/"+gateLoopRepo), "/repos/"+gateLoopRepo2)
	what := r.Method + " " + path.Base(p)
	if p == "/graphql" {
		_, what, _ = strings.Cut(string(body), "{")
		what, _, _ = strings.Cut(what[strings.Index(what, "{")+1:], "(")
	}
	if r.Method != http.MethodGet && !strings.HasSuffix(p, "/access_tokens") && what != "node" {
		e.calls = append(e.calls, what)
	}
	if what == e.silent {
		e.silent = "" // once
		e.mu.Unlock()
		close(e.asked)
		<-e.answer
		e.mu.Lock()
	}
	code := e.fail[what]
	if p == "/graphql" && code == http.StatusUnprocessableEntity {
		io.WriteString(w, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"no"}]}`)
		return
	}
	if code != 0 && code != http.StatusOK {
		w.WriteHeader(code)
		io.WriteString(w, `{"message":"no"}`)
		return
	}
	object := func(n int64, pr *gatePR) map[string]any {
		state := "open"
		if pr.closed {
			state = "closed"
		}
		out := map[string]any{"number": n, "state": state, "node_id": "PR", "mergeable_state": pr.mergeable,
			"head": map[string]any{"ref": "side", "sha": pr.sha}, "updated_at": e.now,
			"base": map[string]any{"ref": pr.base, "repo": map[string]any{"default_branch": "main"}}}
		if pr.armed {
			out["auto_merge"] = map[string]any{}
		}
		return out
	}
	var reply any = map[string]any{}
	var n int64
	if strings.HasPrefix(p, "/pulls/") {
		fmt.Sscanf(p, "/pulls/%d", &n)
	}
	pr := e.prs[n]
	switch {
	case p == "/installation":
		reply = map[string]any{"id": 7}
	case strings.HasSuffix(p, "/access_tokens"):
		reply = map[string]any{"token": "ghs_test"}
	case p == "":
		reply = map[string]any{"default_branch": "main", "allow_squash_merge": true}
	case strings.HasPrefix(p, "/rules/"):
		rules := []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
			"required_status_checks": []any{map[string]any{"context": "worklode/review"}, map[string]any{"context": "ci"}}}}}
		if e.queue {
			rules = append(rules, map[string]any{"type": "merge_queue"})
		}
		reply = rules
	case strings.HasPrefix(p, "/git/matching-refs/"):
		reply = []any{}
	case p == "/pulls", strings.HasPrefix(p, "/commits/"):
		list := []any{}
		for n, pr := range e.prs {
			if !pr.closed && (p == "/pulls" || strings.Contains(p, pr.sha)) {
				list = append(list, object(n, pr))
			}
		}
		reply = list
	case strings.HasSuffix(p, "/merge"):
		if strings.Contains(string(body), pr.sha) {
			pr.closed = true
		} else {
			w.WriteHeader(http.StatusConflict)
		}
	case what == "enablePullRequestAutoMerge":
		e.prs[1].armed = strings.Contains(string(body), e.prs[1].sha)
	case what == "disablePullRequestAutoMerge":
		e.prs[1].armed = false
	case what == "enqueuePullRequest" && e.prs[1].queued:
		reply = map[string]any{"errors": []any{map[string]any{"message": "Pull request is already queued"}}}
	case what == "enqueuePullRequest":
		e.prs[1].queued = strings.Contains(string(body), e.prs[1].sha)
	case what == "dequeuePullRequest":
		e.prs[1].queued = false
	case what == "node":
		if e.merges {
			e.prs[1].queued, e.prs[1].closed = false, true
		}
		reply = map[string]any{"data": map[string]any{"node": map[string]any{"isInMergeQueue": e.prs[1].queued}}}
	case what == "GET reviews":
		reply = append([]map[string]any{}, e.reviews...)
	case what == "GET permission":
		may := "write"
		if slices.Contains(e.readers, path.Base(path.Dir(p))) {
			may = "read"
		}
		reply = map[string]any{"permission": may}
	case strings.HasPrefix(p, "/pulls/"):
		reply = object(n, pr)
	case strings.HasPrefix(p, "/statuses/"):
		var st githubauth.CommitStatus
		json.Unmarshal(body, &st)
		e.calls[len(e.calls)-1] = fmt.Sprintf("%.1s %s", path.Base(p), st.State)
	default:
		http.NotFound(w, r)
		return
	}
	if code == http.StatusOK {
		panic(http.ErrAbortHandler)
	}
	json.NewEncoder(w).Encode(reply)
}

// open has GitHub and Worklode know pull request n at sha.
func (e *gateLoopEnv) open(n int64, sha string) {
	e.t.Helper()
	e.openIn(gateLoopRepo, n, sha)
}

func (e *gateLoopEnv) openIn(repo string, n int64, sha string) {
	e.t.Helper()
	e.prs[n] = &gatePR{sha: sha, base: "main", mergeable: "clean"}
	if err := e.s.st.Tx(e.t.Context(), func(tx *sql.Tx) error {
		_, _, err := store.UpsertPR(tx, store.PullRequest{Repo: repo, Number: n, State: "open", HeadRef: "side",
			HeadSHA: sha, BaseRef: "main", UpdatedAt: e.now}, "")
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	if err := e.s.st.RecordMergeStatus(e.t.Context(), store.MergeStatus{Repo: repo, SHA: sha}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gateLoopEnv) review(n int64) model.Review {
	e.t.Helper()
	list, err := e.s.st.ListReviews(e.t.Context(), model.ReviewListParams{Open: true})
	if err != nil {
		e.t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(r model.Review) bool {
		return slices.ContainsFunc(r.Pulls, func(p model.ReviewPull) bool { return p.Number == n })
	})
	if i < 0 {
		e.t.Fatalf("no review of #%d in %+v", n, list)
	}
	return list[i]
}

func (e *gateLoopEnv) decide(n int64, verdict string) {
	e.t.Helper()
	r := e.review(n)
	in := model.ReviewRoundInput{Verdict: verdict, Client: "agent"}
	for _, p := range r.Pulls {
		in.Heads = append(in.Heads, p.ReviewHead)
	}
	if err := e.s.recordEvent(e.t.Context(), "cli", "review.round", map[string]any{}, func(tx *sql.Tx, eventID int64) error {
		_, err := store.SubmitReviewerRound(tx, e.now, r.ID, in, store.Reviewer{Actor: "bot", Judged: true}, eventID)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// deliver is a webhook of GitHub about gateLoopRepo.
func (e *gateLoopEnv) deliver(event, action string, payload map[string]any) {
	e.t.Helper()
	payload["action"], payload["repository"] = action, map[string]any{"full_name": gateLoopRepo}
	body, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(body)
	r := httptest.NewRequest("POST", "/hooks/github", bytes.NewReader(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-GitHub-Event", event)
	e.deliveries++
	r.Header.Set("X-GitHub-Delivery", fmt.Sprint(e.deliveries))
	w := httptest.NewRecorder()
	if hooks.NewGitHubHandler(e.s.st, "secret", slog.Default(), nil, nil, nil, nil).ServeHTTP(w, r); w.Code != http.StatusOK {
		e.t.Fatalf("%s.%s = %d %s", event, action, w.Code, w.Body.String())
	}
}

// pass runs one pass and checks what it wrote to GitHub, in any order.
func (e *gateLoopEnv) pass(when string, want ...string) {
	e.t.Helper()
	e.mu.Lock()
	e.calls = nil
	e.mu.Unlock()
	e.l.pass(e.t.Context())
	e.mu.Lock()
	defer e.mu.Unlock()
	slices.Sort(e.calls)
	slices.Sort(want)
	if !slices.Equal(e.calls, want) {
		e.t.Errorf("%s: wrote %q, want %q", when, e.calls, want)
	}
}

// counted is the counter name whose label values are labels, in any order.
func (e *gateLoopEnv) counted(name string, labels ...string) float64 {
	e.t.Helper()
	families, err := e.reg.Gather()
	if err != nil {
		e.t.Fatal(err)
	}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			if f.GetName() == name && !slices.ContainsFunc(m.GetLabel(), func(l *dto.LabelPair) bool { return !slices.Contains(labels, l.GetValue()) }) {
				return m.GetCounter().GetValue()
			}
		}
	}
	e.t.Fatalf("no %s%v", name, labels)
	return 0
}

// TestReviewStatusRetries: a commit GitHub refuses does not hold the others, an
// outage costs one call per wait, and a post whose answer was lost is done again
// (WL-REQ-1777).
func TestReviewStatusRetries(t *testing.T) {
	e := newGateLoopEnv(t)
	e.open(1, gateSHA("a"))
	e.open(2, gateSHA("b"))
	e.fail["POST "+gateSHA("a")] = http.StatusUnprocessableEntity
	e.pass("one refused", "POST "+gateSHA("a"), "b pending")
	e.pass("at once again")
	delete(e.fail, "POST "+gateSHA("a"))
	e.now = e.now.Add(reviewGateEvery)
	e.pass("taken", "a pending")

	e.open(1, gateSHA("c"))
	e.open(2, gateSHA("d"))
	e.fail["POST "+gateSHA("c")] = http.StatusBadGateway
	e.fail["POST "+gateSHA("d")] = http.StatusBadGateway
	e.pass("an outage", "POST "+gateSHA("c"))
	e.pass("waiting it out")
	clear(e.fail)
	e.now = e.now.Add(reviewGateEvery)
	e.fail["POST "+gateSHA("c")] = http.StatusOK
	e.pass("a lost answer", "c pending")
	clear(e.fail)
	e.now = e.now.Add(4 * reviewGateEvery)
	e.pass("posted again", "c pending", "d pending")
	e.pass("nothing left")

	unlock, ok, err := e.s.st.LockReviewGate(t.Context())
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	e.open(1, gateSHA("e"))
	if e.calls = nil; !e.l.pass(t.Context()) || len(e.calls) > 0 {
		t.Errorf("while another server runs a pass: wrote %q", e.calls)
	}
	unlock()
	e.pass("alone again", "e pending")
}

// TestReviewStatusForbidden: a repository that refuses Worklode's statuses, because
// the App lacks the permission, is asked less and less often, down to once every
// reviewGateMaxDelay, with one log line for each try. The other repositories do not
// notice.
func TestReviewStatusForbidden(t *testing.T) {
	e := newGateLoopEnv(t)
	e.open(1, gateSHA("a"))
	e.openIn(gateLoopRepo2, 2, gateSHA("b"))
	e.fail["POST "+gateSHA("a")] = http.StatusForbidden
	e.pass("first", "POST "+gateSHA("a"), "b pending")
	logged := func(tries int) {
		t.Helper()
		if got := strings.Count(e.logs.String(), "\n"); got != tries || strings.Count(e.logs.String(), "status 403: no") != tries {
			t.Errorf("%d lines logged after %d tries:\n%s", got, tries, e.logs.String())
		}
	}
	logged(1)
	for i, wait := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second,
		reviewGateMaxDelay, reviewGateMaxDelay} {
		// The other repository goes on in the meantime.
		sha := gateSHA(string(rune('0' + i)))
		e.openIn(gateLoopRepo2, 2, sha)
		e.now = e.now.Add(wait - time.Second)
		e.pass(fmt.Sprintf("%s after try %d, less a second", wait, i+1), sha[:1]+" pending")
		logged(i + 1)
		e.now = e.now.Add(time.Second)
		e.pass(fmt.Sprintf("%s after try %d", wait, i+1), "POST "+gateSHA("a"))
		logged(i + 2)
	}
	clear(e.fail)
	e.now = e.now.Add(reviewGateMaxDelay)
	e.pass("the permission was granted", "a pending")
	if got := e.counted("worklode_review_status_posts_total", "error"); got != 7 {
		t.Errorf("worklode_review_status_posts_total{error} = %v, want 7", got)
	}
}

// TestReviewStatusHolds: a success goes out only after GitHub was seen to have the
// approved commit, on the approved branch and in no other pull request. Whatever
// it has instead is stored.
func TestReviewStatusHolds(t *testing.T) {
	e := newGateLoopEnv(t)
	approve := func(sha string) {
		t.Helper()
		e.open(1, sha)
		e.pass("before a verdict", sha[:1]+" pending")
		e.decide(1, "approved")
		e.prs[1].mergeable = "unknown" // so it is not landed
	}
	approve(gateSHA("a"))
	e.prs[1].sha = gateSHA("b") // the delivery of this push is still on its way
	e.pass("pushed since", "a pending")
	e.pass("the push is stored", "b pending")
	if pr, err := e.s.st.GetPR(t.Context(), gateLoopRepo, 1); err != nil || pr.HeadSHA != gateSHA("b") {
		t.Errorf("stored pull request = %+v, %v", pr, err)
	}

	approve(gateSHA("c"))
	e.prs[1].base = "release"
	e.pass("moved to another branch", "c pending")
	e.pass("the move is stored")
	e.prs[1].base = "main"

	approve(gateSHA("d"))
	e.prs[2] = &gatePR{sha: gateSHA("d"), base: "release"}
	e.pass("another pull request at the commit", "d pending")
	e.pass("the other is stored")
	e.now = e.now.Add(reviewGateEvery)
	e.pass("the status says who has to look", "d pending")
	e.prs[2].closed = true
	if _, err := e.s.syncPull(t.Context(), gateLoopRepo, &githubauth.PRFacts{Number: 2, State: "closed",
		Raw: json.RawMessage(`{"number":2,"state":"closed","updated_at":"2026-12-30T00:00:00Z"}`)}); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(reviewGateMaxDelay)
	e.pass("the other closed", "d success")

	approve(gateSHA("e"))
	e.fail["GET 1"] = http.StatusBadGateway
	e.pass("GitHub cannot be asked", "e pending")
	e.pass("not asked again at once")
	clear(e.fail)
	e.now = e.now.Add(reviewGateMaxDelay)
	e.pass("it can again", "e success")
	for outcome, want := range map[string]float64{"success": 2, "held": 4, "error": 0, "failure": 0} {
		if got := e.counted("worklode_review_status_posts_total", outcome); got != want {
			t.Errorf("worklode_review_status_posts_total{%s} = %v, want %v", outcome, got, want)
		}
	}
	if got := e.counted("worklode_review_gate_syncs_total", "repaired"); got != 4 {
		t.Errorf("worklode_review_gate_syncs_total{repaired} = %v, want 4", got)
	}
}

// TestReviewStatusHoldsSuccessAlone: a status that already stops the merge goes out
// as it is, also when it rests on an approval GitHub cannot be asked about.
func TestReviewStatusHoldsSuccessAlone(t *testing.T) {
	e := newGateLoopEnv(t)
	e.open(1, gateSHA("a"))
	e.open(2, gateSHA("a"))
	e.pass("before a verdict", "a pending")
	e.decide(1, "approved")
	e.decide(2, "changes_requested")
	e.fail["GET 1"], e.fail["GET 2"] = http.StatusBadGateway, http.StatusBadGateway
	e.pass("one of two at the commit is rejected", "a failure")
	e.pass("nothing left")
}

// TestReviewLandingAfterConflicts: a pull request that could not merge for a long
// time is merged in the pass after the push that solves it is approved.
func TestReviewLandingAfterConflicts(t *testing.T) {
	e := newGateLoopEnv(t)
	e.open(1, gateSHA("a"))
	e.pass("before a verdict", "a pending")
	e.decide(1, "approved")
	e.prs[1].mergeable = "dirty"
	e.pass("conflicts", "a success")
	for range 8 {
		e.now = e.now.Add(reviewLandingMaxDelay)
		e.pass("still conflicts")
	}
	if got := e.counted("worklode_review_landings_total", "merge", "waiting"); got != 9 {
		t.Errorf("worklode_review_landings_total{merge,waiting} = %v, want 9", got)
	}
	e.open(1, gateSHA("b"))
	e.pass("a push", "b pending")
	e.decide(1, "approved")
	e.pass("approved", "b success", "PUT merge")
}

// TestReviewLanding: an approved pull request is merged at the approved head alone,
// tried again when GitHub refuses or does not answer, and taken back.
func TestReviewLanding(t *testing.T) {
	e := newGateLoopEnv(t)
	ready := func(sha, mergeable string) {
		t.Helper()
		e.open(1, sha)
		e.pass("before a verdict", sha[:1]+" pending")
		e.decide(1, "approved")
		e.prs[1].mergeable = mergeable
	}
	ready(gateSHA("a"), "dirty")
	e.pass("conflicts", "a success")
	if got := e.review(1).Pulls[0].Landing; got != "It has merge conflicts" {
		t.Errorf("landing = %q, want the conflicts", got)
	}
	e.prs[1].mergeable = "clean"
	e.pass("not looked at again at once")
	e.now = e.now.Add(reviewGateEvery)
	e.fail["PUT merge"] = http.StatusMethodNotAllowed
	e.pass("GitHub refuses", "PUT merge")
	clear(e.fail)
	e.now = e.now.Add(2 * reviewGateEvery)
	e.pass("GitHub merges", "PUT merge")
	e.now = e.now.Add(time.Hour)
	e.pass("merged, and its delivery was lost")

	ready(gateSHA("b"), "blocked")
	e.pass("checks are running", "b success", "enablePullRequestAutoMerge")
	if !e.prs[1].armed {
		t.Fatal("auto-merge is off")
	}
	e.decide(1, "changes_requested")
	e.fail["disablePullRequestAutoMerge"] = http.StatusBadGateway
	e.pass("rejected during an outage", "b failure", "disablePullRequestAutoMerge")
	e.pass("not tried again at once")
	clear(e.fail)
	e.now = e.now.Add(reviewGateEvery)
	e.pass("taken back", "disablePullRequestAutoMerge")
	if e.prs[1].armed {
		t.Error("auto-merge is still on")
	}
	e.pass("taken back once")

	// A lost answer: what was asked for is there, so nothing is asked again.
	ready(gateSHA("c"), "blocked")
	e.fail["enablePullRequestAutoMerge"] = http.StatusOK
	e.pass("the answer is lost", "c success", "enablePullRequestAutoMerge")
	clear(e.fail)
	e.now = e.now.Add(time.Hour)
	e.pass("found done")
	e.pass("nothing left")

	// Turning the gate down takes it back too.
	e.gate("advisory")
	e.pass("advisory", "c success", "disablePullRequestAutoMerge")

	for op, want := range map[[2]string]float64{
		{"merge", "ok"}: 1, {"merge", "refused"}: 1, {"merge", "waiting"}: 1,
		{"auto_merge", "ok"}: 2, {"auto_merge", "error"}: 1, {"cancel", "ok"}: 2, {"cancel", "error"}: 1,
	} {
		if got := e.counted("worklode_review_landings_total", op[0], op[1]); got != want {
			t.Errorf("worklode_review_landings_total%v = %v, want %v", op, got, want)
		}
	}
	n := map[string]int{}
	for _, ev := range mergeEventsWithin(t, e.s, 10) {
		n[ev.Type]++
	}
	if n["pr.merge_requested"] != 4 || n["pr.merge_result"] != 4 || n["pr.merge_cancelled"] != 2 {
		t.Errorf("landing events = %v", n)
	}
}

// TestReviewLandingTakenBack: once the approval is gone, Worklode tries until GitHub
// says that the pull request is neither queued nor armed. An error in between, a
// rate limit for one, is no such answer.
func TestReviewLandingTakenBack(t *testing.T) {
	e := newGateLoopEnv(t)
	ready := func(sha, mergeable string) {
		t.Helper()
		e.open(1, sha)
		e.pass("before a verdict", sha[:1]+" pending")
		e.decide(1, "approved")
		e.prs[1].mergeable = mergeable
	}
	e.queue = true
	ready(gateSHA("a"), "clean")
	e.pass("queued", "a success", "enqueuePullRequest")
	e.decide(1, "changes_requested")
	e.fail["node"] = http.StatusUnprocessableEntity
	e.pass("rejected, and GitHub does not say what it has", "a failure")
	clear(e.fail)
	e.fail["dequeuePullRequest"] = http.StatusUnprocessableEntity
	e.now = e.now.Add(reviewGateEvery)
	e.pass("GitHub does not do it", "dequeuePullRequest")
	if !e.prs[1].queued {
		t.Fatal("it left the queue")
	}
	clear(e.fail)
	e.now = e.now.Add(2 * reviewGateEvery)
	e.pass("taken out", "dequeuePullRequest")
	e.now = e.now.Add(time.Hour)
	e.pass("taken out once")

	ready(gateSHA("b"), "clean")
	e.pass("queued again", "b success", "enqueuePullRequest")
	e.prs[1].queued = false // its checks failed there
	e.decide(1, "changes_requested")
	e.pass("nothing to take out", "b failure")
	e.now = e.now.Add(time.Hour)
	e.pass("not asked again")

	ready(gateSHA("c"), "blocked")
	e.pass("armed", "c success", "enablePullRequestAutoMerge")
	e.decide(1, "changes_requested")
	e.fail["disablePullRequestAutoMerge"] = http.StatusUnprocessableEntity
	e.pass("rejected during a rate limit", "c failure", "disablePullRequestAutoMerge")
	clear(e.fail)
	e.now = e.now.Add(reviewGateEvery)
	e.pass("disarmed", "disablePullRequestAutoMerge")
	if e.prs[1].armed {
		t.Error("auto-merge is still on")
	}

	// GitHub did it and the answer was lost, so it counts as asked for.
	ready(gateSHA("d"), "clean")
	e.fail["enqueuePullRequest"] = http.StatusOK
	e.pass("queued without an answer", "d success", "enqueuePullRequest")
	clear(e.fail)
	e.decide(1, "changes_requested")
	e.pass("taken out all the same", "d failure", "dequeuePullRequest")

	for outcome, want := range map[string]float64{"ok": 4, "error": 3} {
		if got := e.counted("worklode_review_landings_total", "cancel", outcome); got != want {
			t.Errorf("worklode_review_landings_total{cancel,%s} = %v, want %v", outcome, got, want)
		}
	}
	var messages []string
	for _, ev := range mergeEventsWithin(t, e.s, 12) {
		var p struct{ Message string }
		if ev.Type == "pr.merge_cancelled" && json.Unmarshal(ev.Payload, &p) == nil {
			messages = append(messages, p.Message)
		}
	}
	if want := []string{"", "It was no longer in the merge queue", "", ""}; !slices.Equal(messages, want) {
		t.Errorf("messages = %q, want %q", messages, want)
	}
}

// TestReviewLandingStopped: the review says that GitHub stopped landing a pull
// request, also when its delivery was lost, and Worklode does not ask again.
func TestReviewLandingStopped(t *testing.T) {
	const off = "Auto-merge was turned off on GitHub. Turn it on again or merge it there"
	e := newGateLoopEnv(t)
	sync := func(when string, change func(pr *gatePR), repaired int, want string) {
		t.Helper()
		e.now = e.now.Add(reviewSyncEvery)
		change(e.prs[1])
		if got, err := e.s.syncRepo(t.Context(), gateLoopRepo); err != nil || got != repaired {
			t.Errorf("%s: repaired %d, %v, want %d", when, got, err, repaired)
		}
		if got := e.review(1).Pulls[0].Landing; got != want {
			t.Errorf("%s: landing = %q, want %q", when, got, want)
		}
		e.pass(when)
	}
	nothing := func(*gatePR) {}

	e.open(1, gateSHA("a"))
	e.pass("before a verdict", "a pending")
	e.decide(1, "approved")
	e.prs[1].mergeable = "blocked"
	e.pass("armed", "a success", "enablePullRequestAutoMerge")
	sync("armed", nothing, 0, "GitHub merges it when its checks pass")
	sync("turned off", func(pr *gatePR) { pr.armed = false }, 1, off)
	sync("still off", nothing, 0, off)
	sync("turned on", func(pr *gatePR) { pr.armed = true }, 1, "GitHub merges it when its checks pass")
	sync("waits in the queue", func(pr *gatePR) { pr.armed, pr.queued = false, true }, 0, "GitHub merges it when its checks pass")

	e.queue = true
	e.open(1, gateSHA("b"))
	e.pass("before a verdict", "b pending")
	e.decide(1, "approved")
	e.pass("queued", "b success", "enqueuePullRequest")
	sync("queued", nothing, 0, "Worklode put it in the merge queue")
	e.fail["node"] = http.StatusUnprocessableEntity
	if _, err := e.s.syncRepo(t.Context(), gateLoopRepo); err == nil {
		t.Error("the sync hides that GitHub did not answer")
	}
	clear(e.fail)
	sync("GitHub did not say", nothing, 0, "Worklode put it in the merge queue")
	sync("dropped", func(pr *gatePR) { pr.queued = false }, 1, "It left the merge queue without merging")
	sync("still out", nothing, 0, "It left the merge queue without merging")
	sync("added again", func(pr *gatePR) { pr.queued = true }, 1, "Worklode put it in the merge queue")
	if err := e.s.st.Tx(t.Context(), func(tx *sql.Tx) error { return store.SetPRQueued(tx, gateLoopRepo, 1, &e.now) }); err != nil {
		t.Fatal(err)
	}
	sync("its checks run", nothing, 0, "It is in the merge queue")
	sync("dropped then", func(pr *gatePR) { pr.queued = false }, 1, "It left the merge queue without merging")

	// It merges after the sync listed it as open.
	e.open(1, gateSHA("c"))
	e.pass("before a verdict", "c pending")
	e.decide(1, "approved")
	e.pass("queued", "c success", "enqueuePullRequest")
	e.now, e.merges = e.now.Add(reviewSyncEvery), true
	if got, err := e.s.syncRepo(t.Context(), gateLoopRepo); err != nil || got != 1 {
		t.Errorf("merged meanwhile: repaired %d, %v, want 1", got, err)
	}
	if asked, err := e.s.st.LandingAsked(t.Context(), gateLoopRepo, 1, gateSHA("c"), e.now); err != nil || asked.Dropped != "" {
		t.Errorf("merged meanwhile: %+v, %v, want it not dropped", asked, err)
	}
	if pr, err := e.s.st.GetPR(t.Context(), gateLoopRepo, 1); err != nil || pr.State == "open" {
		t.Errorf("merged meanwhile: %+v, %v, want it closed", pr, err)
	}
}

// TestReviewLandingUnsure: an enqueue whose answer was lost stays one to take back,
// whatever the tries after it say, until GitHub says that it did not happen.
func TestReviewLandingUnsure(t *testing.T) {
	e := newGateLoopEnv(t)
	e.queue = true
	lost := func(sha string) {
		t.Helper()
		e.open(1, sha)
		e.pass("before a verdict", sha[:1]+" pending")
		e.decide(1, "approved")
		e.fail["enqueuePullRequest"] = http.StatusOK
		e.pass("queued without an answer", sha[:1]+" success", "enqueuePullRequest")
		clear(e.fail)
	}
	takenBack := func(sha string) {
		t.Helper()
		e.decide(1, "changes_requested")
		e.pass("rejected", sha[:1]+" failure", "dequeuePullRequest")
		if e.prs[1].queued {
			t.Errorf("%.1s is still in the queue", sha)
		}
	}

	lost(gateSHA("a"))
	e.now = e.now.Add(reviewLandingMaxDelay)
	e.pass("asked whether it is queued")
	if got := e.review(1).Pulls[0].Landing; got != "Worklode put it in the merge queue" {
		t.Errorf("landing = %q", got)
	}
	takenBack(gateSHA("a"))

	// GitHub does not say, and by then it could not be queued at all.
	lost(gateSHA("b"))
	e.prs[1].mergeable = "dirty"
	e.fail["node"] = http.StatusUnprocessableEntity
	e.now = e.now.Add(reviewLandingMaxDelay)
	e.pass("GitHub does not say")
	clear(e.fail)
	takenBack(gateSHA("b"))

	// It never happened, so it is asked for again.
	lost(gateSHA("c"))
	e.prs[1].queued = false
	e.now = e.now.Add(reviewLandingMaxDelay)
	e.pass("asked for again", "enqueuePullRequest")
	takenBack(gateSHA("c"))

	// Somebody else was first, so GitHub refuses, and it is queued all the same.
	e.open(1, gateSHA("d"))
	e.pass("before a verdict", "d pending")
	e.decide(1, "approved")
	e.prs[1].queued = true
	e.pass("already queued", "d success", "enqueuePullRequest")
	takenBack(gateSHA("d"))

	// A real refusal leaves nothing to take back.
	e.open(1, gateSHA("e"))
	e.pass("before a verdict", "e pending")
	e.decide(1, "approved")
	e.fail["enqueuePullRequest"] = http.StatusUnprocessableEntity
	e.pass("refused", "e success", "enqueuePullRequest")
	clear(e.fail)
	e.decide(1, "changes_requested")
	e.pass("nothing to take back", "e failure")
}
