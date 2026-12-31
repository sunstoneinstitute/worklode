package hooks_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
)

// landingEnv is an env with a clock of its own, whose GitHub merges pull requests.
type landingEnv struct {
	*env
	t   *testing.T
	m   *hooks.Metrics
	now time.Time
	n   int
}

func newLandingEnv(t *testing.T) *landingEnv {
	m := hooks.NewMetrics(prometheus.NewRegistry())
	e := &landingEnv{env: newEnvWithMetrics(t, m), t: t, m: m, now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	e.st.SetNowFunc(func() time.Time { return e.now })
	return e
}

// shaOf is the commit that merged pull request n.
func shaOf(n int) string { return fmt.Sprintf("%040x", 0xabc000+n) }

func (e *landingEnv) send(event string, body map[string]any) (delivery string) {
	e.t.Helper()
	e.n++
	delivery = fmt.Sprint("d-", e.n)
	body["repository"] = map[string]any{"full_name": demoRepo, "default_branch": "main"}
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	if rr := deliverBody(e.t, e.h, event, delivery, raw); rr.Code != http.StatusOK || ackStatus(e.t, rr) != "ok" {
		e.t.Fatalf("%s: code=%d body=%s", event, rr.Code, rr.Body.String())
	}
	return delivery
}

// merged delivers that pull request n of task merged into base now.
func (e *landingEnv) merged(n int, task, base string) {
	e.t.Helper()
	e.send("pull_request", map[string]any{"action": "closed", "pull_request": map[string]any{
		"number": n, "title": "Change it", "state": "closed", "merged": true, "merged_at": e.now, "updated_at": e.now, "merge_commit_sha": shaOf(n),
		"head": map[string]any{"ref": task + "-x", "sha": strings.Repeat("e", 38) + fmt.Sprintf("%02d", n)},
		"base": map[string]any{"ref": base, "repo": map[string]any{"default_branch": "main"}}}})
}

func (e *landingEnv) push(shas ...string) (delivery string) {
	e.t.Helper()
	commits := []any{}
	for _, sha := range shas {
		commits = append(commits, map[string]any{"id": sha, "message": "Change it"})
	}
	return e.send("push", map[string]any{"ref": "refs/heads/main", "after": shas[len(shas)-1], "commits": commits})
}

func (e *landingEnv) deployed(sha, environment, state string, at time.Time) (delivery string) {
	e.t.Helper()
	return e.send("deployment_status", map[string]any{"action": "created",
		"deployment":        map[string]any{"environment": environment, "sha": sha},
		"deployment_status": map[string]any{"state": state, "created_at": at}})
}

// look has the server look for lost pushes, after so long.
func (e *landingEnv) look(after time.Duration) {
	e.t.Helper()
	e.now = e.now.Add(after)
	if err := hooks.TakeLostPushes(e.t.Context(), e.st, slog.Default(), e.m); err != nil {
		e.t.Fatal(err)
	}
}

func (e *landingEnv) wantState(when, task, want string) {
	e.t.Helper()
	if got := e.taskState(e.t, task); got != want {
		e.t.Errorf("%s: %s is %s, want %s", when, task, got, want)
	}
}

// wantTaken checks how often the server took a push as lost.
func (e *landingEnv) wantTaken(when string, want int) {
	e.t.Helper()
	if got := e.rawQueryInt(e.t, `SELECT count(*) FROM events WHERE source = 'system' AND type = 'push'`); got != want {
		e.t.Errorf("%s: %d pushes taken as lost, want %d", when, got, want)
	}
	if got := testutil.ToFloat64(e.m.LostPushes().WithLabelValues("taken")); got != float64(want) {
		e.t.Errorf("%s: %v pushes counted as taken, want %d", when, got, want)
	}
}

// TestLostPush: a merge into the default branch counts as pushed when no push has
// said so for a while, with the event the push would have made, and once.
func TestLostPush(t *testing.T) {
	e := newLandingEnv(t)
	task := e.seedTask(t)
	e.claimTask(t, task)
	e.merged(1, task, "main")
	e.look(4 * time.Minute)
	e.wantState("the push may still come", task, "in_progress")
	e.wantTaken("the push may still come", 0)

	e.look(2 * time.Minute)
	e.wantState("no push came", task, "merged")
	e.wantTaken("no push came", 1)
	got := e.rawQueryString(t, `SELECT concat_ws(' ', payload->>'ref', payload->>'after', payload->'tasks', payload->'repository'->>'full_name', applied_at IS NOT NULL)
		FROM events WHERE source = 'system' AND type = 'push'`)
	if want := fmt.Sprintf(`refs/heads/main %s ["%s"] %s t`, shaOf(1), task, demoRepo); got != want {
		t.Errorf("event = %s, want %s", got, want)
	}

	moves := func() int { return e.rawQueryInt(t, `SELECT count(*) FROM state_log WHERE entity_id = $1`, task) }
	before := moves()
	e.look(time.Hour)
	late := e.push(shaOf(1))
	e.look(time.Hour)
	e.wantTaken("the push came after all", 1)
	if got := e.eventPayloadTasks(t, late); len(got) != 0 || moves() != before {
		t.Errorf("the late push moved %v, %d moves in all, want none beside the %d before", got, moves(), before)
	}
	if n := e.rawQueryInt(t, `SELECT count(*) FROM main_commits`); n != 1 {
		t.Errorf("%d commits on main, want 1", n)
	}
	// A repeated delivery of the merge starts nothing either.
	e.merged(1, task, "main")
	e.look(time.Hour)
	e.wantTaken("the merge was delivered again", 1)
}

// TestNoLostPush: nothing is taken for lost that came, or that never was one.
func TestNoLostPush(t *testing.T) {
	e := newLandingEnv(t)
	first, second, side := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2"), e.seedTaskNamed(t, "3")
	e.push(shaOf(1))
	e.merged(1, first, "main")
	e.merged(2, second, "main")
	e.push(shaOf(2))
	e.merged(3, side, "release")
	e.look(time.Hour)
	e.wantTaken("after an hour", 0)
	e.wantState("merged elsewhere", side, "ready")
	if n := e.rawQueryInt(t, `SELECT count(*) FROM github_pull_requests WHERE push_awaited_since IS NOT NULL`); n != 0 {
		t.Errorf("%d pull requests still wait for a push", n)
	}
}

// TestLostPushesInOrder: several lost pushes are taken in the order of their merges,
// also the one that has no task, so a deployment of one covers those before it alone.
func TestLostPushesInOrder(t *testing.T) {
	e := newLandingEnv(t)
	one, two, three := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2"), e.seedTaskNamed(t, "3")
	at := e.now
	for n, task := range map[int]string{3: three, 1: one, 2: two, 4: "side"} {
		e.now = at.Add(time.Duration(n) * time.Second)
		e.merged(n, task, "main")
	}
	e.look(10 * time.Minute)
	e.wantTaken("after the outage", 4)
	e.deployed(shaOf(2), "dev", "success", e.now)
	e.wantState("deployed", one, "deployed_dev")
	e.wantState("deployed", two, "deployed_dev")
	e.wantState("not in it", three, "merged")
	e.deployed(shaOf(4), "dev", "success", e.now)
	e.wantState("deployed with the last", three, "deployed_dev")
}

// TestLostPushBehindALaterOne: main has gone on when a push is taken as lost. The
// change counts as landed with the commit after it, because the order of main_commits
// is for good: a deployment of the older commit must not cover the newer.
func TestLostPushBehindALaterOne(t *testing.T) {
	e := newLandingEnv(t)
	older, newer := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2")
	e.merged(1, older, "main")
	e.now = e.now.Add(time.Minute)
	e.merged(2, newer, "main")
	e.push(shaOf(2))
	e.look(10 * time.Minute)
	e.wantState("no push came", older, "merged")
	e.wantTaken("no push came", 1)

	e.deployed(shaOf(1), "dev", "success", e.now)
	e.wantState("the older is deployed", newer, "merged")
	e.deployed(shaOf(2), "dev", "success", e.now)
	e.wantState("the newer is deployed", older, "deployed_dev")
	e.wantState("the newer is deployed", newer, "deployed_dev")
	e.look(time.Hour)
	e.wantTaken("later", 1)
}

// TestLostPushAfterALateOne: a push that is heard of late is not newer for it.
func TestLostPushAfterALateOne(t *testing.T) {
	e := newLandingEnv(t)
	older, newer := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2")
	at := e.now
	e.merged(1, older, "main")
	e.now = at.Add(time.Minute)
	e.merged(2, newer, "main")
	e.now = at.Add(2 * time.Minute)
	e.push(shaOf(1))
	e.look(10 * time.Minute)
	e.wantTaken("no push came", 1)
	e.deployed(shaOf(1), "dev", "success", e.now)
	e.wantState("the older is deployed", older, "deployed_dev")
	e.wantState("the older is deployed", newer, "merged")
}

// TestLostPushWithAClockBehind: which merge is newer is for GitHub to say, also when
// the server's clock is behind and it seems to have heard of the newer one first.
func TestLostPushWithAClockBehind(t *testing.T) {
	e := newLandingEnv(t)
	older, newer := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2")
	at := e.now
	e.merged(1, older, "main")
	e.now = at.Add(time.Second)
	e.merged(2, newer, "main")
	e.now = at.Add(-time.Minute)
	e.push(shaOf(2))
	e.look(10 * time.Minute)
	e.wantTaken("no push came", 1)
	e.deployed(shaOf(2), "dev", "success", e.now)
	e.wantState("the newer is deployed", older, "deployed_dev")
	e.wantState("the newer is deployed", newer, "deployed_dev")
}

// TestLostPushDeployedBefore: a deployment that was heard of before its commit counts
// as soon as the commit does.
func TestLostPushDeployedBefore(t *testing.T) {
	e := newLandingEnv(t)
	task := e.seedTask(t)
	e.merged(1, task, "main")
	e.deployed(shaOf(1), "dev", "success", e.now)
	e.look(10 * time.Minute)
	e.wantState("no push came", task, "deployed_dev")
}
