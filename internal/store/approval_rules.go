package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// DecisionState maps a submitted decision to the approval state it records.
// ok is false for anything but the three defined decisions.
func DecisionState(decision string) (state string, ok bool) {
	switch decision {
	case "approve":
		return "approved", true
	case "request_changes":
		return "changes_requested", true
	case "reject":
		return "rejected", true
	default:
		return "", false
	}
}

// QualifiedForRole reports whether an actor holding groups may resolve an
// approval requiring requiredRole. A nil or empty requirement qualifies
// everyone.
func QualifiedForRole(requiredRole *string, groups []string) bool {
	if requiredRole == nil || *requiredRole == "" {
		return true
	}
	for _, g := range groups {
		if g == *requiredRole {
			return true
		}
	}
	return false
}

// IsSelfApproval reports whether authorLogin and deciderLogin name the same
// GitHub account. GitHub logins are case-insensitive; either side being
// unknown ("") is not self-approval — the check refuses only what it can
// prove (WL-REQ-124's default refusal, not a guess).
func IsSelfApproval(authorLogin, deciderLogin string) bool {
	if authorLogin == "" || deciderLogin == "" {
		return false
	}
	return strings.EqualFold(authorLogin, deciderLogin)
}

// DecisionFacts are the facts CheckDecision reads about one approval and the
// actor who would decide it; Store.ApprovalDecisionFacts loads them.
type DecisionFacts struct {
	// Author and Decider name the entity's author and the deciding actor in
	// the same namespace: GitHub logins for a pull request, actor ids for
	// every other kind. Either is "" when unknown.
	Author, Decider string
	// Plan is true for a plan document, which its author may approve: plans
	// are often written by an agent under the author's credentials
	// (WL-REQ-104).
	Plan bool
	// FlowSelfReview is true when the project's stamped flow lets an author
	// decide their own entity of this kind (WL-REQ-1606).
	FlowSelfReview bool
	// HoldsLease is true when the actor holds a live lease on the task of the
	// pull request under review (WL-RULE-1321).
	HoldsLease bool
	// PriorApprover is true when the actor approved this entity in an
	// ordinary review. Impact rows prove nothing (WL-REQ-124).
	PriorApprover bool
	// governed holds the editorial path's own rules on the row: nil unless it
	// signs off an idea's dossier or a deliverable a flow governs.
	governed governedRules
}

// SelfReviewable reports whether the decider is the entity's author and the
// project's flow leaves the decision to them.
func (f DecisionFacts) SelfReviewable() bool {
	return f.FlowSelfReview && IsSelfApproval(f.Author, f.Decider)
}

// CheckDecision applies the rules on who may decide an approval, in order:
// the row is open (ErrApprovalResolved); it names a subject_revision
// (ErrNoRevision); the editorial path lets this person decide it now
// (governedRules); the decider holds the group required_role names
// (ErrNotQualified); an impact review goes to someone who approved the entity
// before (ErrNotPriorApprover); and nobody decides what they wrote
// (ErrSelfApproval). That last has three exceptions: a plan, a kind the
// project's flow leaves to its author, and a pull request a person's agent
// opened under their account, decided from a human session while they hold no
// lease on its task (WL-RULE-1321).
//
// selfReview is true when the decision is one of the last two exceptions and
// so must be recorded as a self-review. The queue and the approval page ask
// this same function whether to offer the decision, so what they offer and
// what DecideApproval accepts cannot differ.
func CheckDecision(a *Approval, f DecisionFacts, groups []string, humanSession bool) (selfReview bool, err error) {
	switch {
	case a.State != "awaiting" && a.State != "changes_requested":
		return false, ErrApprovalResolved
	case a.SubjectRevision == "":
		return false, ErrNoRevision
	}
	if f.governed != nil {
		if err := f.governed.mayDecide(a, f.Decider, groups, humanSession); err != nil {
			return false, err
		}
	}
	switch {
	case !QualifiedForRole(a.RequiredRole, groups):
		return false, ErrNotQualified
	case a.ReviewKind == "impact":
		// The decider is deciding their own past decision by design, so
		// authorship does not matter.
		if !f.PriorApprover {
			return false, ErrNotPriorApprover
		}
		return false, nil
	case !IsSelfApproval(f.Author, f.Decider), f.Plan:
		return false, nil
	case f.FlowSelfReview, humanSession && a.EntityKind == "pr" && !f.HoldsLease:
		return true, nil
	default:
		return false, ErrSelfApproval
	}
}

