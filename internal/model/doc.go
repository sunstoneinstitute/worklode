package model

import (
	"strconv"
	"strings"
	"time"
)

// Doc is a backbone design document (WL-REQ-164): a spec, an ADR, or a plan.
// Number is the project's per-kind ordinal, auto-assigned unless the caller
// reserved one explicitly (WL-REQ-118); Issued is the frontmatter's ISO date of
// first publication (dct:issued, WL-REQ-168) and is "" when unset, the body
// being the authority for it as for Title; Owner defaults to the creator
// and is what the accept gate checks.
type Doc struct {
	ID      int64  `json:"id"`
	Project string `json:"project"`
	// ProjectKey is the project's key ("WL"), the first segment of the
	// WL-REQ-168 shorthand a reader cites ("WL-SPEC-75"). Project carries the
	// project id ("worklode"), which the shorthand is not built from, so
	// rendering a document's formatted id needs this alongside it. Stamped at
	// the API boundary rather than scanned: it is the project's fact, not the
	// document's, and joining it into every doc query would put it in two
	// GROUP BY clauses to serve one column. Empty on a store-side value.
	ProjectKey string `json:"project_key,omitempty"`
	// Ref is the document's citable id ("WL-SPEC-75", WL-REQ-168), the same
	// <KEY>-<KIND>-<N> shorthand task.ID uses for tasks ("WL-7"). Stamped
	// alongside ProjectKey, from which it is built (FormatRef); empty on a
	// store-side value that never passed through the API boundary.
	Ref string `json:"ref,omitempty"`
	// URL is the document's page (WL-RULE-1306): DocCanonicalURL, or DocPageURL
	// for a tombstone. Stamped with Ref; empty on a store-side value.
	URL    string `json:"url,omitempty"`
	Kind   string `json:"kind"` // spec | plan
	Number int    `json:"number"`
	// FormerADR is the number this spec carried as an ADR before the adr
	// kind was retired, 0 for a document that never was one. It is what keeps
	// a <KEY>-ADR-<n> ref resolving to this spec (WL-REQ-1357).
	FormerADR int      `json:"former_adr,omitempty"`
	Slug      string   `json:"slug"`
	Title     Markdown `json:"title"`
	Body      Markdown `json:"body"` // the stored markdown, with no header (WL-REQ-168)
	Status    string   `json:"status"`
	Version   int      `json:"version"`
	Issued    string   `json:"issued"` // YYYY-MM-DD, "" when unset
	Owner     string   `json:"owner"`
	CreatedBy string   `json:"created_by"`
	// GeneratedByTask is the task that authored this document (WL-REQ-177,
	// projected as prov:wasGeneratedBy), "" when no task did — a cockpit
	// author, an agent outside a claimed worktree, a corpus import. Distinct
	// from CreatedBy, which names the actor rather than the unit of work, and
	// set once at create: revising a document does not change who wrote it.
	GeneratedByTask string    `json:"generated_by_task"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	// Tombstone carries the delete record (WL-REQ-117) and is nil on a live
	// document. See Task.Tombstone.
	Tombstone *Tombstone `json:"tombstone,omitempty"`
	// Reviewers is the durable reviewer set WL-REQ-170 assigns to this
	// document (WL-359) — independent of any one revision, unlike the
	// per-revision approvals RequestDocApproval opens against it. Populated
	// only by GetDoc: a ListDocs row leaves it nil, since joining it onto
	// every row would turn a corpus-wide list into an N+1 query for a field
	// almost nothing there needs.
	Reviewers []string `json:"reviewers,omitempty"`
	// ReviewersAwaiting is the subset of Reviewers who have not yet
	// approved (or requested changes on) this document's current version —
	// WL-REQ-1658's "who still owes a review on this document" as a query.
	// Same GetDoc-only population as Reviewers.
	ReviewersAwaiting []string `json:"reviewers_awaiting,omitempty"`
	// Warnings are advisories about this write, never stored — e.g. a plan
	// body over the soft token budget (S6, S19). Set only by the handler
	// that produced this response; a later read carries none.
	Warnings []string `json:"warnings,omitempty"`
}

// FormatRef builds a document's citable id: <KEY>-<KIND>-<N>, the WL-REQ-168
// shorthand as widened by WL-REQ-118 — "WL-SPEC-75", "WL-ADR-43", "WL-PLAN-7".
// An unknown ProjectKey degrades to the unqualified "SPEC-29" rather than
// guessing one; a document with no Number at all predates WL-REQ-118's backfill
// and renders as its kind.
func (d Doc) FormatRef() string {
	if d.Number == 0 {
		return d.Kind
	}
	ref := strings.ToUpper(d.Kind) + "-" + strconv.Itoa(d.Number)
	if d.ProjectKey == "" {
		return ref
	}
	return d.ProjectKey + "-" + ref
}

// DocSection is one addressable section of a spec or ADR (WL-REQ-165). Plans have
// none. Anchor is the identity and is frozen once Published; LastRevisedIn is
// the document version whose accept last changed the section (WL-REQ-166).
type DocSection struct {
	Anchor        string `json:"anchor"`
	Number        string `json:"number"` // "4.1a", "" for an unnumbered heading
	Heading       string `json:"heading"`
	Depth         int    `json:"depth"`
	Position      int    `json:"position"` // 0-based document order
	LastRevisedIn int    `json:"last_revised_in"`
	Published     bool   `json:"published"`
	// Patched marks a section a substantive in-place amendment changed since
	// the document was last approved as a whole (WL-REQ-171). It survives every
	// later section rebuild until the reviewers settle the document again.
	Patched bool `json:"patched"`
	// Kind is the kind of the rule arranged at the section's anchor
	// (WL-REQ-165), "heading" for a spec heading (WL-REQ-1295), "" when nothing
	// is arranged there.
	Kind string `json:"kind,omitempty"`
	// Rule is the ref of the rule arranged at the anchor ("WL-REQ-12"), ""
	// for a spec heading or nothing arranged.
	Rule string `json:"rule,omitempty"`
	// RuleStatus is the state of the rule version the section shows: a newer
	// draft (Pending) leaves it "accepted".
	RuleStatus string `json:"rule_status,omitempty"`
	// Pending is the rule's newer draft version the section does not show
	// yet, 0 when there is none (WL-REQ-1298).
	Pending int `json:"pending,omitempty"`
}

// DocSectionRow is one section of one document as the cross-corpus listing
// returns it (GET /api/v1/docs/sections): the section, plus enough of its
// document to cite it. It is what `scripts/secindex.py` used to write into
// docs/specs/index.yaml before the file corpus went away (WL-REQ-180).
//
// Ref is stamped at the API boundary from DocKind and DocNumber, the way
// Doc.Ref is, and is "" on a store-side value.
type DocSectionRow struct {
	Doc       int64  `json:"doc"`
	Project   string `json:"project"`
	Ref       string `json:"ref,omitempty"`
	Slug      string `json:"slug"`
	DocKind   string `json:"doc_kind"` // spec | adr
	DocNumber int    `json:"doc_number"`
	DocTitle  string `json:"doc_title"`
	DocSection
}

// DocVersionSummary is one entry in a document's version list: a past or
// current version's identity without its body.
type DocVersionSummary struct {
	Version int    `json:"version"`
	Title   string `json:"title"`
	Issued  string `json:"issued"`
	// CreatedAt is the version's true creation time for a superseded row,
	// but docs.updated_at (drifts on status/supersession/soft-delete) for
	// the current row (WL-346).
	CreatedAt time.Time `json:"created_at"`
	// Change is how the version was made: edit, or normalize for a rewrite
	// of inline references only (WL-REQ-1855).
	Change string `json:"change"`
	// Accepted is whether the version was accepted (WL-REQ-1909).
	Accepted bool `json:"accepted"`
}

// DocVersion is the full content of one document version, current or
// superseded.
type DocVersion struct {
	Doc     int64  `json:"doc"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Issued  string `json:"issued"`
	// CreatedAt: see DocVersionSummary.CreatedAt (WL-346).
	CreatedAt time.Time `json:"created_at"`
	// Edges are the document's outgoing edges and Rules its arrangement, as
	// they stood at this version (WL-REQ-164).
	Edges []DocEdge        `json:"edges"`
	Rules []DocVersionRule `json:"rules"`
	// Accepted is whether the version was accepted (WL-REQ-1909).
	Accepted bool `json:"accepted"`
	// BlocksBody is the body as blocks on ?as=blocks (WL-REQ-1911).
	BlocksBody
}

