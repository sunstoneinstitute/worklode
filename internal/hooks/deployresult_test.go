package hooks_test

import (
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// wantFailed checks which deployments count as failed now.
func (e *landingEnv) wantFailed(when string, want ...store.FailedDeploy) {
	e.t.Helper()
	got, err := e.st.FailedDeploys(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	for i := range got {
		got[i].Project = ""
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("%s: failed deployments = %+v, want %+v", when, got, want)
	}
}

// TestFailedDeploy: a deployment of a merged change that fails is kept, with the task
// on its event, until a later one of the same or a newer commit succeeds.
func TestFailedDeploy(t *testing.T) {
	e := newLandingEnv(t)
	one, two := e.seedTaskNamed(t, "1"), e.seedTaskNamed(t, "2")
	e.merged(1, one, "main")
	e.push(shaOf(1))
	e.merged(2, two, "main")
	e.push(shaOf(2))
	failed := func(n int, task, environment string) store.FailedDeploy {
		return store.FailedDeploy{Repo: demoRepo, Number: int64(n), Task: task, Environment: environment}
	}
	min := func(n int) time.Time { return e.now.Add(time.Duration(n) * time.Minute) }

	e.deployed(shaOf(1), "dev", "in_progress", min(1))
	e.deployed(shaOf(1), "a-preview", "failure", min(1))
	e.wantFailed("nothing has failed")
	id := e.deployed(shaOf(1), "staging", "failure", min(2))
	e.wantFailed("the first failed", failed(1, one, "dev"))
	if got := e.eventPayloadTasks(t, id); !slices.Equal(got, []string{one}) {
		t.Errorf("tasks on the event = %v, want %s", got, one)
	}
	if got := e.rawQueryString(t, `SELECT payload->>'deploy_failed' FROM events WHERE external_id = $1`, id); got != "dev" {
		t.Errorf("the event says %q failed, want dev", got)
	}
	e.wantState("the first failed", one, "merged")
	if got := testutil.ToFloat64(e.m.Deployments().WithLabelValues("dev", "failed")); got != 1 {
		t.Errorf("%v failures counted, want 1", got)
	}

	// The same commit again.
	e.deployed(shaOf(1), "dev", "success", min(3))
	e.wantFailed("it passed when it was repeated")
	e.deployed(shaOf(1), "dev", "failure", min(2))
	e.wantFailed("the failure is delivered late")
	e.deployed(shaOf(1), "dev", "error", min(4))
	e.wantFailed("it fails once more", failed(1, one, "dev"))

	// A newer commit, and one environment is not the other.
	e.deployed(shaOf(1), "production", "failure", min(4))
	e.deployed(shaOf(2), "dev", "success", min(5))
	e.wantFailed("the newer is there", failed(1, one, "prod"))
	e.deployed(shaOf(1), "dev", "failure", min(6))
	e.wantFailed("the older fails under the newer", failed(1, one, "prod"))
	e.deployed(shaOf(2), "prod", "failure", min(7))
	e.wantFailed("the newer fails too", failed(1, one, "prod"), failed(2, two, "prod"))
	e.deployed(shaOf(1), "prod", "success", min(8))
	e.wantFailed("the older is there", failed(2, two, "prod"))
}

// TestFailedDeployOfALostPush: the failure is heard of although the push never was,
// and what comes after it clears it.
func TestFailedDeployOfALostPush(t *testing.T) {
	e := newLandingEnv(t)
	task := e.seedTask(t)
	e.merged(1, task, "main")
	e.deployed(shaOf(1), "dev", "failure", e.now)
	want := store.FailedDeploy{Repo: demoRepo, Number: 1, Task: task, Environment: "dev"}
	e.wantFailed("before the push is taken as lost", want)
	e.now = e.now.Add(time.Minute)
	e.push(shaOf(2)) // so the first never gets a place of its own on main
	e.look(10 * time.Minute)
	e.wantFailed("and after", want)
	e.deployed(shaOf(2), "dev", "success", e.now)
	e.wantFailed("the next is there")
}
