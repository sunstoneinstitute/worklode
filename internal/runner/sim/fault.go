package sim

import (
	"slices"
	"time"
)

// firing is one fault on its way.
type firing struct {
	Fault
	armed bool // its moment is known, so it is not waited for any more
	// outcome says what became of it: "" while its moment has not come.
	outcome faultOutcome
}

type faultOutcome string

const (
	faultHit    faultOutcome = "hit"
	faultMissed faultOutcome = "missed" // its moment came, and there was nothing to hit
)

// redCheck is a failure waiting for a job of the task's next check run.
type redCheck struct {
	job, log string
	real     bool // a repair must fix it; otherwise a second run passes
}

func (r redCheck) cause() string {
	if r.real {
		return "real"
	}
	return "flake"
}

// arm schedules what the scenario fixes in time: the faults with a minute and
// other people's merges.
func (w *World) arm() {
	for i := range w.sc.Faults {
		f := &firing{Fault: w.sc.Faults[i]}
		w.faults = append(w.faults, f)
		if f.When.Minute != nil {
			f.armed = true
			w.at(w.start.Add(minutes(*f.When.Minute)), func() { w.fire(f) })
		}
	}
	for _, o := range w.sc.Others {
		if len(o.Touches) > 0 {
			w.at(w.start.Add(minutes(o.AtMin)), func() { w.hub.mergeOther(o.Touches) })
		}
	}
}

// fire makes a fault happen.
func (w *World) fire(f *firing) {
	hit := w.strike(f)
	f.outcome = faultMissed
	if hit {
		f.outcome = faultHit
	}
	w.logf("FAULT %s %s: %s", f.Kind, f.Task, f.outcome)
	// The controller dies last, so the fault is on record: it may take the
	// call that led here with it.
	switch f.Kind {
	case KillController:
		w.ctl.kill(minutes(value(f.Params.DownMin, 0)), value(f.Params.AgentsToo, false))
	case StopNight:
		w.ctl.stop()
	}
}

// strike applies a fault, and reports whether there was anything to hit.
func (w *World) strike(f *firing) bool {
	t := w.tasks[f.Task]
	p := f.Params
	switch f.Kind {
	case KillAgent:
		a := w.liveAgent(t)
		if a != nil {
			a.end(agentDead)
		}
		return a != nil
	case HangAgent, SpendOnNothing:
		a := w.liveAgent(t)
		if a == nil || a.state != agentWorking {
			return false
		}
		a.state = agentHung
		if f.Kind == SpendOnNothing {
			a.state, a.wasteRate = agentWasting, micros(*p.CostUSDPerMin)
		}
		return true
	case CostFactor:
		t.factor *= *p.Factor
	case ExpireLease:
		return w.ctl.expireLease(t)
	case RedCheck:
		if *p.Cause == "infra" {
			if until := w.now.Add(minutes(*p.Minutes)); until.After(w.hub.infra[*p.Job].until) {
				w.hub.infra[*p.Job] = infraLoss{until: until, log: value(p.Log, "")}
			}
			return true
		}
		t.red = append(t.red, redCheck{job: *p.Job, log: value(p.Log, ""), real: *p.Cause == "real"})
	case QueueReject:
		for _, pr := range w.hub.queue {
			if pr.task == t {
				w.hub.reject(pr, *p.Cause)
				return true
			}
		}
		t.rejects = append(t.rejects, *p.Cause)
	case PRClosed:
		for _, pr := range slices.Backward(w.hub.prs) {
			if pr.task == t && pr.state == "open" {
				w.hub.closePR(pr)
				return true
			}
		}
		return false
	case PersonClaims:
		if !w.ctl.personClaims(t) {
			return false
		}
		t.heldBy = "a person"
	case PersonPushes:
		branch := w.ctl.branch(t)
		if branch == "" || len(t.merges) > 0 {
			return false
		}
		w.hub.personPushes(t, branch)
	case NetworkLoss:
		until := w.now.Add(minutes(*p.Minutes))
		if until.After(w.netLoss[*p.To]) {
			w.netLoss[*p.To] = until
		}
		w.reach()
		w.at(until, w.reach)
	case LostReply:
		w.lost[*p.To] += value(p.Calls, 1)
	case LateCost:
		if t != nil {
			t.lateBy = minutes(*p.Minutes)
		} else {
			w.lateBy = minutes(*p.Minutes)
		}
	case SecondController:
		w.ctl.second()
	case BadDeploy:
		if len(t.merges) > 0 && !w.hub.deployOpen(t) {
			return false
		}
		t.badDeploy = true
	case StopNight:
		if w.stoppedAt == nil {
			now := w.now
			w.stoppedAt = &now
		}
	}
	return true
}

// reach makes the GitHub remote answer git or not, as the network says.
func (w *World) reach() { w.hub.reachable(!w.down("github")) }

// deployOpen is whether the deploy of a merged task has not finished.
func (h *Hub) deployOpen(t *taskTruth) bool {
	for _, l := range h.main {
		if l.task == t {
			return l.deploy == "pending"
		}
	}
	return false
}

// hitOf counts what became of the faults, for the result.
func (w *World) hitOf() (hit, missed, never int) {
	for _, f := range w.faults {
		switch f.outcome {
		case faultHit:
			hit++
		case faultMissed:
			missed++
		default:
			never++
		}
	}
	return hit, missed, never
}

// quietUntil is when the next thing in the world happens, at most limit from
// now.
func (w *World) quietUntil(limit time.Duration) time.Time {
	t := w.now.Add(limit)
	if n, ok := w.next(); ok && n.Before(t) {
		return n
	}
	return t
}
