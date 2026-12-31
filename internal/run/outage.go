package run

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// outageMemory is how long a failure that was repeated is remembered after the
// last repeat.
const outageMemory = 60 * time.Minute

// repeatLimit is how long a repeat may be asked for without running. A check
// that is no workflow of the repository cannot be repeated from outside.
const repeatLimit = 30 * time.Minute

const (
	// silence is how long no check may finish for anybody before that says
	// GitHub's runners or its merge queue stand still.
	silence = 30 * time.Minute
	// catchUp is how long a change that waited gets once others get through
	// again.
	catchUp = 60 * time.Minute
)

// Remember returns the Outages for the next pass, given this pass's facts and
// the actions that were carried out. A failure is remembered from its first
// repeat until a task it hit passes its checks, or for an hour after the last
// repeat. It is what tells a failure that came back from a new one, and a
// failure of one change from a failure of many.
func Remember(f Facts, done []Action) map[string]Outage {
	p := newPass(f)
	out := map[string]Outage{}
	for sig, o := range f.Outages {
		// Checks that pass after an update do not end the row: main may have moved
		// on once more.
		if p.remembered(o) && (strings.HasPrefix(sig, askedToUpdate) || !p.passedSince(sig, o)) {
			o.Tasks = slices.Clone(o.Tasks)
			out[sig] = o
		}
	}
	for _, act := range done {
		i := slices.IndexFunc(p.open, func(a Attempt) bool { return a.ID == act.AttemptID })
		if act.Outage == "" || i < 0 {
			continue
		}
		o, ok := out[act.Outage]
		if !ok {
			// Not when it was first seen: a repeat may have had to wait for the
			// rest of the workflow run.
			o.Since = f.Now
		}
		if strings.HasPrefix(act.Outage, askedToRebase) && f.Now.Sub(o.LastRetry) >= rebasePause {
			o.Since = f.Now
		}
		if act.Check != nil && !act.Check.FinishedAt.Before(o.Asked) {
			o.Asked = f.Now
		}
		o.LastRetry = f.Now
		if task := p.open[i].Task; !slices.Contains(o.Tasks, task) {
			o.Tasks = append(o.Tasks, task)
		}
		out[act.Outage] = o
	}
	return out
}

// signKey is what a check's signature depends on.
type signKey struct{ name, conclusion, log string }

// sign is Signature.
func (p *pass) sign(c Check) string { return p.read(c).signature }

// read reads a check's failure, once per pass: a log can be long.
func (p *pass) read(c Check) reading {
	k := signKey{c.Name, c.Conclusion, c.Log}
	r, ok := p.signed[k]
	if !ok {
		if failed(c) && !aggregates(c.Log) {
			r = read(c)
		}
		p.signed[k] = r
	}
	return r
}

// readChecks notes what an attempt's checks fail with. A failure in the merge
// queue from before the head's own checks was about an older head.
func (p *pass) readChecks(a Attempt) {
	all, own := map[string]bool{}, map[string]bool{}
	var headAt time.Time
	for _, c := range a.PR.Checks {
		if !c.FromQueue && c.FinishedAt.After(headAt) {
			headAt = c.FinishedAt
		}
	}
	for _, c := range a.PR.Checks {
		sig := p.sign(c)
		if sig == "" || c.FromQueue && c.FinishedAt.Before(headAt) {
			continue
		}
		all[sig] = true
		p.ill[a.ID] = p.ill[a.ID] || p.read(c).infra != ""
		if !c.FromQueue {
			own[sig] = true
		}
	}
	p.failing[a.ID], p.red[a.ID] = all, own
}

func (p *pass) remembered(o Outage) bool {
	return p.since(hubNeeds, o.Since, o.LastRetry) < outageMemory
}

