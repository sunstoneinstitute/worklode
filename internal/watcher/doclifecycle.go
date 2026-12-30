// Package watcher implements the doc-lifecycle rules of WL-REQ-109:
// given one domain event, Evaluate returns the actions it implies. It has
// no store handle and no HTTP (WL-REQ-109) — the executor that fetches the
// guard facts (open review/design tasks) and performs the mint lives in
// internal/api. Keeping the rules a pure function makes them table-testable
// without Postgres, and keeps the loop that drives them testable without
// the rules.
package watcher

import (
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// TypeDocPatched is events.type of an in-place amendment (WL-REQ-171). Unlike
// the two wl: curies above it, it is a dotted backbone type with no ns/
// mirror, so it is declared here — beside the rule that consumes it and the
// handler in internal/api that writes it, which imports this name rather
// than repeating the literal.
const TypeDocPatched = "doc.patched"

// Dotted backbone types that only settle reviews (WL-REQ-1929), written by
// internal/store and internal/api.
const (
	TypeRuleAccepted    = "rule.accepted"
	TypeApprovalDecided = "approval.decided"
)

// SettlesReviews reports whether an event of this type can settle what an open
// review task asks for, so the executor should fill Input.SettledReviews.
func SettlesReviews(eventType string) bool {
	switch eventType {
	case eventbus.TypeDocumentAccepted, TypeRuleAccepted, TypeApprovalDecided, eventbus.TypeReviewClosed:
		return true
	}
	return false
}

// Rule labels Evaluate emits — also the "rule" metric label (WL-REQ-111).
const (
	ruleReviewOnSubmit   = "review-on-submit"
	rulePlanOnAccept     = "plan-on-accept"
	ruleReviewOnPatch    = "review-on-patch"
	ruleApprovalOnSubmit = "approval-on-submit"
	ruleCompleteOnSettle = "complete-review-on-settle"
)

// Input is everything the rules of WL-REQ-109 may consult. The
// executor fills it; Evaluate never touches the store, so the rules are a
// pure function (WL-REQ-109).
type Input struct {
	EventID   int64
	EventType string // events.type: a wl: curie or a vendor dotted type
	DocID     int64
	DocIRI    string
	DocKind   string // spec | adr | plan
	DocTitle  string
	DocRef    string // the citable id ("WL-SPEC-25"); every minted title and body names the document by it, so the cockpit links it
	Version   int    // document version the event concerns; the review task body names it
	Project   string
	// Open task of the relevant kind already referencing the doc, or for a
	// workflow change already reviewing one of the project; "" = none.
	OpenReviewTask string
	OpenDesignTask string
	// OpenApprovalBound says an open approvals row already binds this
	// document at Version — approval-on-submit's guard, filled by the
	// executor the way OpenReviewTask is.
	OpenApprovalBound bool
	// Classification and ChangedAnchors describe a doc.patched event: the
	// caller's judgment ("substantive" | "non-substantive") and the
	// anchors the amendment moved. Empty for every other event type.
	Classification string
	ChangedAnchors []string
	// StaleCause is a doc.stale event's payload cause: "amended" when a
	// covered section or rule changed under the plan (WL-REQ-171,
	// WL-REQ-1679), "rule_withdrawn" when a covered rule was withdrawn
	// (WL-REQ-1664). One rule mints for both; only the body's first sentence
	// differs.
	StaleCause string
	// SettledReviews are the open review tasks whose subjects are all settled
	// (WL-REQ-1929).
	SettledReviews []string
	// WorkflowChange and Actor describe a project.workflows_set event: what the
	// write changed and who made it (WL-REQ-1617). Empty for every other event.
	WorkflowChange workflow.Diff
	Actor          string
	// OpenReviewChange is the event of the workflow change OpenReviewTask was
	// minted for.
	OpenReviewChange int64
}

// Action is one consequence for the executor to perform.
type Action struct {
	Rule       string // the rule name, which is also the metric label
	Suppressed bool   // guard hit: perform no mint
	NoteTask   string // when suppressed on accept: note the absorbed event here
	Note       string // what the note says to a reader of the timeline, if anything
	// MintApproval discriminates the one consequence that is not a task
	// mint: materialize the document's awaiting approvals row (WL-REQ-344).
	// The mint parameters below stay empty on such an action.
	MintApproval bool
	// CompleteTask names the settled review task to complete (WL-REQ-1929);
	// the mint parameters stay empty on such an action.
	CompleteTask string
	// Mint parameters (Suppressed == false && !MintApproval && CompleteTask == ""):
	TaskKind string // "review" | "design"
	Title    string
	Body     string
}

// Evaluate applies the hardcoded rules of WL-REQ-109. Rules must never
// emit an event this subscriber consumes (no cascades — a rule, reviewed
// here, not a mechanism).
func Evaluate(in Input) []Action {
	actions := evaluateDoc(in)
	if SettlesReviews(in.EventType) {
		for _, id := range in.SettledReviews {
			actions = append(actions, Action{Rule: ruleCompleteOnSettle, CompleteTask: id})
		}
	}
	return actions
}

// evaluateDoc applies the rules about the event's own document.
func evaluateDoc(in Input) []Action {
	switch in.EventType {
	case eventbus.TypeDocumentSubmitted:
		return evaluateSubmitted(in)
	case eventbus.TypeDocumentAccepted:
		return evaluateAccepted(in)
	case TypeDocPatched:
		return evaluatePatched(in)
	case TypeDocStale:
		return evaluateStale(in)
	case store.TypeProjectWorkflowsSet:
		return evaluateWorkflowsSet(in)
	default:
		// Vendor dotted types (push, …) and any wl: curie this subscriber
		// does not know about fall through here. doc.patched and doc.stale
		// are the dotted backbone types the rules above act on.
		return nil
	}
}

// evaluateSubmitted fires two rules on one submission: the review task
// somebody works (WL-REQ-109), and the approvals row that records the decision the
// document is owed (WL-REQ-344). They have separate guards, so one being
// suppressed says nothing about the other.
//
// Neither suppression carries a NoteTask: the event log's own (source,
// external_id) dedup usually absorbs a same-version resubmit before either
// guard runs, so there is rarely a second event to note anywhere (WL-REQ-109).
func evaluateSubmitted(in Input) []Action {
	review := Action{Rule: ruleReviewOnSubmit, Suppressed: true}
	if in.OpenReviewTask == "" {
		review = Action{
			Rule:     ruleReviewOnSubmit,
			TaskKind: "review",
			Title:    "Review: " + in.DocTitle,
			Body:     reviewBody(in),
		}
	}
	approval := Action{Rule: ruleApprovalOnSubmit, MintApproval: true}
	if in.OpenApprovalBound {
		approval = Action{Rule: ruleApprovalOnSubmit, Suppressed: true}
	}
	return []Action{review, approval}
}

func evaluateAccepted(in Input) []Action {
	if in.DocKind != "spec" {
		// WL-REQ-174: an accepted plan mints its own task set in the
		// accepting transaction — nothing above it. The rule is
		// explicitly scoped "where the document is a spec", so ADR
		// acceptance mints nothing either.
		return nil
	}
	if in.OpenDesignTask != "" {
		return []Action{{Rule: rulePlanOnAccept, Suppressed: true, NoteTask: in.OpenDesignTask}}
	}
	return []Action{{
		Rule:     rulePlanOnAccept,
		TaskKind: "design",
		Title:    PlanningTitle(in.DocTitle),
		Body:     PlanningBody(in.DocRef, in.Version),
	}}
}

// evaluatePatched is the re-review: a substantive in-place amendment left
// approved text modified since, so the approvers owe a decision on it. A
// non-substantive patch has nothing to re-review — the note is the whole
// record of it — so the rule does not apply and, like a plan's acceptance,
// counts as no action rather than as a suppression.
func evaluatePatched(in Input) []Action {
	if in.Classification != "substantive" {
		return nil
	}
	if in.OpenReviewTask != "" {
		// The open review task already asks for a decision on this
		// document; a second patch under it is more of the same work.
		return []Action{{Rule: ruleReviewOnPatch, Suppressed: true}}
	}
	return []Action{{
		Rule:     ruleReviewOnPatch,
		TaskKind: "review",
		Title:    "Re-review patched sections of " + in.DocRef + ": " + strings.Join(in.ChangedAnchors, ", "),
		Body:     patchBody(in),
	}}
}

func reviewBody(in Input) string {
	return fmt.Sprintf(`Review %s (%s, version %d).

Closing this task is the review outcome. Accepting the document is a
separate, deliberate act — %s — which this task does not perform.`,
		in.DocRef, in.DocIRI, in.Version, "`lode doc accept`")
}

// PlanningTitle is the title of the planning task WL-REQ-109 mints when a
// spec is accepted. It is exported because the Progress page mints the same
// task from a button (WL-REQ-1337): one open planning task per spec, whichever
// act asked for it, so the title has to come from one place.
func PlanningTitle(docTitle string) string {
	return "Plan: decompose " + docTitle + " into plans"
}

// PlanningBody is that task's body. The event the mint is informed by is a
// relation on the task (TaskInput.InformedBy), not a line here.
func PlanningBody(docRef string, version int) string {
	return fmt.Sprintf(`%s (version %d) was accepted.

Decide how to decompose this spec into plans, and write them.

Claim this task (%s) before writing anything, so this session's
tokens bill to it instead of going unattributed (WL-REQ-1593).`,
		docRef, version, "`lode task claim <this task's id>`")
}

func patchBody(in Input) string {
	sections := "no anchored section"
	if len(in.ChangedAnchors) > 0 {
		sections = strings.Join(in.ChangedAnchors, ", ")
	}
	return fmt.Sprintf(`%s (%s, version %d) was amended in place: %s.

The document stays accepted — only the patched sections are approved text
that has changed since (WL-REQ-170). Review them, and decide each approval
lane the patch reopened.

The marks clear when the last reopened lane is approved; nothing here
accepts the document again.`,
		in.DocRef, in.DocIRI, in.Version, sections)
}
