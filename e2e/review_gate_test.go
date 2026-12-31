//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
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

// gateEnv is a server with a GitHub behind it and three projects: enforce has three
// repositories, one of them with a merge queue, and the others have one each.
type gateEnv struct {
	t     *testing.T
	ctx   context.Context
	hub   *gateHub
	as    map[string]*cli.Client // admin, the agents bot, worker and stray, and the person kim
	fresh int
	// denied are commits that must never show a success, and pull requests
	// nobody may land.
	denied   []string
	unlanded []*hubPR
}

func newGateEnv(t *testing.T) *gateEnv {
	t.Helper()
	st := store.OpenTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // before the store closes
	hub := newGateHub()
	ghSrv := httptest.NewServer(hub)
	t.Cleanup(ghSrv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken: bootstrapToken, WebOpen: true, GitHubWebhookSecret: githubSecret, GitHubAppID: "1",
		GitHubAppPrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		GitHubAPIForTest:    ghSrv.URL, BackgroundCtx: ctx, EventPoll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for n := 0; ; n++ {
			select {
			case d := <-hub.out:
				go func() { // its own goroutine: a refused delivery ends the one it is on
					defer close(d.sent)
					deliverGitHub(t, srv.URL, d.event, fmt.Sprintf("e2e-gate-%d", n), d.payload)
				}()
				<-d.sent
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-stopped })

	e := &gateEnv{t: t, ctx: ctx, hub: hub, as: map[string]*cli.Client{
		"admin": cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})}}
	admin := e.as["admin"]
	for id, kind := range map[string]string{"bot": "agent", "worker": "agent", "stray": "agent", "kim": "human"} {
		if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: id, Kind: kind, DisplayName: id}); err != nil {
			t.Fatalf("create actor: %v", err)
		}
		tok, _, err := admin.CreateToken(ctx, id, "e2e review gate", nil)
		if err != nil {
			t.Fatalf("create token: %v", err)
		}
		e.as[id] = cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})
	}
	for id, repos := range map[string][]string{"enforce": {repoOne, repoTwo, repoQueue}, "advisory": {repoAdv}, "off": {repoOff}} {
		if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: id, Name: id, Key: strings.ToUpper(id[:2])}); err != nil {
			t.Fatalf("create project: %v", err)
		}
		for _, r := range repos {
			if _, _, err := admin.AddRepo(ctx, id, r, ""); err != nil {
				t.Fatalf("add repo: %v", err)
			}
		}
		if _, _, err := admin.AddCrewMember(ctx, id, "kim", "member", false, false); err != nil {
			t.Fatalf("add crew: %v", err)
		}
		e.setGate(id, id)
	}
	return e
}

func (e *gateEnv) setGate(project, mode string) {
	e.t.Helper()
	if _, _, err := e.as["admin"].SetProjectSettings(e.ctx, project, map[string]any{"review_gate": mode, "review_agent": "bot"}); err != nil {
		e.t.Fatalf("set the gate of %s: %v", project, err)
	}
}

// sha is a new commit.
func (e *gateEnv) sha() string {
	e.fresh++
	return sha40(fmt.Sprintf("commit-%03d", e.fresh))
}

// task is a task claimed by the worker.
func (e *gateEnv) task(project string) string {
	e.t.Helper()
	tk, _, err := e.as["kim"].CreateTask(e.ctx, model.CreateTaskInput{Project: project, Title: "Change it", Priority: "medium", Kind: "feature"})
	if err != nil {
		e.t.Fatalf("create task: %v", err)
	}
	if _, _, err := e.as["worker"].ClaimTask(e.ctx, tk.ID, "wt-"+tk.ID, 0); err != nil {
		e.t.Fatalf("claim: %v", err)
	}
	return tk.ID
}