// passedSince is whether the failure is gone: nobody shows it, and a task it
// hit has passed all its checks after the last repeat.
func (p *pass) passedSince(sig string, o Outage) bool {
	gone := false
	for _, a := range p.open {
		if p.failing[a.ID][sig] {
			return false
		}
		if a.PR == nil || !a.PR.ChecksDone || !slices.Contains(o.Tasks, a.Task) {
			continue
		}
		gone = gone || slices.ContainsFunc(a.PR.Checks, func(c Check) bool { return passed(c) && c.FinishedAt.After(o.LastRetry) })
	}
	return gone
}

// outage returns what is remembered of a failure.
func (p *pass) outage(sig string) Outage {
	if o, ok := p.Outages[sig]; ok && p.remembered(o) {
		return o
	}
	return Outage{}
}

// classify asks Classify with all this pass knows.
func (p *pass) classify(a Attempt, c Check) Verdict {
	sig := p.sign(c)
	o := p.outage(sig)
	mine := slices.Contains(o.Tasks, a.Task)
	seen := Seen{
		OnMain:    sig != "" && p.onMain[a.Repo][sig],
		Repeated:  mine && !p.outdated(a, c),
		Elsewhere: slices.ContainsFunc(o.Tasks, func(t string) bool { return t != a.Task }),
	}
	// A pass elsewhere tells something only when this check failed after it:
	// when an outage ends, others pass first.
	from := o.Since
	if p.read(c).infra != "" {
		from = o.LastRetry.Add(-probeEvery) // others may have got through in between
	}
	seen.PassesElsewhere = seen.Repeated && p.passedBetween(a, c, from, c.FinishedAt)
	for _, other := range p.open {
		seen.Elsewhere = seen.Elsewhere || other.ID != a.ID && sig != "" && p.failing[other.ID][sig]
	}
	for name, known := range p.Outages {
		// Another failure is what the earlier runs were repeated for.
		seen.New = seen.New || !mine && !strings.HasPrefix(name, askedToMerge) && !strings.HasPrefix(name, askedToRebase) && !strings.HasPrefix(name, askedToUpdate) && p.remembered(known) && slices.Contains(known.Tasks, a.Task)
	}
	return Classify(c, a.Change.Diff, seen)
}

// outdated is whether a failure was repeated already and GitHub still shows
// the run from before.
func (p *pass) outdated(a Attempt, c Check) bool {
	o := p.outage(p.sign(c))
	return slices.Contains(o.Tasks, a.Task) && !c.FinishedAt.After(o.LastRetry)
}

// passedBetween is whether the same check passed for another change after one
// moment and not after the other.
func (p *pass) passedBetween(a Attempt, c Check, from, to time.Time) bool {
	return slices.ContainsFunc(p.open, func(o Attempt) bool {
		return o.ID != a.ID && o.Repo == a.Repo && o.PR != nil && slices.ContainsFunc(o.PR.Checks, func(oc Check) bool {
			return oc.Name == c.Name && passed(oc) && oc.FinishedAt.After(from) && !oc.FinishedAt.After(to)
		})
	})
}

// judged is a failed check with its verdict.
type judged struct {
	Check
	Verdict
}

// judge classifies the failed checks. A check that only reports another job
// says nothing next to the job it reports.
func (p *pass) judge(a Attempt, bad []Check) []judged {
	var js []judged
	for _, c := range bad {
		js = append(js, judged{c, p.classify(a, c)})
	}
	if slices.ContainsFunc(js, func(j judged) bool { return j.Signature != "" }) {
		js = slices.DeleteFunc(js, func(j judged) bool { return j.Signature == "" })
	}
	return js
}

