package cmd

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const usd = 1_000_000

// TestNightCap says which runs count for the night, how much, and how long.
func TestNightCap(t *testing.T) {
	now := time.Date(2026, 3, 2, 22, 0, 0, 0, time.UTC)
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	at := func(hours float64) string { return ago(-hours).Local().Format(time.RFC3339) }
	// run was created long before it began, as one that had to wait.
	run := func(id, budget, spent int64, began float64, change func(*model.Run)) nightRun {
		r := nightRun{Run: model.Run{ID: id, State: model.RunEnded, CreatedAt: ago(30), Runner: "other", SpentMicros: spent * usd,
			Limits: model.RunLimits{BudgetMicros: budget * usd, ExpiresAt: ago(-10)}}, began: ago(began)}
		ended := ago(1)
		r.EndedAt = &ended
		if change != nil {
			change(&r.Run)
		}
		return r
	}
	live := func(r *model.Run) { r.State, r.EndedAt = model.RunActive, nil }
	waiting := func(id int64, runner string) nightRun {
		r := run(id, 40, 0, 0, live)
		r.began, r.Runner = time.Time{}, runner
		seen := ago(0.01)
		r.RunnerSeenAt = &seen
		return r
	}
	for name, tc := range map[string]struct {
		budget int64
		self   nightRun // instead of a run with the budget that waits
		others []nightRun
		want   string // what the refusal says, or empty
	}{
		"the first one":                {budget: 40},
		"what is left is enough":       {budget: 30, others: []nightRun{run(1, 40, 10, 3, nil)}},
		"a dollar too much":            {budget: 31, others: []nightRun{run(1, 40, 10, 11, nil)}, want: "its budget is $31.00, and of the $40.00 for one night (--max-budget) run 1 spent or may still spend $10.00. It can be taken from " + at(9)},
		"a second full one":            {budget: 40, others: []nightRun{run(1, 40, 40, 11, nil)}, want: "It can be taken from " + at(9)},
		"the next evening":             {budget: 40, others: []nightRun{run(1, 40, 40, 20, nil)}},
		"a minute early":               {budget: 40, others: []nightRun{run(1, 40, 40, 19.99, nil)}, want: "run 1 spent"},
		"the oldest leaves room":       {budget: 20, others: []nightRun{run(2, 40, 15, 12, nil), run(1, 40, 15, 15, nil)}, want: "runs 1, 2 spent or may still spend $30.00. It can be taken from " + at(5)},
		"no time left then":            {budget: 40, others: []nightRun{run(1, 40, 1, 9, nil)}, want: "That is free again at " + at(11) + ". This run's time is up at " + at(10) + ", so start another one then"},
		"one that is not over":         {budget: 1, others: []nightRun{run(1, 40, 2, 11, live)}, want: "may still spend $40.00. That is free again at " + at(10)},
		"one that will never be":       {budget: 1, others: []nightRun{run(1, 40, 2, 23, live)}, want: "may still spend $40.00"},
		"what the meter missed":        {budget: 30, others: []nightRun{run(1, 10, 9, 3, func(r *model.Run) { r.OverspentMicros = 2 * usd })}, want: "$11.00"},
		"agents not yet put away":      {budget: 30, others: []nightRun{run(1, 40, 30, 21, func(r *model.Run) { r.ReservedMicros = 11 * usd })}, want: "spend $11.00. When it can be taken depends on run 1"},
		"one that begins elsewhere":    {budget: 1, others: []nightRun{waiting(1, "other")}, want: "depends on run 1"},
		"one that waits as well":       {budget: 40, others: []nightRun{waiting(1, "")}},
		"its own, after a restart":     {self: run(7, 40, 5, 2, func(r *model.Run) { live(r); r.Runner = "me" }), others: []nightRun{run(1, 40, 40, 3, nil)}},
		"another's, with room":         {self: run(7, 40, 5, 2, live), others: []nightRun{run(8, 40, 40, 1, nil)}},
		"another's, without room":      {self: run(7, 40, 5, 2, live), others: []nightRun{run(1, 40, 1, 3, nil)}, want: "run 1 spent"},
		"it does not count for itself": {budget: 40, others: []nightRun{waiting(7, "other")}},
	} {
		t.Run(name, func(t *testing.T) {
			self := tc.self
			if self.ID == 0 {
				self = run(7, tc.budget, 0, 0, live)
				self.began, self.Runner = time.Time{}, ""
			}
			n := nightCap{micros: 40 * usd, began: map[int64]time.Time{}}
			for _, r := range append(tc.others, self) {
				if !r.began.IsZero() {
					n.began[r.ID] = r.began
				}
			}
			err := n.refuse(self.Run, append(tc.others, self), "me", now)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got  %v\nwant %s", err, tc.want)
			}
		})
	}
}