func (e *gateEnv) taskState(id string) string {
	e.t.Helper()
	tk, _, err := e.as["kim"].GetTask(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return tk.State
}

// pr opens a pull request of task, or of none. ci has not passed, so an approved one
// is armed and stays open.
func (e *gateEnv) pr(repo, task string, change ...func(*hubPR)) *hubPR {
	e.t.Helper()
	p := &hubPR{repo: repo, ref: "tidy", sha: e.sha()}
	if task != "" {
		p.ref = task + "-change"
	}
	for _, f := range change {
		f(p)
	}
	return e.hub.open(p, false)
}

// ciPasses lets the check pass, which GitHub merges an armed pull request on.
func (e *gateEnv) ciPasses(p *hubPR) {
	e.hub.mu.Lock()
	defer e.hub.mu.Unlock()
	p.ci = true
	e.hub.settle()
}

// review waits until p has an open review that shows every pull request in with at
// its current head, and returns it.
func (e *gateEnv) review(p *hubPR, with ...*hubPR) model.Review {
	e.t.Helper()
	with = append(with, p)
	var found model.Review
	var last any
	waitFor(e.t, "review of "+p.name(), func() bool {
		list, _, err := e.as["kim"].ListReviews(e.ctx, model.ReviewListParams{Open: true})
		if err != nil {
			e.t.Fatal(err)
		}
		last = list
		i := slices.IndexFunc(list, func(r model.Review) bool {
			return !slices.ContainsFunc(with, func(p *hubPR) bool {
				return !slices.ContainsFunc(r.Pulls, func(h model.ReviewPull) bool {
					return h.Repo == p.repo && h.Number == int64(p.number) && h.HeadSHA == p.sha && h.BaseRef == p.base && h.Draft == p.draft
				})
			})
		})
		if i >= 0 {
			found = list[i]
		}
		return i >= 0
	}, func() any { return last })
	return found
}

func heads(r model.Review) []model.ReviewHead {
	var out []model.ReviewHead
	for _, p := range r.Pulls {
		out = append(out, p.ReviewHead)
	}
	return out
}

func (e *gateEnv) round(who string, r model.Review, in model.ReviewRoundInput) error {
	in.Client = "agent"
	if who == "kim" {
		in.Client = "web"
	}
	if in.Heads == nil {
		in.Heads = heads(r)
	}
	_, _, err := e.as[who].SubmitReviewRound(e.ctx, r.ID, in)
	return err
}

func (e *gateEnv) decide(who string, r model.Review, verdict string) {
	e.t.Helper()
	if err := e.round(who, r, model.ReviewRoundInput{Verdict: verdict}); err != nil {
		e.t.Fatalf("%s decides %s on review %d: %v", who, verdict, r.ID, err)
	}
}

// never records that no commit of p so far may show a success, and that p may not
// land.
func (e *gateEnv) never(p *hubPR) {
	e.denied = append(e.denied, p.repo+"@"+p.sha)
	e.unlanded = append(e.unlanded, p)
}

// passes waits until the loop did a whole pass after now: the second status it
// posts for a new pull request comes from a pass that started after the first.
func (e *gateEnv) passes() {
	e.t.Helper()
	for range 2 {
		p := e.pr(repoOne, "")
		e.hub.want(e.t, p.repo, p.sha, "pending")
	}
}

// refused checks that err is an answer with status code.
func refused(t *testing.T, what string, err error, code int) {
	t.Helper()
	if err == nil || clientErrStatus(t, err) != code {
		t.Errorf("%s = %v, want %d", what, err, code)
	}
}

// TestReviewGate drives the change review gate through signed webhooks, the API and
// a GitHub that merges by its own rules (WL-REQ-1777).
func TestReviewGate(t *testing.T) {
	e := newGateEnv(t)
	hub := e.hub
	migration := func(p *hubPR) { p.files = []string{"deploy/base/migrations/NEW-x.up.sql"} }

	t.Run("nobody reviewed it", func(t *testing.T) {
		p := e.pr(repoOne, "")
		hub.want(t, p.repo, p.sha, "pending: Waits for a review by bot")
		e.never(p)
	})

	t.Run("agent approves, checks pass later", func(t *testing.T) {
		task := e.task("enforce")
		p := e.pr(repoOne, task)
		hub.want(t, p.repo, p.sha, "pending")
		e.decide("bot", e.review(p), "approved")
		hub.want(t, p.repo, p.sha, "success: Approved by bot")
		waitFor(t, "auto-merge", func() bool { return hub.is(func() bool { return p.armed }) }, func() any { return hub.landings(p) })
		e.ciPasses(p)
		hub.wantMerged(t, p)
		if got := hub.landings(p); !slices.Equal(got, []string{"auto_merge " + p.name() + "@" + p.sha}) {
			t.Errorf("landings = %v", got)
		}
		waitFor(t, "task merged", func() bool { return e.taskState(task) == "merged" }, func() any { return e.taskState(task) })
	})

	t.Run("agent approves, checks passed, no task", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.ci = true })
		r := e.review(p)
		if r.Task != "" || r.PRRepo != p.repo || r.PRNumber != int64(p.number) || r.OpenedBy != "worklode" {
			t.Errorf("review = %+v, want one of the pull request, opened by worklode", r)
		}
		e.decide("bot", r, "approved")
		hub.wantMerged(t, p)
		if got := hub.landings(p); !slices.Equal(got, []string{"merge " + p.name() + "@" + p.sha}) {
			t.Errorf("landings = %v", got)
		}
		waitFor(t, "review closed", func() bool {
			got, _, err := e.as["kim"].GetReview(e.ctx, r.ID)
			return err == nil && got.State == "closed"
		}, func() any { return r.ID })
	})
	if t.Failed() {
		t.FailNow() // the rest builds on this
	}

	t.Run("approved, with merge conflicts", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.ci, p.conflicts = true, true })
		e.decide("bot", e.review(p), "approved")
		waitFor(t, "a reason", func() bool { return e.review(p).Pulls[0].Landing == "It has merge conflicts" },
			func() any { return e.review(p).Pulls })
		if got := hub.landings(p); len(got) > 0 {
			t.Errorf("landings with conflicts = %v", got)
		}
		hub.change(p, "synchronize", func() { p.sha, p.conflicts = e.sha(), false })
		r := e.review(p)
		if r.Pulls[0].Landing != "" {
			t.Errorf("landing after the push = %q, want none", r.Pulls[0].Landing)
		}
		e.decide("bot", r, "approved")
		hub.wantMerged(t, p)
	})

	t.Run("through the merge queue", func(t *testing.T) {
		p := e.pr(repoQueue, "", func(p *hubPR) { p.ci = true })
		e.decide("bot", e.review(p), "approved")
		hub.wantMerged(t, p)
		if got := hub.landings(p); !slices.Equal(got, []string{"enqueue " + p.name() + "@" + p.sha}) {
			t.Errorf("landings = %v", got)
		}
	})

	landing := func(t *testing.T, p *hubPR, want string) {
		t.Helper()
		waitFor(t, "landing "+want, func() bool { return e.review(p).Pulls[0].Landing == want }, func() any { return e.review(p).Pulls })
	}

	t.Run("auto-merge turned off by hand", func(t *testing.T) {
		p := e.pr(repoOne, "")
		e.decide("bot", e.review(p), "approved")
		landing(t, p, "GitHub merges it when its checks pass")
		hub.change(p, "auto_merge_disabled", func() { p.armed = false })
		landing(t, p, "Auto-merge was turned off on GitHub. Turn it on again or merge it there")
		e.ciPasses(p)
		e.passes()
		if got := hub.landings(p); len(got) != 1 || hub.is(func() bool { return p.merged }) {
			t.Errorf("landings = %v, merged = %v, want it left alone", got, p.merged)
		}
		hub.change(p, "auto_merge_enabled", func() { p.armed = true })
		hub.wantMerged(t, p)
	})

	t.Run("dropped from the merge queue", func(t *testing.T) {
		ahead := e.pr(repoQueue, "")
		hub.mu.Lock()
		hub.enqueue(ahead)
		hub.mu.Unlock()
		p := e.pr(repoQueue, "", func(p *hubPR) { p.ci = true })
		e.decide("bot", e.review(p), "approved")
		landing(t, p, "It is in the merge queue")
		hub.mu.Lock()
		hub.dequeue(p, "CI_FAILURE")
		hub.dequeue(ahead, "MANUAL")
		hub.mu.Unlock()
		landing(t, p, "It left the merge queue because its checks failed there")
		e.passes()
		if got := hub.landings(p); len(got) != 1 {
			t.Errorf("landings = %v, want it left alone", got)
		}
		e.never(ahead)
	})

	t.Run("agent asks for changes, a person overrules it", func(t *testing.T) {
		task := e.task("enforce")
		p := e.pr(repoOne, task, func(p *hubPR) { p.ci = true })
		r := e.review(p)
		if err := e.round("bot", r, model.ReviewRoundInput{Verdict: "changes_requested", Threads: []model.OpenThreadInput{{
			Anchor: model.ReviewAnchor{Repo: p.repo, Path: "README.md", Side: "additions", Line: 1, AnchorText: "x", BlobSHA: p.sha},
			Intent: "change_request", Body: "Say why."}}}); err != nil {
			t.Fatal(err)
		}
		hub.want(t, p.repo, p.sha, "failure")
		waitFor(t, "task sent back", func() bool { return e.taskState(task) == "in_progress" }, func() any { return e.taskState(task) })
		refused(t, "approval over an open change request", e.round("kim", r, model.ReviewRoundInput{Verdict: "approved"}), http.StatusUnprocessableEntity)
		got, _, err := e.as["kim"].GetReview(e.ctx, r.ID)
		if err != nil || len(got.Threads) != 1 {
			t.Fatalf("review = %+v, %v", got, err)
		}
		refused(t, "another agent resolves the thread", e.round("stray", r, model.ReviewRoundInput{Verdict: "approved", Resolve: []int64{got.Threads[0].ID}}), http.StatusForbidden)
		if err := e.round("kim", r, model.ReviewRoundInput{Verdict: "approved", Resolve: []int64{got.Threads[0].ID}}); err != nil {
			t.Fatal(err)
		}
		hub.wantMerged(t, p)
	})

	t.Run("rejected", func(t *testing.T) {
		p := e.pr(repoOne, "")
		e.decide("bot", e.review(p), "changes_requested")
		hub.want(t, p.repo, p.sha, "failure: bot asks for changes")
		e.never(p)
	})

	t.Run("rejected after the approval", func(t *testing.T) {
		p := e.pr(repoOne, "")
		r := e.review(p)
		e.decide("bot", r, "approved")
		hub.want(t, p.repo, p.sha, "success")
		waitFor(t, "auto-merge", func() bool { return hub.is(func() bool { return p.armed }) }, func() any { return hub.landings(p) })
		e.decide("kim", r, "changes_requested")
		hub.want(t, p.repo, p.sha, "failure: kim asks for changes")
		waitFor(t, "auto-merge off", func() bool { return hub.is(func() bool { return !p.armed }) }, func() any { return hub.landings(p) })
		e.ciPasses(p)
		e.passes()
		if hub.is(func() bool { return p.merged }) {
			t.Error("merged after the rejection")
		}
	})

	t.Run("a person rejects, and the author pushes", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.ci = true })
		e.decide("kim", e.review(p), "changes_requested")
		hub.want(t, p.repo, p.sha, "failure: kim asks for changes")
		hub.push(p, e.sha())
		r := e.review(p)
		e.decide("bot", r, "approved")
		hub.want(t, p.repo, p.sha, "pending: Approved by bot. A person must approve too: kim asked for changes earlier")
		e.passes()
		if got := hub.landings(p); len(got) > 0 {
			t.Errorf("landed without the person: %v", got)
		}
		e.decide("kim", r, "approved")
		hub.wantMerged(t, p)
	})

	t.Run("closed and opened again", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.ci = true })
		r := e.review(p)
		e.decide("kim", r, "changes_requested")
		hub.want(t, p.repo, p.sha, "failure: kim asks for changes")
		hub.change(p, "closed", func() { p.closed = true })
		waitFor(t, "review closed", func() bool {
			got, _, err := e.as["kim"].GetReview(e.ctx, r.ID)
			return err == nil && got.State == "closed"
		}, func() any { return r.ID })
		hub.change(p, "reopened", func() { p.closed = false })
		again := e.review(p)
		if again.ID != r.ID || again.Gate.State != "rejected" {
			t.Errorf("open again: review %d %+v, want %d still rejected", again.ID, again.Gate, r.ID)
		}
		e.decide("bot", again, "approved")
		e.never(p)
	})

	t.Run("pushed after the approval", func(t *testing.T) {
		p := e.pr(repoOne, "")
		e.decide("bot", e.review(p), "approved")
		hub.want(t, p.repo, p.sha, "success")
		approved := p.sha
		hub.push(p, e.sha())
		hub.want(t, p.repo, p.sha, "pending: Changed since its last review")
		waitFor(t, "auto-merge off", func() bool { return hub.is(func() bool { return !p.armed }) }, func() any { return hub.landings(p) })
		e.ciPasses(p)
		e.passes()
		if got := hub.history(p.repo, p.sha); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "success") }) || p.merged {
			t.Errorf("statuses of the new commit = %v, merged = %v", got, p.merged)
		}
		for _, c := range hub.landings(p) {
			if !strings.HasSuffix(c, "@"+approved) {
				t.Errorf("landing call %q is not for the approved commit", c)
			}
		}
		if r := e.review(p); r.BaseRef != p.sha {
			t.Errorf("review is at %s, want the new commit", r.BaseRef)
		}
	})

	t.Run("force-pushed back to a commit nobody approved", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.draft = true })
		first := p.sha
		hub.want(t, p.repo, first, "pending")
		hub.push(p, e.sha())
		e.decide("bot", e.review(p), "approved")
		hub.push(p, first)
		hub.change(p, "ready_for_review", func() { p.draft = false })
		e.ciPasses(p)
		e.passes()
		hub.want(t, p.repo, first, "pending: Changed since its last review")
		e.never(p)
	})

	t.Run("moved to another base branch", func(t *testing.T) {
		p := e.pr(repoOne, "")
		e.decide("bot", e.review(p), "approved")
		hub.want(t, p.repo, p.sha, "success")
		hub.change(p, "edited", func() { p.base = "release" })
		hub.want(t, p.repo, p.sha, "pending: Changed since its last review")
		waitFor(t, "auto-merge off", func() bool { return hub.is(func() bool { return !p.armed }) }, func() any { return hub.landings(p) })
	})

	t.Run("two repositories", func(t *testing.T) {
		task := e.task("enforce")
		one := e.pr(repoOne, task)
		r := e.review(one)
		e.decide("bot", r, "approved")
		hub.want(t, one.repo, one.sha, "success")
		two := e.pr(repoTwo, task, func(p *hubPR) { p.ci = true })
		hub.want(t, one.repo, one.sha, "pending: Changed since its last review")
		hub.want(t, two.repo, two.sha, "pending: Changed since its last review")
		refused(t, "a verdict on one of the two", e.round("bot", r, model.ReviewRoundInput{Verdict: "approved"}), http.StatusConflict)

		both := e.review(one, two)
		e.decide("bot", both, "changes_requested")
		hub.want(t, one.repo, one.sha, "failure")
		hub.want(t, two.repo, two.sha, "failure")
		e.passes()
		if got := append(hub.landings(two), hub.history(two.repo, two.sha)...); slices.ContainsFunc(got, func(s string) bool { return !strings.HasPrefix(s, "pending") && !strings.HasPrefix(s, "failure") }) {
			t.Errorf("second repository before it was approved: %v", got)
		}

		e.decide("bot", both, "approved")
		hub.wantMerged(t, two)
		hub.want(t, one.repo, one.sha, "success") // the other half still counts
		e.ciPasses(one)
		hub.wantMerged(t, one)
	})

	t.Run("approved by somebody who may not", func(t *testing.T) {
		task := e.task("enforce")
		p := e.pr(repoOne, task)
		r := e.review(p)
		refused(t, "the lease holder approves", e.round("worker", r, model.ReviewRoundInput{Verdict: "approved"}), http.StatusForbidden)
		if err := e.round("stray", r, model.ReviewRoundInput{Verdict: "approved"}); err != nil {
			t.Fatalf("another agent's opinion: %v", err)
		}
		e.passes()
		hub.want(t, p.repo, p.sha, "pending: Waits for a review by bot")
		e.never(p)

		// The reviewer itself, when the work is its own.
		tk, _, err := e.as["kim"].CreateTask(e.ctx, model.CreateTaskInput{Project: "enforce", Title: "Its own", Priority: "medium", Kind: "feature"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.as["bot"].ClaimTask(e.ctx, tk.ID, "wt-own", 0); err != nil {
			t.Fatal(err)
		}
		own := e.pr(repoOne, tk.ID)
		refused(t, "the reviewer approves what it works on", e.round("bot", e.review(own), model.ReviewRoundInput{Verdict: "approved"}), http.StatusForbidden)
		if _, err := e.as["bot"].ReleaseLease(e.ctx, tk.ID); err != nil {
			t.Fatal(err)
		}
		refused(t, "the reviewer approves what it worked on", e.round("bot", e.review(own), model.ReviewRoundInput{Verdict: "approved"}), http.StatusForbidden)
		if list, _, err := e.as["bot"].ListReviews(e.ctx, model.ReviewListParams{Open: true, Waiting: true}); err != nil ||
			slices.ContainsFunc(list, func(r model.Review) bool { return r.Task == tk.ID }) {
			t.Errorf("the reviewer's list has its own change (%v)", err)
		}
		hub.want(t, own.repo, own.sha, "pending")
		e.never(own)
	})

	t.Run("needs a person", func(t *testing.T) {
		p := e.pr(repoOne, "", migration, func(p *hubPR) { p.ci = true })
		r := e.review(p)
		e.decide("bot", r, "approved")
		hub.want(t, p.repo, p.sha, "pending: Approved by bot. A person must approve too: a database migration")
		e.passes()
		if got := hub.landings(p); len(got) > 0 {
			t.Errorf("landed without a person: %v", got)
		}
		if list, _, err := e.as["kim"].ListReviews(e.ctx, model.ReviewListParams{Open: true, Waiting: true}); err != nil ||
			!slices.ContainsFunc(list, func(w model.Review) bool { return w.ID == r.ID }) {
			t.Errorf("the person's list lacks the review (%v)", err)
		}
		e.decide("kim", r, "approved")
		hub.wantMerged(t, p)

		other := e.pr(repoOne, "", migration)
		e.decide("bot", e.review(other), "approved")
		hub.want(t, other.repo, other.sha, "pending: Approved by bot. A person")
		e.never(other)
	})

	t.Run("an open change request", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.draft = true })
		r := e.review(p)
		e.decide("bot", r, "approved")
		if _, _, err := e.as["kim"].OpenReviewThread(e.ctx, r.ID, model.OpenThreadInput{
			Anchor: model.ReviewAnchor{Repo: p.repo, Path: "README.md", Side: "additions", Line: 1, AnchorText: "x", BlobSHA: p.sha},
			Intent: "change_request", Body: "Not like this."}); err != nil {
			t.Fatal(err)
		}
		hub.change(p, "ready_for_review", func() { p.draft = false })
		hub.want(t, p.repo, p.sha, "failure: 1 change request is open")
		e.never(p)
	})

	t.Run("a draft", func(t *testing.T) {
		p := e.pr(repoOne, "", func(p *hubPR) { p.draft, p.ci = true, true })
		e.decide("bot", e.review(p), "approved")
		hub.want(t, p.repo, p.sha, "pending: Draft. Approved by bot")
		e.passes()
		if got := hub.landings(p); len(got) > 0 {
			t.Errorf("a draft landed: %v", got)
		}
		hub.change(p, "ready_for_review", func() { p.draft = false })
		hub.wantMerged(t, p)

		still := e.pr(repoOne, "", func(p *hubPR) { p.draft, p.ci = true, true })
		e.decide("bot", e.review(still), "approved")
		hub.want(t, still.repo, still.sha, "pending: Draft")
		e.never(still)
	})

	t.Run("merge queue entries", func(t *testing.T) {
		entry := func(p *hubPR) *hubEntry {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.enqueue(p)
		}
		unapproved := e.pr(repoQueue, "")
		first := entry(unapproved)
		hub.want(t, repoQueue, first.sha, "pending: "+unapproved.name()+": Waits for a review by bot")
		approved := e.pr(repoQueue, "")
		e.decide("bot", e.review(approved), "approved")
		hub.want(t, repoQueue, approved.sha, "success")
		behind := entry(approved)
		hub.want(t, repoQueue, behind.sha, "pending: Behind a pull request that may not merge. "+unapproved.name())
		e.denied = append(e.denied, repoQueue+"@"+first.sha, repoQueue+"@"+behind.sha)
		e.never(unapproved)

		// Rejected ahead, so the one behind is thrown out too.
		e.decide("bot", e.review(unapproved), "changes_requested")
		hub.want(t, repoQueue, first.sha, "failure")
		hub.want(t, repoQueue, behind.sha, "failure")
	})

	t.Run("one commit, two pull requests", func(t *testing.T) {
		yes := e.pr(repoOne, "", func(p *hubPR) { p.ci = true })
		no := e.pr(repoOne, "", func(p *hubPR) { p.sha, p.base = yes.sha, "release" })
		e.decide("bot", e.review(yes), "approved")
		e.passes()
		hub.want(t, yes.repo, yes.sha, "pending: Waits for a review by bot")
		e.never(yes)
		e.never(no)
	})

	t.Run("a lost delivery", func(t *testing.T) {
		p := hub.open(&hubPR{repo: repoOne, ref: "quiet", sha: e.sha()}, true)
		hub.want(t, p.repo, p.sha, "pending")
		e.decide("bot", e.review(p), "approved")
		hub.want(t, p.repo, p.sha, "success")
		// The next push is lost too, and never gets the approval of the last one.
		hub.change(p, "", func() { p.sha = e.sha() })
		hub.want(t, p.repo, p.sha, "pending: Changed since its last review")
		e.denied = append(e.denied, p.repo+"@"+p.sha)
	})

	t.Run("advisory", func(t *testing.T) {
		task := e.task("advisory")
		p := e.pr(repoAdv, task, migration, func(p *hubPR) { p.ci = true })
		waitFor(t, "task in review", func() bool { return e.taskState(task) == "in_review" }, func() any { return e.taskState(task) })
		hub.want(t, p.repo, p.sha, "success: Advisory: Waits for a review by bot")
		r := e.review(p)
		e.decide("bot", r, "changes_requested")
		hub.want(t, p.repo, p.sha, "success: Advisory: bot asks for changes")
		e.decide("kim", r, "approved")
		hub.want(t, p.repo, p.sha, "success: Advisory: Approved by kim")
		draft := e.pr(repoAdv, "", func(p *hubPR) { p.draft = true })
		hub.want(t, draft.repo, draft.sha, "success: Advisory")
		e.passes()
		for _, p := range []*hubPR{p, draft} {
			for _, s := range hub.history(p.repo, p.sha) {
				if !strings.HasPrefix(s, "success") {
					t.Errorf("advisory posted %q", s)
				}
			}
			e.unlanded = append(e.unlanded, p)
		}
		if got := e.taskState(task); got != "in_review" {
			t.Errorf("task = %s after an advisory rejection, want in_review", got)
		}
	})

	t.Run("off", func(t *testing.T) {
		p := e.pr(repoOff, "", func(p *hubPR) { p.ci = true })
		e.passes()
		if got := hub.history(p.repo, p.sha); len(got) > 0 {
			t.Errorf("statuses with the gate off = %v", got)
		}
		e.unlanded = append(e.unlanded, p)

		// Turned on, it holds; turned off again, it lets go.
		e.setGate("off", "enforce")
		hub.want(t, p.repo, p.sha, "pending")
		e.setGate("off", "off")
		hub.want(t, p.repo, p.sha, "success: Review not required")
		later := e.pr(repoOff, "")
		e.passes()
		if got := hub.history(later.repo, later.sha); len(got) > 0 {
			t.Errorf("statuses after the gate is off = %v", got)
		}
	})

	// Nothing above may have changed since.
	e.passes()
	for _, commit := range e.denied {
		repo, sha, _ := strings.Cut(commit, "@")
		if got := hub.history(repo, sha); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "success") }) {
			t.Errorf("statuses of %s = %v, want some and no success", commit, got)
		}
	}
	for _, p := range e.unlanded {
		if got := hub.landings(p); len(got) > 0 || hub.is(func() bool { return p.merged }) {
			t.Errorf("%s: landing calls %v, merged %v, want none", p.name(), got, p.merged)
		}
	}
}