// failed decides for a change whose own checks failed. One real failure is
// enough for a repair, since the push that ends it runs every check again.
func (p *pass) failed(a Attempt, pr *PullRequest, bad []Check, ended time.Time) []Action {
	for _, c := range bad {
		if p.outdated(a, c) && p.Now.Sub(p.outage(p.sign(c)).LastRetry) < lagLimit {
			return withState(a, model.AttemptWaiting) // the repeat does not show yet
		}
	}
	js := p.judge(a, bad)
	if i := slices.IndexFunc(js, func(j judged) bool { return j.Kind == VerdictReal }); i >= 0 {
		j := js[i]
		switch {
		case p.late:
		case !j.FinishedAt.IsZero() && j.FinishedAt.Before(ended):
			// The last agent ended after this failure and pushed nothing for
			// it. One more run shows whether it was right.
			if j.RunBusy {
				return withState(a, model.AttemptWaiting)
			}
			return withState(a, model.AttemptWaiting, rerun(a, j, "the agent changed nothing for it: "+j.Reason))
		case pr.Behind && !j.Own && repairs(a) == 0 && j.Attempt > 1:
			// It is not plainly the change's own, and main has moved. The fix
			// may be there, and a repeat still tests the old main.
			return p.rebase(a, "main has moved since: "+j.Reason, j.Signature)
		}
		return p.repair(a, j)
	}
	if p.late {
		return park(a, model.ParkStopped, sentences(p.fails(js[0]), "the run ended before it was repeated"))
	}

	// Repeat what is due. One repeat covers every failed job of a workflow run.
	type group struct {
		first judged
		due   bool
	}
	var order []string
	groups := map[string]*group{}
	for _, j := range js {
		due, giveUp := p.due(a, j)
		if giveUp != "" {
			return park(a, model.ParkOutage, giveUp)
		}
		key := j.Name
		if j.RunID != 0 {
			key = fmt.Sprint(j.RunID)
		}
		if g, ok := groups[key]; ok {
			g.due = g.due && due
			continue
		}
		groups[key] = &group{first: j, due: due}
		order = append(order, key)
	}
	var acts []Action
	for _, key := range order {
		g := groups[key]
		switch {
		case !g.due:
		case g.first.Kind == VerdictShared && pr.Behind && read(g.first.Check).infra == "":
			// What broke main is fixed on main, if it is, and a repeat still
			// tests the old main.
			return p.rebase(a, g.first.Reason, g.first.Signature)
		default:
			acts = append(acts, rerun(a, g.first, g.first.Reason))
		}
	}
	return withState(a, model.AttemptWaiting, acts...)
}

func rerun(a Attempt, j judged, note string) Action {
	act := one(a, ActRerun, note)
	c := j.Check
	act.Check, act.Outage = &c, j.Signature
	return act
}

func repairs(a Attempt) int {
	return max(a.Repairs, countAgents(a, func(g model.RunAgent) bool { return g.Purpose == model.AgentRepair }))
}

func (p *pass) repair(a Attempt, j judged) []Action {
	if n := repairs(a); n >= p.Run.Limits.MaxRepairs {
		return park(a, model.ParkChecks, because(fmt.Sprintf("its check %s still fails after %d repairs", j.Name, n), p.why(j)))
	}
	if p.late {
		return park(a, model.ParkStopped, sentences(p.fails(j), "the run ended before it was repaired"))
	}
	c := j.Check
	return p.relaunch(a, model.AgentRepair, j.Name+": "+j.Reason, &c)
}

// fails says which check fails, and how, for a person who has read nothing yet.
func (p *pass) fails(j judged) string {
	where := " fails"
	if j.FromQueue {
		where = " fails in the merge queue"
	}
	return because("its check "+j.Name+where, p.why(j))
}

// why is the failure itself where that says enough, and the verdict on it where
// it is not the change's fault.
func (p *pass) why(j judged) string {
	if r := p.read(j.Check); j.Signature != "" && r.infra == "" && (j.Kind == VerdictReal || j.Kind == VerdictUndecided) {
		return r.what
	}
	return j.Reason
}