// CheckImpactNote is CheckDecision for the note on an impact review: the
// review is open, and the project of a deliverable a flow governs is too.
func CheckImpactNote(a *Approval, f DecisionFacts) error {
	if a.State != "awaiting" && a.State != "changes_requested" {
		return ErrApprovalResolved
	}
	if v, ok := f.governed.(*versionRules); ok && v.closed {
		return errClosedProject
	}
	return nil
}

// FlowEntityKinds are the entity kinds a review flow may demand a decision on
// (WL-REQ-124): a subset of model.ApprovalEntityKinds, same spelling. 'pr' is
// absent on purpose: PR approval rows come from the GitHub ingest, not from
// a flow.
var FlowEntityKinds = []string{"doc", "deliverable", "task"}

// ValidateFlow reports what makes a flow unusable. Pure, so the loader can
// refuse a bad configuration file at boot and the rule engine can reuse it.
func ValidateFlow(f model.ApprovalFlow) error {
	if f.Name == "" {
		return errors.New("flow has no name")
	}
	if f.Rev == "" {
		return fmt.Errorf("flow %q has no rev", f.Name)
	}
	seen := make(map[string]bool, len(f.Requirements))
	for _, r := range f.Requirements {
		switch {
		case r.Lane == "":
			return fmt.Errorf("flow %q: a requirement has no lane", f.Name)
		case seen[r.Lane]:
			return fmt.Errorf("flow %q: lane %q is declared twice", f.Name, r.Lane)
		case !slices.Contains(FlowEntityKinds, r.EntityKind):
			return fmt.Errorf("flow %q lane %q: entity_kind %q is not one of %v",
				f.Name, r.Lane, r.EntityKind, FlowEntityKinds)
		case r.Role == "":
			return fmt.Errorf("flow %q lane %q: no role", f.Name, r.Lane)
		case r.Revision != "" && r.Revision != revisionIsCommit:
			return fmt.Errorf("flow %q lane %q: revision %q is not %q or empty",
				f.Name, r.Lane, r.Revision, revisionIsCommit)
		}
		seen[r.Lane] = true
	}
	for _, k := range f.SelfReview {
		if !slices.Contains(FlowEntityKinds, k) {
			return fmt.Errorf("flow %q: self_review kind %q is not one of %v",
				f.Name, k, FlowEntityKinds)
		}
	}
	return validateFlowMilestones(f)
}