// DocVersionRule is one entry a document version arranged, in position order:
// a rule, or a spec heading with Heading set and no rule (WL-REQ-1295).
type DocVersionRule struct {
	Position    int    `json:"position"`
	Rule        string `json:"rule,omitempty"` // WL-RULE-<n>
	RuleVersion int    `json:"rule_version,omitempty"`
	Heading     string `json:"heading,omitempty"`
	Depth       int    `json:"depth"`
	Anchor      string `json:"anchor"`
}

// DocRevision is a document's open candidate revision (WL-REQ-170): a copy of
// the accepted body being edited against a stable document identity. At most
// one exists per document, and the accepted version stays authoritative until
// it lands.
type DocRevision struct {
	Doc       int64     `json:"doc"`
	Body      string    `json:"body"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// Edges are the candidate's own outgoing edges, which land with it.
	Edges []DocEdge `json:"edges"`
}

// DocNote is one anchored, non-blocking note on a document section
// (WL-REQ-171): a single body against a frozen anchor, linked to the task and
// the agent session that raised it. It blocks nothing and settles nothing —
// there is no thread and no resolve state, deliberately; a note is a remark
// left where it applies, and the review surface that gates a document is the
// approval set, not this.
//
// Task and Session are the provenance of the remark and are empty when there
// is none: a human at a prompt is in no worktree and no agent session.
type DocNote struct {
	ID        int64     `json:"id"`
	Doc       int64     `json:"doc"`
	Anchor    string    `json:"anchor"`
	Body      Markdown  `json:"body"`
	Task      string    `json:"task,omitempty"`
	Session   string    `json:"session,omitempty"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// AddDocNoteInput is the request body for POST /api/v1/docs/{id}/notes.
// Anchor must name a section the document has: a note that is not anchored is
// not a note, it is noise. Task and Session are filled by the CLI from the
// worktree it stands in, and omitted when it stands in none.
type AddDocNoteInput struct {
	Anchor  string   `json:"anchor"`
	Body    Markdown `json:"body"`
	Task    string   `json:"task,omitempty"`
	Session string   `json:"session,omitempty"`
}

// DocEdge is one typed link between documents (WL-REQ-168), always stated from
// the point of view of the document being read: FromAnchor is the near end,
// ToDoc and ToAnchor the far end — in DocDetail's Edges and EdgesIn alike. An
// anchor is "" when that end of the edge is the whole document rather than one
// of its sections.
//
// One stored row carries both directions, so an edge in EdgesIn is that row
// read backward: near and far ends swap, and Type is the inverse spelling —
// covers/isCoveredBy, implements/isImplementedBy, requires/isRequiredBy,
// wasDerivedFrom/hadDerivation, blocks/blockedBy, defers/isDeferredBy.
//
// ToExternal is outbound-only: it carries a reference this backbone cannot
// resolve, which by definition names no document that could point back. In
// Edges exactly one of ToDoc and ToExternal is set; in EdgesIn ToDoc always
// is and ToExternal is always "".
//
// ToProject, ToSlug, ToKind and ToNumber name the far end for a reader: an
// edge is stored by id, and "document 42" tells a human nothing. Reads resolve
// them alongside the id in the same query (store.ListDocEdges); write paths
// that only state an edge leave them zero, as does an unresolved ToExternal
// edge, which names no row to resolve.
//
// ToProject is what makes the far end addressable rather than merely named: a
// slug is unique only within a project (docs_project_slug), and an edge can
// leave one — resolveDocRef's shorthand form matches on a project key, so
// "wl:025" from another project's document resolves across the boundary.
// Without it a client that links by slug has to assume the far end shares the
// near end's project, which is right until it silently is not.
//
// ToStatus is the far end's document status, resolved in the same query as
// its slug. It is what lets a render flag a reference to a document that has
// gone stale or been withdrawn (WL-REQ-170) without a request per edge; empty
// on an unresolved ToExternal edge, which names no row to read a status from.
//
// ToRule is an outbound covers edge's target rule ("WL-RULE-12"): a covers
// edge runs from a plan to a rule (WL-REQ-169), and ToDoc and ToAnchor
// then name a section arranging that rule. Empty on every other edge and on
// every inbound one.
//
// Owner is a defers edge's owner (WL-REQ-204): the document's ref when it
// resolved to one, the reference verbatim when it did not. Empty on every
// other type.
type DocEdge struct {
	Type       string `json:"type"`
	FromAnchor string `json:"from_anchor"`
	ToDoc      int64  `json:"to_doc"`
	ToAnchor   string `json:"to_anchor"`
	ToExternal string `json:"to_external"`
	ToProject  string `json:"to_project"`
	ToSlug     string `json:"to_slug"`
	ToKind     string `json:"to_kind"`
	ToNumber   int    `json:"to_number"`
	ToStatus   string `json:"to_status"`
	Owner      string `json:"owner,omitempty"`
	ToRule     string `json:"to_rule,omitempty"`
	ToTitle    string `json:"to_title,omitempty"`
	ToKey      string `json:"to_key,omitempty"`     // the far end's project key
	ToDeleted  bool   `json:"to_deleted,omitempty"` // the far document is tombstoned
}

// ToRef is the far end's ref ("WL-SPEC-25"), "" on an unresolved edge.
func (e DocEdge) ToRef() string {
	if e.ToDoc == 0 {
		return ""
	}
	return Doc{ProjectKey: e.ToKey, Kind: e.ToKind, Number: e.ToNumber}.FormatRef()
}

// DocReferrer is one piece of open work pointing at a document section
// (WL-REQ-171) — the fact a patch of that section has to answer to. Kind is
// "doc", "rule" or "task"; Ref is the citable id (a document's ref, a
// rule's WL-RULE-<n>, a task's id); Title is the rule's heading for a rule;
// Rel is the relation doing the pointing: the document's own edge type, the
// rule's amends or supersedes edge onto the section's rule, or, for a task,
// the covers edge its plan holds.
//
// A covering plan appears through its claimed tasks rather than as a
// document of its own: an accepted plan nobody has claimed work from states
// an intention, not open work, and is WL-REQ-171's stale-marking business.
type DocReferrer struct {
	Kind  string `json:"kind"` // doc | rule | task
	Ref   string `json:"ref"`
	Rel   string `json:"rel"`
	Title string `json:"title"`
}

// DocReferrersResponse is the body of GET /api/v1/docs/{id}/referrers.
// Referrers is never nil, so the JSON reads [] for a section nothing points
// at.
type DocReferrersResponse struct {
	Referrers []DocReferrer `json:"referrers"`
}

// CreateDocInput is the request body for POST /api/v1/docs. Number is omitted
// for a plan, which carries no corpus number (WL-REQ-168); Owner defaults to
// the caller, who is then the only actor that can accept the document.
//
// Status is the corpus importer's field: a caller holding doc.import (admin)
// may state draft, accepted or superseded and have it honoured, because
// imported history predates the accept gate it would otherwise pass through.
// Every other caller is refused with a 422 naming the field — a document is
// created as a draft and accepted through POST /api/v1/docs/{id}/accept.
type CreateDocInput struct {
	Project string   `json:"project"`
	Kind    string   `json:"kind"` // spec | adr | plan
	Number  int      `json:"number,omitempty"`
	Slug    string   `json:"slug"`
	Body    Markdown `json:"body"`
	Owner   string   `json:"owner,omitempty"`
	Status  string   `json:"status,omitempty"`
	// GeneratedByTask names the task authoring the document (WL-REQ-177). The
	// CLI fills it from the worktree lease it is standing in; it is omitted
	// when the caller is bound to no task, which leaves the document with no
	// authoring task rather than refusing the create.
	GeneratedByTask string `json:"generated_by_task,omitempty"`
}

// TransferDocOwnerInput is the request body for POST /api/v1/docs/{id}/owner
// (WL-REQ-170): the current owner or an admin hands the document to another
// actor, so one whose owner has left the org is not stuck unacceptable.
type TransferDocOwnerInput struct {
	Owner string `json:"owner"`
}

// WithdrawDocInput is the request body for POST /api/v1/docs/{id}/withdraw
// (WL-REQ-170): the close verb that takes an accepted or stale document out of
// the corpus without pretending anything replaced it. Justification is why,
// and is recorded on the doc.withdrawn event — a document that will never be
// executed is worth a sentence saying so.
type WithdrawDocInput struct {
	Justification string `json:"justification"`
}

// UpdateDocBodyInput is the request body for PUT /api/v1/docs/{id}/body and
// PUT /api/v1/docs/{id}/revision: the whole markdown source, which carries no
// header (WL-REQ-168).
//
// IfVersion is an optional compare-and-swap: the version the caller read and
// means to overwrite. The write is refused when the stored version has moved
// past it. Zero means the caller did not ask, which is the unconditional
// overwrite every caller had before. Only the body write reads it — a
// revision edit names the candidate, not the document's version, and refuses
// a non-zero IfVersion rather than ignore one.
type UpdateDocBodyInput struct {
	Body      Markdown `json:"body"`
	IfVersion int      `json:"if_version,omitempty"`
	// Blocks is the body as editor blocks, in place of Body (WL-REQ-1867).
	// A spec's body is assembled from its rules and takes no blocks.
	Blocks []EditorBlock `json:"blocks,omitempty"`
	// IfBodySHA256 and LockSession are the body editor's save checks
	// (WL-REQ-1868): the body_sha256 it loaded and its lock session. Empty
	// skips each check.
	IfBodySHA256 string `json:"if_body_sha256,omitempty"`
	LockSession  string `json:"lock_session,omitempty"`
}

// MeasureBodyInput is the body of POST /api/v1/docs/{id}/body/measure: a text
// somebody is still writing, as the editor would save it.
type MeasureBodyInput struct {
	Blocks []EditorBlock `json:"blocks"`
}

// BodyMeasure is how long a body is, in estimated tokens, against the soft and
// hard budget of its project (WL-REQ-172). Outcome is one of
// BodyMeasureOutcomes. Only a plan has a budget: for any other document Soft and
// Hard are 0 and Outcome is ok.
type BodyMeasure struct {
	Tokens  int    `json:"tokens"`
	Soft    int    `json:"soft"`
	Hard    int    `json:"hard"`
	Outcome string `json:"outcome"`
}

// BodyMeasureOutcomes are what a save of the body would get: saved, saved with
// a warning, or refused.
var BodyMeasureOutcomes = []string{"ok", "warn", "refused"}

// DocEdgeInput is one document edge as a caller names it: the request body of
// POST and DELETE /api/v1/docs/{id}/edges, and an element of
// ReplaceDocEdgesInput. Type is a declared doc_edges type (WL-REQ-1288);
// To is a reference and may end in #sec-N. Owner is a defers edge's owner
// (WL-REQ-204).
type DocEdgeInput struct {
	Type       string `json:"type"`
	FromAnchor string `json:"from_anchor,omitempty"`
	To         string `json:"to"`
	Owner      string `json:"owner,omitempty"`
}

// ReplaceDocEdgesInput is the request body for PUT /api/v1/docs/{id}/edges,
// the importer's rewrite of a document's whole live edge set.
type ReplaceDocEdgesInput struct {
	Edges []DocEdgeInput `json:"edges"`
}

// DocColumnsInput is the request body for PATCH /api/v1/docs/{id}: the
// metadata a body no longer states (WL-REQ-168). A nil field is left as
// it is. Issued is YYYY-MM-DD.
type DocColumnsInput struct {
	Title  *Markdown `json:"title,omitempty"`
	Issued *string   `json:"issued,omitempty"`
}

// PatchDocInput is the request body for POST /api/v1/docs/{id}/patch: the
// WL-REQ-171 in-place amendment of an accepted spec or ADR. Body is the whole
// markdown source, headerless like UpdateDocBodyInput's.
//
// Substantive is the caller's own judgment (WL-REQ-1666 leaves it to them once
// the mechanical rules pass): true reopens the document's reviewers on the new
// version, false requires Note — what changed and why — which lands as an
// anchored note. Task and Session are filled by the CLI from the worktree it
// stands in, the way AddDocNoteInput's are; Task also names the plan whose own
// tasks do not block the amendment.
//
// IfVersion is the same optional compare-and-swap UpdateDocBodyInput carries.
type PatchDocInput struct {
	Body        Markdown `json:"body"`
	Substantive bool     `json:"substantive,omitempty"`
	Note        Markdown `json:"note,omitempty"`
	Task        string   `json:"task,omitempty"`
	Session     string   `json:"session,omitempty"`
	IfVersion   int      `json:"if_version,omitempty"`
}

// DocPatchResult is what an in-place amendment did (WL-REQ-171).
// Classification is "substantive" or "non-substantive"; RuleFired is "judged"
// on a substantive patch and "none" on a clean non-substantive one — a patch
// a mechanical rule fires on is refused rather than returned.
//
// UnexecutedCoveringPlans is informational and never blocking: accepted plans
// covering a changed section that nobody has claimed work from yet. They state
// an intention against text that just moved, which is WL-REQ-1664's
// stale-marking business rather than this patch's.
type DocPatchResult struct {
	ChangedAnchors          []string `json:"changed_anchors"`
	Classification          string   `json:"classification"`
	RuleFired               string   `json:"rule_fired"`
	NewVersion              int      `json:"new_version"`
	UnexecutedCoveringPlans []int64  `json:"unexecuted_covering_plans,omitempty"`
}

// DocPatchResponse is the body of POST /api/v1/docs/{id}/patch: the document
// as it now stands, and what the amendment did to it.
type DocPatchResponse struct {
	Doc   Doc            `json:"doc"`
	Patch DocPatchResult `json:"patch"`
}

// DocDetail is the wire form of GET /api/v1/docs/{id}: the document plus the
// rows derived from its body. Sections is empty for a plan (WL-REQ-172); Edges
// leaves the document and EdgesIn points at it, each carrying its inverse
// type. Revision is the open candidate revision, null when none is open.
type DocDetail struct {
	Doc
	InlineRefs
	BlocksBody
	Sections []DocSection `json:"sections"`
	Edges    []DocEdge    `json:"edges"`
	EdgesIn  []DocEdge    `json:"edges_in"`
	Revision *DocRevision `json:"revision"`
	// Notes are the document's anchored notes (WL-REQ-171), in the order they
	// were left. Nil when it has none, which is the ordinary case.
	Notes []DocNote `json:"notes,omitempty"`
	// Amendments are the amends edges onto the rules this document's
	// sections arrange (WL-REQ-165), which lode show --inline folds in.
	Amendments []DocAmendment `json:"amendments,omitempty"`
	// LastAcceptedVersion is the newest version that was accepted, left out
	// when none was (WL-REQ-1910).
	LastAcceptedVersion int `json:"last_accepted_version,omitempty"`
	// FieldAccess names the fields the caller may not change (WL-REQ-1890).
	FieldAccess FieldAccess `json:"field_access,omitempty"`
}

// DocAmendment is one amends edge onto a section's rule: By amends Rule,
// which the document arranges at Anchor.
type DocAmendment struct {
	Anchor string `json:"anchor"`
	Rule   string `json:"rule"` // "WL-RULE-12"
	By     string `json:"by"`   // the amending rule, "WL-RULE-40"
}

// DocRef is a minimal reference to a document — enough to name and link it
// without carrying its body. It is how a task's brief reports the plans
// ordered before that task's plan (WL-REQ-172).
type DocRef struct {
	ID     int64  `json:"id"`
	Slug   string `json:"slug"`
	Ref    string `json:"ref"` // Doc.FormatRef: "WL-PLAN-7"
	Title  string `json:"title"`
	Status string `json:"status"`
	// URL is the document's page, set only by an answer a page is drawn from.
	URL string `json:"url,omitempty"`
}

// DocSectionGap is one section of a spec that is not planned, with its
// WL-REQ-187 outcome: "plan-draft" when a draft plan covers it,
// "deferred" when no plan covers it and an accepted or superseded plan
// defers it to a named owner, "unplanned" otherwise.
type DocSectionGap struct {
	Anchor   string `json:"anchor"`
	Coverage string `json:"coverage"` // plan-draft | deferred | unplanned
	// Owner is the deferral's named owner — a ref, or the external reference
	// verbatim when it did not resolve — set only when Coverage is "deferred".
	Owner string `json:"owner,omitempty"`
}

// DocPlanningGap names the sections of one accepted spec that no accepted or
// superseded plan discharges, each classified by why (WL-REQ-186). It is keyed
// by document id rather than embedding the document, so GET /api/v1/docs
// answers with one listing shape whatever selector produced it.
//
// Sections is the spec's current section count, so a caller can render the
// "2/9" ratio WL-REQ-186 shows without a second request.
type DocPlanningGap struct {
	Doc      int64           `json:"doc"`
	Sections int             `json:"sections"`
	Gaps     []DocSectionGap `json:"gaps"` // in document order
}

// BareRule is a withdrawn rule no rule supersedes: a section retired with no
// successor (WL-REQ-167). Doc (a "WL-SPEC-75" ref) and Anchor name the
// first live document arranging it, both empty when none does.
type BareRule struct {
	Rule    string `json:"rule"`
	Doc     string `json:"doc"`
	Anchor  string `json:"anchor"`
	Heading string `json:"heading"`
}

// DocLintFinding is one dangling frontmatter reference the corpus lint
// found: a reference that resolved to nothing when its document's edges
// were last built ("unresolved" — doc_edges.to_external or
// doc_edges.owner_external is set), or one that resolved but
// whose anchor names no section of the target document
// ("missing-anchor" — doc_edges.to_doc resolved, but to_anchor is not
// among the target's doc_sections rows).
//
// Storing an unresolved reference verbatim is correct — a document created
// later can still repoint it — so this is a read-only report, not a
// refusal: nothing about writing an edge changes because of it.
//
// Doc/Project/Number/Slug/DocKind name the document whose frontmatter
// declared the reference; FromAnchor is the section it was declared from,
// "" for a document-level reference. Type is the edge's relation (covers,
// requires, ...). Ref carries the verbatim unresolved reference and is set
// only for "unresolved"; ToDoc/ToSlug/ToAnchor name the resolved-but-missing
// target and are set only for "missing-anchor".
type DocLintFinding struct {
	Kind       string `json:"kind"` // unresolved | missing-anchor
	Doc        int64  `json:"doc"`
	Project    string `json:"project"`
	Number     int    `json:"number"`
	Slug       string `json:"slug"`
	DocRef     string `json:"doc_ref"`  // Doc.FormatRef of Doc
	DocKind    string `json:"doc_kind"` // spec | adr | plan
	FromAnchor string `json:"from_anchor,omitempty"`
	Type       string `json:"type"`
	Ref        string `json:"ref,omitempty"`
	ToDoc      int64  `json:"to_doc,omitempty"`
	ToSlug     string `json:"to_slug,omitempty"`
	ToRef      string `json:"to_ref,omitempty"` // Doc.FormatRef of ToDoc
	ToAnchor   string `json:"to_anchor,omitempty"`
}

// CoversResolution is one plan covers entry stored unresolved
// (doc_edges.to_external) that POST /api/v1/docs/covers/resolve re-resolved
// (WL-903). Rules is the requirement refs it now covers. An entry that still
// covers nothing keeps its to_external row and says why in Reason.
type CoversResolution struct {
	Plan   string   `json:"plan"`
	Ref    string   `json:"ref"`
	Rules  []string `json:"rules,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

// CoversResolveResponse is the response body of POST
// /api/v1/docs/covers/resolve.
type CoversResolveResponse struct {
	Resolved   []CoversResolution `json:"resolved"`
	Unresolved []CoversResolution `json:"unresolved"`
}

// DocListResponse is the response body of GET /api/v1/docs. PlanningGaps is
// populated only for ?needs_planning=true, one entry per document in Docs;
// BareRules only for ?bare_superseded=true, which leaves Docs empty. Statuses
// is every status a document can have, in lifecycle order, for a filter over
// this list; a derived selector leaves it out.
type DocListResponse struct {
	Docs         []Doc            `json:"docs"`
	Statuses     []string         `json:"statuses,omitempty"`
	PlanningGaps []DocPlanningGap `json:"planning_gaps,omitempty"`
	BareRules    []BareRule       `json:"bare_rules,omitempty"`
}

// AcceptDocInput is the optional body of POST /api/v1/docs/{id}/accept and of
// POST /api/v1/docs/{id}/revision/accept: what the caller read. The accept is
// refused with a 409 when the document is no longer at Version, or SHA256 is no
// longer the hash of the text that comes into force (DocAccept). A spec's text
// holds the newest text of its rules, and a draft is rewritten in place, so
// Version alone does not say that the text is the same. For a candidate revision
// Version is the accepted version it replaces. A field left out is not checked.
type AcceptDocInput struct {
	Version int    `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// AcceptDocResponse is the response body of POST /api/v1/docs/{id}/accept.
// It embeds Doc so every existing field stays at the top level — a spec or
// ADR accept is byte-identical to before — and adds Tasks, the tasks a
// plan's acceptance minted (WL-REQ-172); omitted and nil for a spec or ADR.
type AcceptDocResponse struct {
	Doc
	Tasks []Task `json:"tasks,omitempty"`
}

// DocListParams is the query string of GET /api/v1/docs. NeedsPlanning,
// NeedsExecution, BareSuperseded (WL-REQ-186) and Unresolved (WL-REQ-170) are
// derived selectors, not plain filters: each implies a kind and a status,
// and the server refuses a Kind or Status that contradicts it, or more than
// one selector at once.
type DocListParams struct {
	Project        string `query:"project,omitempty"`
	Kind           string `query:"kind,omitempty"`   // spec | adr | plan
	Status         string `query:"status,omitempty"` // draft | accepted | superseded
	Owner          string `query:"owner,omitempty"`
	NeedsPlanning  bool   `query:"needs_planning,omitempty"`
	NeedsExecution bool   `query:"needs_execution,omitempty"`
	BareSuperseded bool   `query:"bare_superseded,omitempty"`
	// Unresolved selects the accepted specs and plans nothing has executed
	// (WL-REQ-170). OlderThanDays narrows it to those untouched for at least
	// that many days and is meaningless without it — the server refuses the
	// pair rather than ignoring it.
	Unresolved    bool `query:"unresolved,omitempty"`
	OlderThanDays int  `query:"older_than_days,omitempty"`
	// Deleted switches the list to tombstoned documents (WL-REQ-117): they
	// replace the live ones rather than joining them, so a list never mixes
	// the two.
	Deleted bool `query:"deleted,omitempty"`
	// HasNotes narrows to documents carrying at least one anchored note
	// (WL-REQ-171). The server answers it with one EXISTS; nothing here
	// filters a listing client-side.
	HasNotes bool `query:"has_notes,omitempty"`
	// HideTerminal hides withdrawn, superseded and executed documents (WL-REQ-1664).
	// Surfaces that list documents for a reader set it when no status is
	// named (WL-REQ-186); callers that resolve refs need the whole corpus.
	HideTerminal bool `query:"hide_terminal,omitempty"`
}

// DocResolveParams is the query string of GET /api/v1/docs/resolve.
type DocResolveParams struct {
	// Ref is the document reference to resolve (WL-REQ-168): an id, an exact
	// slug, or the <KEY>-<TYPE>-<n> grammar. Required.
	Ref string `query:"ref,omitempty"`
}

// DocLintParams is the query string of GET /api/v1/docs/lint.
type DocLintParams struct {
	// Project narrows the corpus-wide dangling-reference report to one
	// project; "" answers over every project the caller may read.
	Project string `query:"project,omitempty"`
}

// DocSectionsParams is the query string of GET /api/v1/docs/sections.
type DocSectionsParams struct {
	// Project narrows to one project; "" answers over the whole corpus.
	Project string `query:"project,omitempty"`
	// Number narrows to one section number ("8.2") or anchor ("sec-8.2")
	// across the corpus; "" answers over every section.
	Number string `query:"number,omitempty"`
}

// DocReferrersParams is the query string of GET /api/v1/docs/{id}/referrers.
type DocReferrersParams struct {
	// Anchor names the one section a referrer points at (WL-REQ-171).
	// Required.
	Anchor string `query:"anchor,omitempty"`
}

// DocCanonicalURL is the one spelling of a document's cockpit URL: the S20
// canonical URL ("/projects/worklode/spec/25") when the document carries a
// number, else DocPageURL. Every link to a document goes through it, so the
// redirects and the pages agree (WL-347). The Reviews queue builds the same
// URL in SQL (store's approvalEntityURL).
func DocCanonicalURL(d Doc) string {
	if d.Number != 0 {
		return "/projects/" + d.Project + "/" + d.Kind + "/" + strconv.Itoa(d.Number)
	}
	return DocPageURL(d.ID)
}

// DocPageURL is the fallback cockpit page path for a document with no number
// to build a shorthand from: a tombstone, whose slug may be reused, and any row
// predating WL-REQ-118's backfill.
func DocPageURL(id int64) string { return "/docs/" + strconv.FormatInt(id, 10) }