// due is whether a failure that is not the change's fault may be repeated now,
// or why it is not worth waiting any longer.
func (p *pass) due(a Attempt, j judged) (now bool, giveUp string) {
	if j.RunBusy {
		return false, "" // GitHub would refuse it, and the time counts for nothing
	}
	failedAt := j.FinishedAt
	if failedAt.IsZero() {
		failedAt = a.UpdatedAt
	}
	works := p.passedBetween(a, j.Check, failedAt, p.Now) // for others, by now
	o := p.outage(j.Signature)
	switch j.Kind {
	case VerdictInfrastructure:
		if j.Attempt > len(infraWaits) && p.illAlone(a, j) {
			return false, because("its checks cannot run", j.Reason)
		}
		return works || p.since(nil, failedAt) >= infraWaits[min(max(j.Attempt, 1), len(infraWaits))-1], ""
	case VerdictShared:
		if works {
			return true, ""
		}
		if p.prober(j.Signature) != a.ID || p.probing(a, j.Signature, o) {
			return false, ""
		}
		return p.since(nil, o.LastRetry, failedAt) >= probeEvery, ""
	}
	asked := o.Asked
	if asked.IsZero() {
		asked = o.Since
	}
	if p.outdated(a, j.Check) && p.since(hubNeeds, asked) >= repeatLimit {
		return false, because("a repeat of its check was asked for and never ran", j.Reason)
	}
	return true, ""
}

// illAlone is whether the infrastructure has failed one change for too long, no
// other one now, and nobody got through since.
func (p *pass) illAlone(a Attempt, j judged) bool {
	o := p.outage(j.Signature)
	if !slices.Contains(o.Tasks, a.Task) || p.since(hubNeeds, o.Since) < outageLimit {
		return false
	}
	if p.passedBetween(a, j.Check, j.FinishedAt, p.Now) || slices.ContainsFunc(p.Run.Attempts, func(b model.RunAttempt) bool {
		return b.ID != a.ID && b.MergeSHA != "" && b.UpdatedAt.After(j.FinishedAt)
	}) {
		return false // one more repeat shows whether it does too
	}
	return !slices.ContainsFunc(p.open, func(b Attempt) bool { return b.ID != a.ID && p.ill[b.ID] })
}

// stuckAlone is whether a change has waited too long for GitHub while others
// got through. When nobody does, GitHub's runners or its merge queue stand
// still, and to wait costs nothing.
func (p *pass) stuckAlone(a Attempt, moved time.Time) bool {
	waited := p.since(hubNeeds, a.UpdatedAt, moved)
	if waited < stuckLimit {
		return false
	}
	// When something got through for the others since.
	since := p.Now.Add(-waited)
	signs := []time.Time{since}
	sign := func(t time.Time) {
		if t.After(since) && !t.After(p.Now) {
			signs = append(signs, t)
		}
	}
	others := false // whether one of them waits or fails like this one
	for _, b := range p.open {
		if b.ID == a.ID {
			continue
		}
		others = others || p.ill[b.ID] || p.waits(b)
		if b.PR != nil {
			for _, c := range b.PR.Checks {
				if !p.ill[b.ID] {
					sign(c.FinishedAt)
				}
			}
		}
	}
	for _, b := range p.Run.Attempts {
		if b.ID != a.ID && b.MergeSHA != "" {
			sign(b.UpdatedAt)
		}
	}
	slices.SortFunc(signs, time.Time.Compare)
	if others && p.Now.Sub(signs[len(signs)-1]) >= silence {
		return false
	}
	for i := 1; i < len(signs); i++ {
		if signs[i].Sub(signs[i-1]) >= silence && p.Now.Sub(signs[i]) < catchUp {
			return false
		}
	}
	return true
}

// waits is whether an attempt waits for its push, its checks or the queue.
func (p *pass) waits(a Attempt) bool {
	last := lastAgent(a)
	if a.Sandbox.Agent != nil || a.Sandbox.Alive || a.State == model.AttemptMerged || last == nil || last.Outcome != model.AgentDone {
		return false
	}
	return a.PR == nil || a.PR.Open && (a.PR.Queued || !a.PR.ChecksDone)
}

// othersRefused is when GitHub last did not take the merge of another change
// it was asked for more than once.
func (p *pass) othersRefused(a Attempt) time.Time {
	at := time.Time{}
	for name, o := range p.Outages {
		if strings.HasPrefix(name, askedToMerge) && name != askedToMerge+a.Task && o.LastRetry.After(at) {
			at = o.LastRetry
		}
	}
	return at
}