// spent makes a run that is over: it took its first task so long ago.
func spent(micros int64, ago time.Duration) func(*model.Run) {
	return func(r *model.Run) {
		ended := time.Now()
		r.State, r.EndedAt, r.EndReason, r.Runner, r.SpentMicros = model.RunEnded, &ended, model.RunEndIdle, "another-machine", micros
		r.Attempts = []model.RunAttempt{{ID: 1, Task: "WL-1", State: model.AttemptLanded, StartedAt: ended.Add(-ago), EndedAt: &ended}}
	}
}

func budget(micros int64, more ...func(*model.Run)) func(*model.Run) {
	return func(r *model.Run) {
		r.Limits.BudgetMicros = micros
		for _, change := range more {
			change(r)
		}
	}
}

// TestRunServeWithinANight takes no second run in one evening whose budget is
// not left, says so once, and takes it when it is left again.
func TestRunServeWithinANight(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.add(1, budget(40*usd, spent(5*usd, time.Hour), func(r *model.Run) { r.ReservedMicros = 20 * usd }))
	n.add(2, budget(30*usd, func(r *model.Run) { r.Limits.ExpiresAt = time.Now().Add(23 * time.Hour) }))
	n.add(3, budget(25*usd))
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	if got := s.drove(); !slices.Equal(got, []string{"3"}) || n.state(2) != model.RunActive {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	n.set(func() { n.asked = 0 })
	s.until("questions", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 2 })
	n.set(func() { n.runs[1].Change(func(r *model.Run) { r.ReservedMicros = 0 }) })
	s.until("run 2", func() bool { return n.state(2) == model.RunEnded })
	s.leave(os.Interrupt)
	want := "Run 2 is skipped: its budget is $30.00, and of the $50.00 for one night (--max-budget) run 1 spent or may still spend $25.00. It can be taken from "
	if strings.Count(s.story(), want) != 1 || strings.Count(s.story(), "Run 2 is skipped") != 1 {
		t.Errorf("it does not say it once:\n%s", s.story())
	}
}

// TestRunServeCountsWhatItSpent has the service's own runs count too, also when
// it begins again with an empty state directory.
func TestRunServeCountsWhatItSpent(t *testing.T) {
	n, _, state, start := serviceBed(t)
	n.add(1, budget(40*usd))
	n.set(func() {
		// The run costs something, though no task is ready here.
		n.taken = func() {
			n.runs[1].Change(func(r *model.Run) {
				attempts := *r
				spent(30*usd, time.Minute)(&attempts)
				r.Attempts, r.SpentMicros = attempts.Attempts, attempts.SpentMicros
			})
		}
	})
	n.add(2, budget(40*usd))
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	s.leave(os.Interrupt)
	if got := s.drove(); !slices.Equal(got, []string{"1"}) || !strings.Contains(s.story(), "run 1 spent or may still spend $30.00") {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	s = start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	s.leave(os.Interrupt)
	if got := s.drove(); len(got) != 0 || !strings.Contains(s.story(), "run 1 spent or may still spend $30.00") {
		t.Errorf("on an empty state directory it drove %v\n%s", got, s.story())
	}
}

// TestRunServeWithoutTheFigures takes no run while the server cannot say what
// the others spent.
func TestRunServeWithoutTheFigures(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.add(1, budget(40*usd, spent(1*usd, time.Hour)))
	n.add(2, budget(40*usd))
	n.set(func() { n.mute = "/api/v1/runs/1" })
	s := start("m")
	s.until("questions", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.asked > 3 })
	if got := s.drove(); len(got) != 0 || n.state(2) != model.RunActive {
		t.Errorf("it drove %v\n%s", got, s.story())
	}
	n.set(func() { n.mute = "" })
	s.until("run 2", func() bool { return n.state(2) == model.RunEnded })
	s.leave(os.Interrupt)
}

// TestRunServeBesideAnother begins no task when another machine took a run in
// the same moment, and both together are too much for the night.
func TestRunServeBesideAnother(t *testing.T) {
	n, _, _, start := serviceBed(t)
	n.add(1, budget(30*usd))
	n.add(2, budget(30*usd, func(r *model.Run) { r.Limits.Projects = []string{"there"} }))
	n.set(func() {
		n.taken = func() {
			now := time.Now()
			n.runs[2].Change(func(r *model.Run) {
				r.Limits.Projects, r.Runner, r.RunnerSeenAt = []string{"here"}, "another-machine", &now
			})
		}
	})
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	s.leave(os.Interrupt)
	if got := s.drove(); !slices.Equal(got, []string{"1"}) || n.state(1) != model.RunActive || !strings.Contains(s.story(), "Run 1 is skipped: its budget is $30.00") {
		t.Errorf("it drove %v, and run 1 is %s\n%s", got, n.state(1), s.story())
	}
}
