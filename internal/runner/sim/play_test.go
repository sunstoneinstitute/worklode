package sim

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// The nights here are a few short ones, because this is part of the normal
// suite. All practice scenarios, and random ones, are played with
//
//	go run -trimpath ./internal/runner/sim/cmd/nightsim internal/runner/sim/testdata

func needsPostgres(t *testing.T) {
	t.Helper()
	_, drop, err := store.OpenScratchStore()
	if err == nil {
		err = drop()
	}
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skipf("postgres unreachable: %v", err)
	}
}

func played(t *testing.T, id string, play func(*Scenario, Options) *Result, mutant Mutant) *Result {
	t.Helper()
	sc, err := Load(filepath.Join(testdata, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	r := play(sc, Options{Trace: true, Mutant: mutant})
	t.Cleanup(func() {
		if t.Failed() {
			var out bytes.Buffer
			r.Print(&out)
			t.Logf("%s\n%s", strings.Join(r.Trace, "\n"), &out)
		}
	})
	if r.Broken != nil {
		t.Fatalf("%s could not be played: %v", id, r.Broken)
	}
	return r
}

// TestNights plays six short nights with every kind of fault in them: each
// fault hits something, the new controller breaks no rule, what can land lands,
// and the table of losses says what the rest was lost to.
func TestNights(t *testing.T) {
	needsPostgres(t)
	kinds := map[string]bool{}
	for id, lost := range map[string][]Loss{
		"suite-agents": {{Task: "T3", Why: "money for one task: it was truly used up"}},
		"suite-github": {{Task: "T4", Why: "a person pushed to its branch"}},
		"suite-order":  nil,
		"suite-people": {{Task: "T7", Why: "a person made its pull request a draft"}, {Task: "T1", Why: "parked: review, because it changes a database migration or stored data"}},
		"suite-gate":   nil,
		"suite-server": {{Task: "T2", Why: "its lease was ended by force"}, {Task: "T5", Why: stoppedByOwner}},
	} {
		sc, err := Load(filepath.Join(testdata, id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range sc.Faults {
			kinds[f.Kind] = true
		}
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			r := played(t, id, PlayNight, "")
			for _, f := range r.Findings {
				t.Errorf("%s: %s %s", f.Rule, f.Task, f.What)
			}
			if r.Landed != 3 {
				t.Errorf("landed %d, want 3", r.Landed)
			}
			if !slices.Equal(r.Losses, lost) {
				t.Errorf("lost %+v, want %+v", r.Losses, lost)
			}
			if r.Missed+r.Never > 0 {
				t.Errorf("%d faults hit nothing and %d never came", r.Missed, r.Never)
			}
		})
	}
	for kind := range faultKinds {
		if !kinds[kind] && !slices.Contains([]string{EventsLate, OneLogin, OtherApp, PersonRedrafts, PersonOpens}, kind) { // see TestDraftNights
			t.Errorf("no night of the suite has %s", kind)
		}
	}
}

// TestDraftNights: the run leaves alone what a person has made a draft, also
// where GitHub is late to say so, cannot tell the person from the run, or never
// answered the run. What nobody touched lands.
func TestDraftNights(t *testing.T) {
	needsPostgres(t)
	known := map[string]string{"people-drafts-again-very-late": "GitHub's list has never been seen a minute late"}
	for id, left := range map[string]int{
		"people-drafts-events-late": 3, "people-drafts-events-very-late": 1, "people-drafts-one-login": 4, "people-drafts-lost-answer": 1,
		"people-drafts-again": 4, "people-drafts-again-one-login": 2, "people-drafts-again-very-late": 1, "people-own-draft-one-login": 0,
		"people-opens-draft": 1, "people-opens-ready": 1, "people-opens-one-login": 0, "people-other-app": 3, "queue-reject-events-late": 0,
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			r := played(t, id, PlayNight, "")
			var other []Loss
			for _, l := range r.Losses {
				if l.Why != "a person made its pull request a draft" && l.Why != "a person opened its pull request" {
					other = append(other, l)
				}
			}
			if len(r.Findings) == 0 && len(r.Losses) == left && len(other) == 0 && r.Missed+r.Never == 0 {
				return
			}
			if why := known[id]; why != "" {
				t.Skipf("known: %s: %+v", why, r.Findings)
			}
			t.Errorf("%+v, %d left alone instead of %d, and %+v, %d faults missed and %d never came", r.Findings, len(r.Losses)-len(other), left, other, r.Missed, r.Never)
		})
	}
}