// prober is the one attempt whose checks are repeated for a shared failure
// while the others wait: the oldest that shows it and has nothing else to do.
func (p *pass) prober(sig string) int64 {
	for _, a := range p.open {
		if !p.red[a.ID][sig] || a.Sandbox.Agent != nil || a.Sandbox.Alive || !a.PR.ChecksDone || a.PR.Queued {
			continue
		}
		if slices.ContainsFunc(a.PR.Checks, func(c Check) bool { return !c.FromQueue && c.RunBusy }) {
			continue
		}
		if !slices.ContainsFunc(a.PR.Checks, func(c Check) bool {
			return !c.FromQueue && failed(c) && p.classify(a, c).Kind == VerdictReal
		}) {
			return a.ID
		}
	}
	return 0
}

// probing is whether another attempt's checks run again for this failure now.
func (p *pass) probing(a Attempt, sig string, o Outage) bool {
	return !o.LastRetry.IsZero() && p.Now.Sub(o.LastRetry) < 3*probeEvery && slices.ContainsFunc(p.open, func(b Attempt) bool {
		return b.ID != a.ID && !p.failing[b.ID][sig] && slices.Contains(o.Tasks, b.Task) && b.PR != nil && b.PR.Open && !b.PR.ChecksDone
	})
}

// thrownOut decides for a green change that the merge queue sent back. The
// queue tests it together with main and the changes ahead of it.
func (p *pass) thrownOut(a Attempt, pr *PullRequest, doneAt time.Time) []Action {
	times := max(1, pr.Dequeues)
	var bad []Check
	for _, c := range pr.Checks {
		// An older failure was about an older head.
		if c.FromQueue && failed(c) && (c.FinishedAt.IsZero() || c.FinishedAt.After(doneAt)) {
			bad = append(bad, c)
		}
	}
	js := p.judge(a, bad)
	if times > maxDequeues {
		note := fmt.Sprintf("the merge queue threw it out %d times", times)
		// Not for a failure that is not its own, which may hit it again and
		// again before it is over.
		i := slices.IndexFunc(js, func(j judged) bool { return j.Kind != VerdictInfrastructure && j.Kind != VerdictShared })
		switch {
		case len(js) == 0:
			return park(a, model.ParkChecks, note)
		case i >= 0:
			return park(a, model.ParkChecks, because(note, p.why(js[i])))
		case js[0].Kind == VerdictInfrastructure && p.illAlone(a, js[0]):
			return park(a, model.ParkOutage, because(note, js[0].Reason))
		}
	}
	if i := slices.IndexFunc(js, func(j judged) bool { return j.Kind == VerdictReal }); i >= 0 {
		if pr.Behind && times < maxDequeues && !p.late {
			return p.rebase(a, "it fails together with what is on main now: "+js[i].Reason, js[i].Signature)
		}
		return p.repair(a, js[i])
	}
	if p.late {
		note := "the run ended, and the merge queue threw it out"
		if len(js) > 0 {
			note = because(note, p.why(js[0]))
		}
		return park(a, model.ParkStopped, note)
	}
	if len(js) == 0 {
		if pr.Behind {
			return p.rebase(a, "the merge queue threw it out, and main has moved", "")
		}
		if p.since(nil, a.UpdatedAt) < infraWaits[1] {
			return nil
		}
		return p.merge(a, pr, "")
	}
	j := slices.MaxFunc(js, func(a, b judged) int { return cmp.Compare(p.pause(a, times), p.pause(b, times)) })
	if p.since(nil, j.FinishedAt, a.UpdatedAt) < p.pause(j, times) {
		return nil
	}
	return p.merge(a, pr, j.Signature)
}

// pause is how long a change waits before it is queued again.
func (p *pass) pause(j judged, times int) time.Duration {
	switch j.Kind {
	case VerdictInfrastructure:
		return infraWaits[min(times, len(infraWaits))-1]
	case VerdictShared:
		return probeEvery
	}
	return 0
}
