package runnertest

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Decide is a short stand-in for the rules in internal/run. It knows enough to
// drive a run from ready tasks to merged ones, so that the runner can be
// tested without a change of the rules changing its tests.
func Decide(f run.Facts) []run.Action {
	var out []run.Action
	open := 0
	for _, a := range f.Attempts {
		if a.Sandbox.Agent != nil {
			open++
		}
	}
	free := f.Run.Limits.MaxAgents - open
	for _, a := range f.Attempts {
		acts := decide(f, a)
		if len(acts) == 1 && acts[0].Kind == run.ActLaunch {
			if f.Run.State != model.RunActive || free <= 0 {
				continue
			}
			free--
		}
		for i := range acts {
			acts[i].AttemptID = a.ID
		}
		out = append(out, acts...)
	}
	if f.Run.State != model.RunActive || f.Down[run.ServiceWorklode] {
		return out
	}
	asked := f.LastNext != "" && f.Now.Sub(f.LastNextAt) < 10*time.Minute
	switch {
	case asked && len(f.Attempts) == 0 && f.LastNext == model.NoAttemptNoneReady:
		out = append(out, run.Action{Kind: run.ActEnd, End: model.RunEndIdle})
	case asked && len(f.Attempts) == 0 && f.LastNext == model.NoAttemptBudget:
		out = append(out, run.Action{Kind: run.ActEnd, End: model.RunEndBudget})
	case !asked && free > 0:
		out = append(out, run.Action{Kind: run.ActNext})
	}
	return out
}

func act(k run.ActionKind) []run.Action { return []run.Action{{Kind: k}} }

func park(why model.ParkReason, note string) []run.Action {
	return []run.Action{{Kind: run.ActPark, Park: why, Note: note}}
}

func end(alive bool, o model.AgentOutcome) []run.Action {
	kind := run.ActSettle
	if alive {
		kind = run.ActKill
	}
	return []run.Action{{Kind: kind, Outcome: o}}
}

func start(why model.AgentPurpose, c *run.Check) []run.Action {
	return []run.Action{{Kind: run.ActLaunch, Purpose: why, Check: c}}
}

func to(s model.AttemptState) []run.Action {
	return []run.Action{{Kind: run.ActState, State: s}}
}

func decide(f run.Facts, a run.Attempt) []run.Action {
	limits, over, pr := f.Run.Limits, f.Run.State == model.RunEnded, a.PR
	if f.Down[run.ServiceWorklode] {
		if over && pr != nil && pr.Queued {
			return act(run.ActUnqueue)
		}
		return nil
	}
	if s := a.Sandbox; s.Agent != nil {
		switch {
		case s.Result != "":
			return end(s.Alive, s.Result)
		case over, a.Taken:
			return end(s.Alive, model.AgentKilled)
		case s.OutOfMoney:
			return end(s.Alive, model.AgentBroke)
		case !s.Alive && s.ProgressAt.IsZero():
			return end(false, model.AgentKilled)
		case !s.Alive:
			return end(false, model.AgentCrashed)
		case f.Now.Sub(s.ProgressAt) > 20*time.Minute && !f.Down[run.ServiceModel]:
			return end(true, model.AgentHung)
		}
		return nil
	}
	if a.State == model.AttemptMerged || pr != nil && pr.Merged {
		switch {
		case a.State != model.AttemptMerged:
			return to(model.AttemptMerged)
		case a.Deploy == run.DeployConfirmed:
			return to(model.AttemptLanded)
		case a.Deploy == run.DeployFailed:
			return park(model.ParkDeploy, "")
		}
		return nil
	}
	switch {
	case over && pr != nil && pr.Queued:
		return act(run.ActUnqueue)
	case a.Taken:
		return park(model.ParkTaken, "")
	case over:
		return park(model.ParkStopped, "")
	case len(a.Agents) == 0:
		return nil
	}
	switch last := a.Agents[len(a.Agents)-1]; last.Outcome {
	case model.AgentBlocked:
		return park(model.ParkBlocked, a.Sandbox.Note)
	case model.AgentBroke:
		return park(model.ParkTaskBudget, "")
	case model.AgentCrashed, model.AgentHung, model.AgentKilled:
		if a.Restarts >= limits.MaxRestarts {
			return park(model.ParkCrashed, "")
		}
		return start(model.AgentResume, nil)
	}
	switch {
	case a.Change.SHA == "":
		return park(model.ParkNoChange, "")
	case f.Down[run.ServiceGitHub]:
		return nil
	case pr == nil || !a.Change.Pushed:
		return act(run.ActPublish)
	case !pr.Open:
		return park(model.ParkClosed, "")
	case pr.HeadSHA != a.HeadSHA:
		return park(model.ParkTaken, "")
	case a.Change.Conflict:
		return start(model.AgentRebase, nil)
	case pr.Conflicting:
		return act(run.ActRebase)
	case pr.Queued || !pr.ChecksDone:
		return nil
	}
	return checked(f, a, pr)
}

// Flaky in a failed check's log makes the stand-in repeat it.
const Flaky = "flaky"

func checked(f run.Facts, a run.Attempt, pr *run.PullRequest) []run.Action {
	if i := slices.IndexFunc(pr.Checks, func(c run.Check) bool { return c.Conclusion != "success" }); i >= 0 {
		c := &pr.Checks[i]
		switch {
		case c.Conclusion == "":
			return nil
		case strings.Contains(c.Log, Flaky):
			if a.Reruns >= 5 {
				return park(model.ParkOutage, "")
			}
			return []run.Action{{Kind: run.ActRerun, Check: c, Outage: Flaky}}
		case a.Repairs >= f.Run.Limits.MaxRepairs:
			return park(model.ParkChecks, "")
		}
		return start(model.AgentRepair, c)
	}
	switch {
	case a.Change.Review != "":
		return park(model.ParkReview, a.Change.Review)
	case !f.Run.Limits.MayMerge:
		return park(model.ParkMergeOff, "")
	case f.Run.State != model.RunActive:
		return nil
	case a.State == model.AttemptMerging && f.Now.Sub(a.UpdatedAt) < 2*time.Minute:
		return nil // it does not show yet
	}
	merge := []run.Action{{Kind: run.ActMerge, HeadSHA: pr.HeadSHA}}
	if a.State == model.AttemptMerging {
		return append(to(model.AttemptWaiting), append(to(model.AttemptMerging), merge...)...)
	}
	return append(to(model.AttemptMerging), merge...)
}

// Remember is the stand-in's memory: every failure that was repeated, for an
// hour.
func Remember(f run.Facts, done []run.Action) map[string]run.Outage {
	out := maps.Clone(f.Outages)
	if out == nil {
		out = map[string]run.Outage{}
	}
	maps.DeleteFunc(out, func(_ string, o run.Outage) bool { return f.Now.Sub(o.LastRetry) > time.Hour })
	for _, act := range done {
		if act.Outage == "" {
			continue
		}
		o := out[act.Outage]
		if o.Since.IsZero() {
			o.Since = f.Now
		}
		o.LastRetry = f.Now
		out[act.Outage] = o
	}
	return out
}
