package watcher_test

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/watcher"
)

// TestEvaluateStale covers the groom-on-stale rule: the mint for each cause of
// a stale plan (WL-REQ-1664), and the suppression when a design task is already open,
// mirroring TestEvaluate in doclifecycle_test.go.
func TestEvaluateStale(t *testing.T) {
	want := watcher.Action{
		Rule:     "groom-on-stale",
		TaskKind: "design",
		Title:    "Re-plan: Some plan",
	}
	for cause, why := range map[string]string{
		"amended":        "was amended in",
		"rule_withdrawn": "a rule it covers was withdrawn",
	} {
		t.Run(cause, func(t *testing.T) {
			in := watcher.Input{
				EventID:    61,
				EventType:  watcher.TypeDocStale,
				DocIRI:     "wlid:doc/plan-2026-08-03-x",
				DocRef:     "WL-PLAN-7",
				DocKind:    "plan",
				DocTitle:   "Some plan",
				StaleCause: cause,
			}
			got := watcher.Evaluate(in)
			if len(got) != 1 {
				t.Fatalf("Evaluate() = %+v, want one action", got)
			}
			action := got[0]
			if action.Rule != want.Rule {
				t.Fatalf("Rule = %q, want %q", action.Rule, want.Rule)
			}
			if action.Suppressed {
				t.Fatalf("Suppressed = true, want false")
			}
			if action.TaskKind != want.TaskKind {
				t.Fatalf("TaskKind = %q, want %q", action.TaskKind, want.TaskKind)
			}
			if action.Title != want.Title {
				t.Fatalf("Title = %q, want %q", action.Title, want.Title)
			}
			if !strings.HasPrefix(action.Body, in.DocRef+" ") {
				t.Fatalf("Body = %q, want it to open with doc ref %q", action.Body, in.DocRef)
			}
			if !strings.Contains(action.Body, why) {
				t.Fatalf("Body = %q, want it to say %q", action.Body, why)
			}
			if strings.Contains(action.Body, "wasInformedBy") {
				t.Fatalf("Body = %q carries a prov:wasInformedBy line", action.Body)
			}
			if !strings.Contains(action.Body, "re-evaluate, adjust, or close") {
				t.Fatalf("Body = %q, want it to state the charge", action.Body)
			}
			if !strings.Contains(action.Body, "lode doc withdraw") {
				t.Fatalf("Body = %q, want it to name the close verb", action.Body)
			}
		})
	}

	t.Run("open design task suppressed with note", func(t *testing.T) {
		got := watcher.Evaluate(watcher.Input{
			EventID:        62,
			EventType:      watcher.TypeDocStale,
			DocIRI:         "wlid:doc/plan-2026-08-03-x",
			DocKind:        "plan",
			DocTitle:       "Some plan",
			OpenDesignTask: "WL-103",
		})
		want := []watcher.Action{{Rule: "groom-on-stale", Suppressed: true, NoteTask: "WL-103"}}
		if len(got) != 1 || got[0] != want[0] {
			t.Fatalf("Evaluate() = %+v, want %+v", got, want)
		}
	})
}
