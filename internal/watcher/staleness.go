package watcher

import "fmt"

// TypeDocStale is events.type of a plan going stale (WL-REQ-1664), written by
// store.MarkPlansStale. Like TypeDocPatched, it is a dotted backbone type with
// no ns/ mirror.
const TypeDocStale = "doc.stale"

// ruleGroomOnStale is the "rule" metric label for the re-planning mint (WL-REQ-109).
const ruleGroomOnStale = "groom-on-stale"

// evaluateStale is the re-planning mint: a plan whose covered rule changed or
// was withdrawn owes a decision, unless one is already pending. Only plans go
// stale (WL-REQ-170).
func evaluateStale(in Input) []Action {
	if in.OpenDesignTask != "" {
		return []Action{{Rule: ruleGroomOnStale, Suppressed: true, NoteTask: in.OpenDesignTask}}
	}
	return []Action{{
		Rule:     ruleGroomOnStale,
		TaskKind: "design",
		Title:    "Re-plan: " + in.DocTitle,
		Body:     replanBody(in),
	}}
}

func replanBody(in Input) string {
	why := "a rule it covers was withdrawn\n(WL-REQ-1664)"
	if in.StaleCause == "amended" {
		why = "a spec section it covers was amended in\nplace (WL-REQ-1664)"
	}
	return fmt.Sprintf(`%s has gone stale: %s. The charge is to
"re-evaluate, adjust, or close" it.

Closing it is %s; do that once you have decided the document no longer earns
its place, not before.`,
		in.DocRef, why, "`lode doc withdraw`")
}
