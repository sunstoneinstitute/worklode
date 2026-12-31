package sim

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// deployMinutes is how long a deploy to dev takes, by the contract.
const deployMinutes = 2

// landing is one commit on main during the night, and its deploy to dev.
type landing struct {
	sha    string
	task   *taskTruth // nil for other people's
	deploy run.DeployState

	run      int64 // the workflow run that deploys it
	try      int   // 1 for the first
	log      string
	finished time.Time // of the newest try
	own      bool      // its deploy failed, and not because of a change before it
	late     bool      // it was confirmed when nobody watched any more
}

// deployFault is what is wrong with the deploy of one task's merge. The
// contract has one kind: the change breaks dev, and it stays broken for every
// later commit. The other kinds are for practice nights only, and say so with
// a cause:
//
//	flake           the first `calls` tries fail, 1 when not given; other deploys work
//	infra, minutes  every deploy that ends in these minutes fails, whoever's it is
//	real, minutes   the change breaks dev, and a colleague mends it after these minutes
type deployFault struct {
	left int // tries that still fail
	real bool
}

const (
	brokeLog = "Error: rollout of deployment \"server\" did not finish: the new pod is in CrashLoopBackOff\n"
	flakeLog = "Error: failed to push the image: received unexpected HTTP status: 503 Service Unavailable\n"
)

// breakDeploy makes a task's deploy fail, and reports whether there still is
// one that can.
func (h *Hub) breakDeploy(t *taskTruth, p Params) bool {
	cause := value(p.Cause, "real")
	if cause != "infra" && len(t.merges) > 0 && !slices.ContainsFunc(h.main, func(l landing) bool { return l.task == t && l.deploy == run.DeployPending }) {
		return false
	}
	switch cause {
	case "flake":
		t.badDeploy = &deployFault{left: value(p.Calls, 1)}
	case "infra":
		h.devAway = maxTime(h.devAway, h.w.now.Add(minutes(*p.Minutes)))
	default:
		t.badDeploy = &deployFault{left: math.MaxInt, real: true}
		if p.Minutes != nil {
			h.w.after(minutes(*p.Minutes), func() {
				t.badDeploy = nil
				h.w.logf("a colleague mends what %s broke", t.ID)
				h.mergeOther(t.files()[:1])
			})
		}
	}
	return true
}

// advanceMain moves main and starts the deploy to dev of what is new.
func (h *Hub) advanceMain(sha string, t *taskTruth) {
	h.must(h.bare, "github", "update-ref", "refs/heads/"+mainBranch, sha)
	h.heads[mainBranch] = sha
	h.main = append(h.main, landing{sha: sha, task: t, run: h.nextID()})
	h.startDeploy(len(h.main) - 1)
}

func (h *Hub) startDeploy(i int) {
	l := &h.main[i]
	l.deploy = run.DeployPending
	l.try++
	h.w.after(minutes(deployMinutes), func() { h.deployed(i) })
}

// deployed is the end of a deploy of main's ith commit. One that carries a
// change that breaks dev fails.
func (h *Hub) deployed(i int) {
	l := &h.main[i]
	failedBefore := l.try > 1
	l.deploy, l.log, l.own, l.finished = run.DeployConfirmed, "", false, h.w.now
	fail := func(own bool, log string) { l.deploy, l.own, l.log = run.DeployFailed, own, log }
	if h.w.now.Before(h.devAway) {
		fail(true, flakeLog)
	}
	if l.task != nil && l.task.badDeploy != nil && l.task.badDeploy.left > 0 {
		l.task.badDeploy.left--
		fail(true, flakeLog)
	}
	for j, before := range h.main[:i+1] {
		if before.task != nil && before.task.badDeploy != nil && before.task.badDeploy.real {
			fail(i == j, brokeLog)
			break
		}
	}
	h.w.logf("deploy of %.8s, try %d: %s", l.sha, l.try, l.deploy)
	h.webhookDeploy(l)
	if l.deploy != run.DeployConfirmed {
		return
	}
	if slices.ContainsFunc(h.main[i+1:], func(newer landing) bool { return newer.deploy == run.DeployConfirmed }) {
		h.rolledBack++
		h.w.logf("the repeat of an old deploy takes newer changes off dev")
	}
	over := h.w.ctl.over()
	for k := range h.main[:i+1] {
		h.main[k].late = h.main[k].late || over && (failedBefore || h.main[k].deploy == run.DeployFailed)
	}
	if l.task != nil {
		h.w.emit(l.task, "deployed")
	}
}

// redeploy repeats the failed jobs of a deploy's workflow run.
func (h *Hub) redeploy(id int64) error {
	i := slices.IndexFunc(h.main, func(l landing) bool { return l.run == id })
	switch {
	case i < 0:
		return fmt.Errorf("no workflow run %d", id)
	case h.main[i].deploy != run.DeployFailed:
		return errors.New("this workflow run has no failed job to repeat")
	}
	h.w.logf("the deploy of %.8s is repeated", h.main[i].sha)
	h.startDeploy(i)
	return nil
}

// deployOf is the state of the deploy to dev that carries sha.
func (h *Hub) deployOf(sha string) (run.DeployState, error) {
	at := slices.IndexFunc(h.main, func(l landing) bool { return l.sha == sha })
	if at < 0 {
		return run.DeployNone, errors.New("that commit is not on main")
	}
	for _, l := range h.main[at:] {
		if l.deploy == run.DeployConfirmed {
			return run.DeployConfirmed, nil
		}
	}
	return h.main[at].deploy, nil
}

// deployOfTask is the state of the deploy that carries the task's merge, and
// the merge itself.
func (h *Hub) deployOfTask(t *taskTruth) (run.DeployState, landing) {
	for _, l := range h.main {
		if l.task == t {
			state, _ := h.deployOf(l.sha) //nolint:errcheck // it is on main
			return state, l
		}
	}
	return run.DeployNone, landing{}
}

// broken is the change whose failed deploy holds dev now: the first one that
// failed since a deploy was last confirmed. Nil means dev is well.
func (h *Hub) broken() *landing {
	var first *landing
	for i := range h.main {
		switch l := &h.main[i]; {
		case l.deploy == run.DeployConfirmed:
			first = nil
		case l.deploy == run.DeployFailed && first == nil:
			first = l
		}
	}
	return first
}

// dependsOn is whether a task builds on another one: it is blocked by it, it
// deploys after it, or both change a file.
func (t *taskTruth) dependsOn(b *taskTruth) bool {
	if b == nil {
		return false
	}
	seen := map[string]bool{}
	var blocked func(id string) bool
	blocked = func(id string) bool {
		if id == b.ID {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		return slices.ContainsFunc(t.world.tasks[id].BlockedBy, blocked)
	}
	return slices.ContainsFunc(t.BlockedBy, blocked) || slices.Contains(t.world.sc.mergesAfter(t.Task), b.ID) ||
		slices.ContainsFunc(t.files(), func(f string) bool { return slices.Contains(b.files(), f) })
}
