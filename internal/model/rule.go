package model

import "time"

// Rule is a design rule (WL-SPEC-77): the lowest heading unit of a spec or ADR, with its own
// identity, status and version history. Heading and Body are the current
// version's text.
type Rule struct {
	ID         int64  `json:"id"`
	Project    string `json:"project"`
	ProjectKey string `json:"project_key"`
	// Ref is the citable id with its kind's infix: "WL-REQ-12" for a
	// requirement or a catalogue, "WL-US-12" for a user story, "WL-RULE-12"
	// otherwise (WL-REQ-1642).
	Ref    string `json:"ref"`
	Number int64  `json:"number"`
	// Kind is requirement, catalogue, invariant, definition, principle or
	// userstory (WL-REQ-1642). informative is retired and reads as a principle.
	Kind    string `json:"kind"`
	Status  string `json:"status"` // draft | accepted | superseded | withdrawn
	Version int    `json:"version"`
	// Change is how Version was made: edit, or normalize for a rewrite of
	// inline references only (WL-REQ-1855).
	Change  string   `json:"change,omitempty"`
	Heading Markdown `json:"heading"`
	Body    Markdown `json:"body"`
	// ConceptIRI is the ns/concept.ttl concept a definition defines, empty
	// when it names none (WL-REQ-1368).
	ConceptIRI string `json:"concept_iri"`
	// ArrangedIn lists the documents whose current arrangement holds this
	// rule, and at which version, position and depth.
	ArrangedIn []RuleArrangement `json:"arranged_in"`
	// CoveredBy lists the plans covering this rule, directly or through a
	// rule it supersedes (WL-REQ-165). GetRule fills it; a list leaves it
	// empty.
	CoveredBy []RulePlan `json:"covered_by"`
	// GovernedTasks are the tasks this rule governs (S2), newest link first.
	GovernedTasks []RuleTask `json:"governed_tasks"`
	// Edges are every typed edge in or out of this rule (S12, S26).
	Edges []RuleEdge `json:"edges"`
	// Owner is an actor id, empty when unowned; Tags are free labels (S15).
	Owner     string    `json:"owner"`
	Tags      []string  `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RuleDetail is the wire form of GET /api/v1/rules/{id}: the rule plus the
// inline references it makes and receives, of every node kind (WL-REQ-1852).
type RuleDetail struct {
	Rule
	InlineRefs
	BlocksBody
	// FieldAccess names the fields the caller may not change (WL-REQ-1890).
	FieldAccess FieldAccess `json:"field_access,omitempty"`
	// Accept is whether the caller may accept the rule's draft, nil when its
	// newest version is no draft.
	Accept *RuleAccept `json:"accept,omitempty"`
	// LastAcceptedVersion is the newest version that was accepted, left out
	// when none was (WL-REQ-1910).
	LastAcceptedVersion int `json:"last_accepted_version,omitempty"`
}

// RuleVersionDetail is the wire form of GET /api/v1/rules/{id}/versions/{n}:
// the rule as it stood at that version, with its body as blocks on
// ?as=blocks (WL-REQ-1911).
type RuleVersionDetail struct {
	Rule
	BlocksBody
	// Accepted is whether this version was accepted (WL-REQ-1909).
	Accepted bool `json:"accepted"`
	// AcceptedUnrecorded is RuleVersion's.
	AcceptedUnrecorded bool `json:"accepted_unrecorded,omitempty"`
}

// RuleAccept is whether one caller may accept a draft rule (WL-REQ-1296), so
// a page draws the act without knowing the rule for it.
type RuleAccept struct {
	Allowed bool `json:"allowed"`
	// Reason says why not, empty when Allowed.
	Reason string `json:"reason,omitempty"`
	// Substantive is whether the draft may also be accepted as substantive
	// (WL-REQ-171). A first version changes nothing, so it may not.
	Substantive bool `json:"substantive"`
	// SHA256 is the hash of the draft's heading and body, which the accept sends
	// back (AcceptRuleInput).
	SHA256 string `json:"sha256"`
}

// RuleArrangement is one document's placement of a rule.
type RuleArrangement struct {
	Doc         int64  `json:"doc"`
	DocRef      string `json:"doc_ref"` // "WL-SPEC-75"
	Anchor      string `json:"anchor"`
	Position    int    `json:"position"`
	Depth       int    `json:"depth"`
	RuleVersion int    `json:"rule_version"`
}

// RulePlan is one plan covering a rule.
type RulePlan struct {
	Doc    int64  `json:"doc"`
	DocRef string `json:"doc_ref"` // "WL-PLAN-7"
	Status string `json:"status"`
}

// RuleVersion is one entry of a rule's version history.
type RuleVersion struct {
	Version   int       `json:"version"`
	Heading   string    `json:"heading"`
	CreatedAt time.Time `json:"created_at"`
	// Accepted is whether the version was accepted (WL-REQ-1909).
	Accepted bool `json:"accepted"`
	// AcceptedUnrecorded is set when Accepted is false only because nothing
	// stored says whether the version was accepted. Only old versions of
	// withdrawn and superseded rules have it.
	AcceptedUnrecorded bool `json:"accepted_unrecorded,omitempty"`
	// Authors are the actors who wrote the version while it was a draft, in the
	// order they first did (WL-REQ-1924).
	Authors []string `json:"authors,omitempty"`
}

// RuleTask is one task a rule governs, as the rule detail lists it.
type RuleTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	State       string `json:"state"`
	Source      string `json:"source"`       // plan | manual
	RuleVersion int    `json:"rule_version"` // version current when the link was made
}

// EditRuleInput is the body of PUT /api/v1/rules/{id}: the rule's new
// heading and body. Both replace what is stored: a draft version is
// rewritten in place, an accepted one gets the next version as a draft
// (WL-REQ-1298).
type EditRuleInput struct {
	Heading Markdown `json:"heading"`
	Body    Markdown `json:"body"`
	// Blocks is the body as editor blocks, in place of Body (WL-REQ-1867).
	Blocks []EditorBlock `json:"blocks,omitempty"`
	// IfBodySHA256 and LockSession are the body editor's save checks
	// (WL-REQ-1868): the body_sha256 it loaded and its lock session. Empty
	// skips each check.
	IfBodySHA256 string `json:"if_body_sha256,omitempty"`
	LockSession  string `json:"lock_session,omitempty"`
}

// AcceptRuleInput is the optional body of POST /api/v1/rules/{id}/accept.
// Substantive is the author's judgment that the version is substantive
// (WL-REQ-171), which applies the gates when no mechanical check does.
//
// Version and SHA256 are the draft the caller read, as RuleAccept gives it. The
// accept is refused with a 409 when the rule's newest text is no longer that
// draft. A field left out is not checked.
type AcceptRuleInput struct {
	Substantive bool   `json:"substantive,omitempty"`
	Version     int    `json:"version,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// RuleMetaInput is the body of PATCH /api/v1/rules/{id} (S15). A nil
// field leaves the column alone; a present field replaces it, so an empty
// Owner clears the owner and an empty Tags clears the tags.
type RuleMetaInput struct {
	Owner *string   `json:"owner,omitempty"`
	Tags  *[]string `json:"tags,omitempty"`
	Kind  *string   `json:"kind,omitempty"` // requirement | catalogue | invariant | definition | principle | userstory
	// Concept is a definition's concept IRI from ns/concept.ttl; "" clears it.
	Concept *string `json:"concept,omitempty"`
}

// SupersedeEntry is one line of a refactor map (S24, R7): an old rule and
// the rules that continue it. Each ref is "WL-RULE-12" or a section ref,
// "WL-REQ-79". An empty New withdraws the old rule with no successor.
type SupersedeEntry struct {
	Old string   `json:"old"`
	New []string `json:"new"`
}

// SupersedeInput is the body of the refactor request: the map, applied in one
// transaction, or resolved and rolled back when DryRun is set (R6).
type SupersedeInput struct {
	Entries []SupersedeEntry `json:"entries"`
	DryRun  bool             `json:"dry_run,omitempty"`
}

// SupersedeResolved is one map line with every ref resolved to its rule
// ref ("WL-RULE-12").
type SupersedeResolved struct {
	Old string   `json:"old"`
	New []string `json:"new"`
}

// SupersedeResult says what a refactor changed, or would change on a dry
// run: rules withdrawn, supersedes edges written, tasks told through a
// task.governance_superseded event, and plans marked stale. A re-run of a
// map that already applied reports zero for each.
type SupersedeResult struct {
	Entries    []SupersedeResolved `json:"entries"`
	Withdrawn  int                 `json:"withdrawn"`
	Edges      int                 `json:"edges"`
	Tasks      int                 `json:"tasks"`
	StalePlans int                 `json:"stale_plans"`
	DryRun     bool                `json:"dry_run,omitempty"`
}

// RuleListParams is the query string of GET /api/v1/rules. Doc is any
// document ref (WL-SPEC-73, a slug, an id); when set, the response is that
// document's arrangement in order instead of every rule by number.
type RuleListParams struct {
	Project string `query:"project,omitempty"`
	Status  string `query:"status,omitempty"` // draft | accepted | superseded | withdrawn | all
	Doc     string `query:"doc,omitempty"`
	// HideTerminal hides withdrawn and superseded rules (WL-REQ-1639) when
	// Status is empty. Surfaces that list rules for a reader set it; callers
	// that resolve refs need every rule.
	HideTerminal bool `query:"hide_terminal,omitempty"`
}

// RuleClosure is GET /api/v1/rules/{id}/closure: a rule and every rule
// reachable from it over refines and specDependsOn, in breadth-first order
// (WL-REQ-1367). Members[0] is the rule itself. Words is the sum of the
// members' body word counts.
type RuleClosure struct {
	Rule    string              `json:"rule"`
	Members []RuleClosureMember `json:"members"`
	Words   int                 `json:"words"`
}

// RuleClosureMember is one rule in a closure. Edge and From name the edge
// it was first reached by ("specDependsOn" from "WL-REQ-12"); both are empty on the
// rule the closure was read for.
type RuleClosureMember struct {
	Ref     string `json:"ref"`
	Kind    string `json:"kind"`
	Heading string `json:"heading"`
	Words   int    `json:"words"`
	Edge    string `json:"edge,omitempty"` // refines | specDependsOn | needs (legacy)
	From    string `json:"from,omitempty"`
}

// RuleReferrer is one edge pointing at a rule (WL-REQ-1974); a referrer that
// points at it in several ways has one entry per edge. Title is the heading
// for a rule, Status the state for a task.
//
// Edge is the document's arranges, covers, defers or requires, the rule edge's
// type, the task's governedBy or about, or references for the rule's ref in
// the referrer's text. A task with a covers edge is claimed and unfinished
// work of an accepted plan that covers the rule.
type RuleReferrer struct {
	Kind   string `json:"kind"` // doc | rule | task
	Ref    string `json:"ref"`
	Edge   string `json:"edge"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Substantive marks an entry that makes a new version of the rule
	// substantive (WL-REQ-1665).
	Substantive bool `json:"substantive"`
}

// RuleReferrersResponse is the body of GET /api/v1/rules/{id}/referrers.
// Referrers is never nil.
type RuleReferrersResponse struct {
	Referrers []RuleReferrer `json:"referrers"`
}

// RuleLint is GET /api/v1/projects/{id}/rules/lint: a project's corpus
// measured against the targets of WL-REQ-1367. Rules counts the project's
// draft and accepted rules; the closure spreads are over those rules.
type RuleLint struct {
	Project      string            `json:"project"`
	Rules        int               `json:"rules"`
	Specs        []RuleLintSpec    `json:"specs"`
	ClosureRules RuleLintSpread    `json:"closure_rules"`
	ClosureWords RuleLintSpread    `json:"closure_words"`
	Findings     []RuleLintFinding `json:"findings"`
}

// RuleLintSpec is one live spec and the number of rules it arranges.
type RuleLintSpec struct {
	Spec  string `json:"spec"`
	Rules int    `json:"rules"`
}

// RuleLintSpread is the median and 90th percentile (nearest rank) of a
// closure measure.
type RuleLintSpread struct {
	Median int `json:"median"`
	P90    int `json:"p90"`
}

// RuleLintFinding is one line of the report, naming its rule. Check is
// one-context-edge or converted-heading (reports, not verdicts),
// unresolved-term (a mark, [[<term>]], that resolves to no live definition),
// conflict, positional-reference or unresolved-ref (a rule ref in the rule's
// text that names no rule). A converted-heading finding names a rule the
// WL-REQ-1301 migration deleted.
type RuleLintFinding struct {
	Rule   string `json:"rule"`
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

// AddRuleInput is the body of POST /api/v1/rules: a standalone rule,
// arranged in no document, created at draft version 1 and owned by the
// caller (WL-REQ-1296). Kind is one of the five rule kinds and
// defaults to requirement.
type AddRuleInput struct {
	Project string   `json:"project"`
	Heading Markdown `json:"heading"`
	Body    Markdown `json:"body"`
	Tags    []string `json:"tags,omitempty"`
	Kind    string   `json:"kind,omitempty"`
}

// ArrangeRuleInput is the body of POST /api/v1/docs/{id}/rules: place an
// existing rule in a spec (WL-REQ-1297). After and Under each name a
// rule ref or a section anchor of the spec, at most one of them; with
// neither the rule goes last. Its number and anchor are derived from where
// it lands (WL-REQ-165).
type ArrangeRuleInput struct {
	Rule  string `json:"rule"`
	After string `json:"after,omitempty"`
	Under string `json:"under,omitempty"`
}
