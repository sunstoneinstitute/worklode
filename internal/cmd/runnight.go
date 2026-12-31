package cmd

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

const (
	// nightWindow is how long a run counts against --max-budget, from its first
	// task on. It is less than a day, so that a night may begin earlier than the
	// one before it.
	nightWindow = 20 * time.Hour
	// nightAfter is how long a run counts at least once it is over. A long one
	// would else be forgotten the moment it ends.
	nightAfter = 8 * time.Hour
	// maxListedRuns is the most runs that the server lists at once.
	maxListedRuns = 200
)

// nightCap holds the runs of one night to --max-budget or --max-plan-budget
// together. It counts from the server's records alone, so that every machine comes
// to the same answer.
//
// A run counts from its first task on, not from when a person started it: one
// that had to wait for this cap begins hours later, and its money is spent then.
//
// Each way of paying has a cap of its own. A run that no runner has driven yet
// may become either, and counts for both.
type nightCap struct {
	micros int64
	onPlan bool                // the runs are paid by a plan, and not with a key
	began  map[int64]time.Time // by run, once it has begun: that never changes
}

// nightRun is a run and when it took its first task, zero if it has not.
type nightRun struct {
	model.Run
	began time.Time
}

func (r nightRun) money() int64 { return r.SpentMicros + r.ReservedMicros + r.OverspentMicros }

// counts returns what the run takes from the cap, and until when at the latest.
// Zero is a time that nobody can tell yet.
func (r nightRun) counts(name string, now time.Time) (micros int64, until time.Time) {
	left, ends := r.began.Add(nightWindow), r.Limits.ExpiresAt
	if r.EndedAt != nil {
		ends = *r.EndedAt
	}
	if after := ends.Add(nightAfter); left.Before(after) {
		left = after
	}
	switch {
	case r.State == model.RunEnded && now.Before(left):
		return r.money(), left
	case r.State == model.RunEnded:
		return r.ReservedMicros, time.Time{} // its agents are being put away
	case !r.began.IsZero():
		// It may still spend the rest of its budget.
		return max(r.money(), r.Limits.BudgetMicros), left
	case !runner.Free(r.Run, name, now):
		return r.Limits.BudgetMicros, time.Time{} // about to begin elsewhere
	}
	return 0, time.Time{}
}

// recent returns the runs in the projects that may count now.
func (n *nightCap) recent(ctx context.Context, c *cli.Client, projects []string, now time.Time) ([]nightRun, error) {
	over := func(r model.Run) bool {
		return r.State == model.RunEnded && r.ReservedMicros == 0 && r.EndedAt != nil && now.Sub(*r.EndedAt) >= nightWindow
	}
	var out []nightRun
	seen := map[int64]bool{}
	for _, project := range projects {
		list, _, err := c.ListRuns(ctx, model.RunListParams{Project: project, Limit: maxListedRuns})
		if err != nil {
			return nil, err
		}
		// A project has one run at a time, so older ones ended even earlier.
		if k := len(list.Runs); k >= maxListedRuns && !over(list.Runs[k-1]) {
			return nil, fmt.Errorf("project %s had more than %d runs in %.0f hours, too many to count what they cost", project, maxListedRuns, nightWindow.Hours())
		}
		for _, run := range list.Runs {
			r := nightRun{Run: run, began: n.began[run.ID]}
			if run.OnPlan != nil && *run.OnPlan != n.onPlan {
				continue
			}
			if seen[r.ID] || over(run) || r.State == model.RunEnded && r.money() == 0 {
				continue
			}
			seen[r.ID] = true
			if r.began.IsZero() {
				if r.Run, _, err = c.GetRun(ctx, r.ID); err != nil {
					return nil, err
				}
				for _, a := range r.Attempts {
					if r.began.IsZero() || a.StartedAt.Before(r.began) {
						r.began = a.StartedAt
						n.began[r.ID] = a.StartedAt
					}
				}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// refuse says why the run would take the night past the cap, and when it would
// not. recent are all runs that may count, this one too. Of two that have not
// begun, the one with the larger number stands back. With all, both do.
func (n *nightCap) refuse(run model.Run, recent []nightRun, name string, now time.Time, all bool) error {
	r := nightRun{Run: run, began: n.began[run.ID]}
	if !r.began.IsZero() && r.Runner == name {
		return nil // it was taken before, and its agents need a runner
	}
	type part struct {
		id, micros int64
		until      time.Time
	}
	var parts []part
	used, open := int64(0), false
	for _, o := range recent {
		if o.ID == r.ID || !r.began.IsZero() && (o.began.IsZero() || o.began.After(r.began)) {
			continue // one that began later has counted this one
		}
		if o.began.IsZero() && o.ID > r.ID && !all {
			continue
		}
		if micros, until := o.counts(name, now); micros > 0 {
			parts = append(parts, part{o.ID, micros, until})
			used += micros
			open = open || o.State != model.RunEnded
		}
	}
	want := max(r.Limits.BudgetMicros, r.money())
	if want+used <= n.micros {
		return nil
	}
	if len(parts) == 0 {
		return fmt.Errorf("it needs %s, and one night has %s (%s)", cli.USD(want), cli.USD(n.micros), capFlag(n.onPlan))
	}
	slices.SortFunc(parts, func(a, b part) int {
		if a.until.IsZero() != b.until.IsZero() {
			return cmp.Compare(b.until.Unix(), a.until.Unix()) // the unknown ones last
		}
		return cmp.Or(a.until.Compare(b.until), cmp.Compare(a.id, b.id))
	})
	var last part
	for left, i := used, 0; want+left > n.micros && i < len(parts); i++ {
		last = parts[i]
		left -= last.micros
	}
	when := "It can be taken from " + cli.LocalTime(last.until)
	if open {
		when += " at the latest"
	}
	switch {
	case last.until.IsZero():
		when = fmt.Sprintf("When it can be taken depends on run %d, which still holds money", last.id)
	case !last.until.Before(r.Limits.ExpiresAt):
		when = fmt.Sprintf("That is free again at %s. This run's time is up at %s, so start another one then", cli.LocalTime(last.until), cli.LocalTime(r.Limits.ExpiresAt))
	}
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		ids = append(ids, fmt.Sprint(p.id))
	}
	who := "run " + ids[0]
	if len(ids) > 1 {
		who = "runs " + strings.Join(ids, ", ")
	}
	return fmt.Errorf("its budget is %s, and of the %s for one night (%s) %s spent or may still spend %s. %s",
		cli.USD(want), cli.USD(n.micros), capFlag(n.onPlan), who, cli.USD(used), when)
}
