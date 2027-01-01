package sim

import (
	"time"
)

// firing is one fault on its way.
type firing struct {
	Fault
	armed bool // its moment is known, so it is not waited for any more
	// second says that it belongs to the second of two nights, which has no
	// faults of the scenario.
	second bool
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
	if w.calm && !f.second {
		return
	}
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
		return w.hub.acts(t, p, w.hub.closePR)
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
		w.gate.away(until)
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
		return w.hub.breakDeploy(t, p)
	case PersonMerges:
		return w.hub.acts(t, p, func(pr *PullRequest) {
			seen := value(p.During, "") == duringOpen
			raced := p.During != nil && !seen && pr.draft
			w.hub.personMerges(pr)
			pr.raced = raced
			if seen {
				pr.ordered = w.now.Add(time.Second) // GitHub's times are whole seconds, and nobody reads faster
			}
		})
	case MergesNow:
		return w.hub.acts(t, p, func(pr *PullRequest) {
			head := pr.head
			if value(p.During, "") == duringOpen {
				head = pr.before
			}
			w.hub.mergeNow(pr, head)
		})
	case PersonAsks:
		return w.hub.acts(t, p, func(pr *PullRequest) {
			switch value(p.Cause, asksNow) {
			case asksNow:
				w.hub.say(pr, aWriter, saidChanges, "Do not merge this.")
			case asksNoMore:
				w.hub.say(pr, aWriter, saidApproved, "It can go.")
			case asksDismissed:
				w.hub.say(pr, aWriter, saidDismissed, "")
			case asksAsReader:
				w.hub.say(pr, aReader, saidChanges, "I do not like this.")
			}
		})
	case BaseChanged:
		return w.hub.acts(t, p, func(pr *PullRequest) { w.hub.baseTo(pr, otherBase) })
	case PersonDrafts, PersonReadies:
		draft := f.Kind == PersonDrafts
		if pr := w.hub.openOf(t); p.During == nil && pr != nil && pr.draft == draft {
			return false // it is one already, and nobody can tell what they want
		}
		return w.hub.acts(t, p, func(pr *PullRequest) { w.hub.setDraft(pr, draft, w.hub.somebody()) })
	case PersonRedrafts:
		return w.hub.acts(t, p, func(pr *PullRequest) {
			w.hub.setDraft(pr, false, w.hub.somebody())
			w.hub.setDraft(pr, true, w.hub.somebody())
		})
	case PersonOpens:
		if w.hub.openOf(t) != nil {
			return false
		}
		t.opens = value(p.Cause, opensDraft)
	case EventsLate:
		w.hub.late = minutes(*p.Minutes)
	case OneLogin:
		w.hub.oneLogin = true
	case OtherApp:
		w.hub.otherApp = true
	case EdgeAdded:
		return w.addOrder(t, *p.After)
	case ReviewSays, StatusLate, StatusTwice, WebhooksLate, WebhooksLost, ServerRestart:
		return w.gate.strike(t, f.Kind, p)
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