// validateFlowMilestones checks what a promoted project starts with: each
// deliverable is named once, whatever its case, its stage is one a project
// can be in, and what it is built on exists and never leads back to it. A
// deliverable that broke either of those could never accept a version.
func validateFlowMilestones(f model.ApprovalFlow) error {
	builtOn := map[string][]string{}
	for _, m := range f.Milestones {
		if strings.TrimSpace(m.Title) == "" {
			return fmt.Errorf("flow %q: a milestone has no title", f.Name)
		}
		for _, d := range m.Deliverables {
			key := strings.ToLower(d.Name)
			_, twice := builtOn[key]
			switch {
			case strings.TrimSpace(d.Name) == "":
				return fmt.Errorf("flow %q milestone %q: a deliverable has no name", f.Name, m.Title)
			case twice:
				return fmt.Errorf("flow %q: deliverable %q is declared twice", f.Name, d.Name)
			case !slices.Contains(model.Stages, d.Stage):
				return fmt.Errorf("flow %q deliverable %q: stage %q is not one of %v", f.Name, d.Name, d.Stage, model.Stages)
			}
			builtOn[key] = d.BuiltOn
		}
	}
	const visiting, done = 1, 2
	state := map[string]int{}
	var visit func(name string) error
	visit = func(name string) error {
		key := strings.ToLower(name)
		switch state[key] {
		case visiting:
			return fmt.Errorf("flow %q: deliverable %q is built on itself, directly or through another", f.Name, name)
		case done:
			return nil
		}
		state[key] = visiting
		for _, up := range builtOn[key] {
			if _, ok := builtOn[strings.ToLower(up)]; !ok {
				return fmt.Errorf("flow %q deliverable %q: built_on names %q, which the flow does not declare", f.Name, name, up)
			}
			if err := visit(up); err != nil {
				return err
			}
		}
		state[key] = done
		return nil
	}
	for _, m := range f.Milestones {
		for _, d := range m.Deliverables {
			if err := visit(d.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// MatchFlow picks the flow that governs a project with these labels: every
// pair in a flow's match must be present in labels. Among matches the most
// specific (largest match set) wins; ties break on name. A flow with an
// empty match never auto-matches — it is only ever applied by name. Nil
// when nothing matches.
func MatchFlow(flows []model.ApprovalFlow, labels map[string]string) *model.ApprovalFlow {
	var best *model.ApprovalFlow
	for i, f := range flows {
		if len(f.Match) == 0 || !matchesLabels(f.Match, labels) {
			continue
		}
		if best == nil || len(f.Match) > len(best.Match) ||
			(len(f.Match) == len(best.Match) && f.Name < best.Name) {
			best = &flows[i]
		}
	}
	return best
}

// matchesLabels reports whether every pair in match is present in labels.
func matchesLabels(match, labels map[string]string) bool {
	for k, v := range match {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// RevisionOutcome is what designating a new revision does to an entity's
// approval history (WL-REQ-124).
type RevisionOutcome int

const (
	// RevisionNoop: a row already binds this revision, or nothing was ever
	// required — a push never conjures a requirement.
	RevisionNoop RevisionOutcome = iota
	// RevisionRebind: the open review row moves to the new revision. The
	// requirement was never decided; the decision must bind what the
	// reviewer will see.
	RevisionRebind
	// RevisionCandidate: only decided history exists. A new awaiting row is
	// the visibly unreviewed candidate; the decided rows keep their exact
	// revisions.
	RevisionCandidate
)

// OnNewRevision decides the outcome. open is the entity's open review-kind
// row (nil when none); hasDecided reports whether any decided review-kind
// row exists; boundAlready reports whether any review-kind row (open or
// decided) already carries exactly the new revision.
func OnNewRevision(open *Approval, hasDecided, boundAlready bool) RevisionOutcome {
	switch {
	case boundAlready:
		return RevisionNoop
	case open != nil:
		return RevisionRebind
	case hasDecided:
		return RevisionCandidate
	default:
		return RevisionNoop
	}
}

// ImpactEffect maps a decision state recorded on an impact row to its side
// effect on the dependent's review row.
type ImpactEffect int

const (
	ImpactConfirm ImpactEffect = iota // approved: the prior decision holds
	ImpactReopen                      // changes_requested | rejected: reopen
)

// ImpactDecisionEffect maps a decision state recorded on an impact row to
// its effect. Anything but 'approved' reopens — a fail-safe default rather
// than treating an unrecognized state as confirmation.
func ImpactDecisionEffect(state string) ImpactEffect {
	if state == "approved" {
		return ImpactConfirm
	}
	return ImpactReopen
}

// RequirementsForEntity returns the lanes a flow demands of one entity:
// requirements whose EntityKind matches and whose Target is empty or
// equals name case-insensitively. Deterministic lane order.
func RequirementsForEntity(f model.ApprovalFlow, entityKind, name string) []model.ApprovalRequirement {
	var out []model.ApprovalRequirement
	for _, r := range f.Requirements {
		if r.EntityKind != entityKind {
			continue
		}
		if r.Target == "" || strings.EqualFold(r.Target, name) {
			out = append(out, r)
		}
	}
	return out
}