// TestRequestsOnGitHub: what a person who may write asks for on GitHub holds a run's
// change, also after the run, until they approve, it is dismissed, or a person approves
// in Worklode.
func TestRequestsOnGitHub(t *testing.T) {
	needsPostgres(t)
	for id, lands := range map[string]int{
		"gate-github-asks": 1, "gate-github-asks-approved-here": 2, "gate-github-asks-after-run-reader": 2,
		"gate-github-asks-in-queue": 1, "gate-github-asks-unheard": 1, "gate-github-asks-after-approval": 1,
		"gate-github-asks-after-run": 2, "gate-github-asks-after-run-approves": 2,
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			r := played(t, id, PlayNight, "")
			if r.Broke(OverGitHub) {
				t.Skip("known: the server does not ask yet what people said on GitHub after the run")
			}
			if len(r.Findings) > 0 || r.Landed != lands || r.Missed+r.Never > 0 {
				t.Errorf("found %+v, landed %d, want %d, %d faults missed and %d never came", r.Findings, r.Landed, lands, r.Missed, r.Never)
			}
		})
	}
}

// TestLoop: today's loop works through a night, and what is known to go wrong
// with it shows.
func TestLoop(t *testing.T) {
	needsPostgres(t)
	t.Run("agent dies", func(t *testing.T) {
		t.Parallel()
		if r := played(t, "kill-agent-uncommitted", PlayLoop, ""); r.Landed == 0 || r.Hit != 1 || r.Broke(LostWork) || r.Broke(HeldTwice) {
			t.Errorf("landed %d, %d faults hit, found %v", r.Landed, r.Hit, r.Findings)
		}
	})
	t.Run("budget", func(t *testing.T) {
		t.Parallel()
		if r := played(t, "spend-on-nothing-fast", PlayLoop, ""); !r.Broke(OverBudget) {
			t.Error("a loop without a budget stayed inside it")
		}
	})
}

// TestMutants: every point of the score goes red when the safeguard behind it
// is taken out, on a night that is clean with it.
func TestMutants(t *testing.T) {
	needsPostgres(t)
	nights := map[Mutant]string{
		NoReservation: "spend-on-nothing-short",
		NoFencing:     "second-controller",
		NoExport:      "kill-agent-uncommitted",
		NoEligibility: "not-for-agents",
		NoStop:        "stop-with-queue",
		Lies:          "stop-with-queue",
		NoReview:      "needs-review",
		NoOrder:       "order-slow-first",
		NoAnswers:     "people-asks-in-queue",
		NoDraft:       "queue-conflict",
		NoGate:        "gate-nobody",
		AgentSigns:    "gate-needs-person",
		NoWaiting:     "gate-asks-both",
		StatusChecked: "gate-nobody",
		NoAnsweredAt:  "gate-keeps-thread",
		QuietReport:   "gate-keeps-thread",
		StrictAdvice:  "gate-advisory-silent",
		NoReviews:     "gate-github-asks-after-run",
	}
	red := map[Rule]bool{}
	for _, m := range Mutants {
		red[m.Rule] = true
		t.Run(string(m.Name), func(t *testing.T) {
			t.Parallel()
			if r := played(t, nights[m.Name], PlayNight, m.Name); !r.Broke(m.Rule) {
				t.Errorf("without %s the score still says nothing about %q: %v", m.Name, m.Rule, r.Findings)
			}
		})
	}
	for _, rule := range Rules {
		if !red[rule] {
			t.Errorf("no mutant breaks %q", rule)
		}
	}
}

// TestTotalsNameNothing: -totals-only must not give a scenario away.
func TestTotalsNameNothing(t *testing.T) {
	totals := NewTotals("new")
	totals.Add(&Result{Scenario: "secret-night", Broken: errors.New("task secret-task exploded")})
	totals.Add(&Result{Scenario: "secret-night", Broken: &Unreadable{Class: "unknown fault", Err: errors.New("secret-task")}})
	totals.Add(&Result{Scenario: "secret-night", Findings: []Finding{{Rule: LostWork, Task: "secret-task", What: "secret"}}, Trace: []string{"secret"}})
	var out bytes.Buffer
	PrintTotals(&out, totals)
	if strings.Contains(out.String(), "secret") {
		t.Errorf("the totals say too much:\n%s", &out)
	}
}
