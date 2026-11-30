package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// docEntityKind is the state_log entity_kind every document mutation is
// recorded under; the entity id is the doc id in decimal. Documents ride the
// same event-logged transaction machinery as tasks (WL-REQ-164), so a mutation
// with no state_log row would be the one entity the timeline cannot render.
const docEntityKind = "doc"

// docDateLayout is the lexical form of docs.issued on the wire.
const docDateLayout = "2006-01-02"

// docDepthLimit is the WL-REQ-165 anchor addressability limit every accept-time
// gate reads. designdoc.DepthLimit is its default; an operator overrides it
// with LODE_DOC_DEPTH_LIMIT.
var docDepthLimit = designdoc.DepthLimit

// SetDocDepthLimit sets the WL-REQ-165 anchor depth limit. Boot-time only: call
// it once before serving. It is a plain package variable with no
// synchronization, so mutating it while requests are in flight is a data race.
func SetDocDepthLimit(n int) { docDepthLimit = n }

// validDocKinds and validDocStatuses mirror the docs CHECK constraints, so a
// bad input is ErrInvalidInput rather than a Postgres error the caller has to
// decode. The status set is generated from wlc:DesignDocStatus (WL-REQ-178); the
// kinds mirror the wl:Spec/wl:Plan classes, which are not a SKOS scheme.
var (
	validDocKinds    = map[string]bool{"spec": true, "plan": true}
	validDocStatuses = ns.Set(ns.DesignDocStatuses)
)

// DocInput carries the fields for creating a document. Number 0 means
// auto-assign the next free one for (project, kind); an explicit value stays
// legal but is the rare override (WL-REQ-122). Owner defaults to CreatedBy —
// the accept gate is owner-only, so a document with none could never be
// accepted.
type DocInput struct {
	Project   string
	Kind      string // spec | adr | plan
	Number    int
	Slug      string
	Body      string
	Owner     string
	CreatedBy string
	// GeneratedByTask is the task that authored the document (WL-REQ-177). Empty
	// for every caller bound to no task — a cockpit author, an agent outside a
	// worktree, `lode doc import` — which is a normal state, not a refusal.
	GeneratedByTask string
	// Status is honoured only by the corpus importer; the API's create path
	// always leaves it empty, which means draft.
	Status string
}

// DocFilter narrows ListDocs. Zero-valued fields do not filter.
type DocFilter struct {
	Project string
	Kind    string
	Status  string
	// Owner narrows to documents with this exact owner (WL-REQ-170), served by
	// the docs_owner partial index (migration 0058).
	Owner string
	// Deleted switches the list from live documents to tombstoned ones
	// (WL-REQ-117). See TaskFilter.Deleted for why it is a switch.
	Deleted bool
	// HasNotes narrows to documents carrying at least one anchored note
	// (WL-REQ-171) — "what has someone remarked on", answered by one EXISTS
	// rather than by listing the corpus and asking per document.
	HasNotes bool
	// HideTerminal hides documents in a terminal status: withdrawn or
	// superseded documents of any kind and executed plans (WL-REQ-1664). Only the
	// user-facing listings set it: `lode doc list` and the cockpit's /docs
	// page with no status. An explicit Status or Deleted overrides it.
	HideTerminal bool
}

// docRefSQL is model.Doc.FormatRef as a SQL expression over a projects alias
// p and a docs alias d. It is NULL when the document has no number, so a
// caller wraps it in coalesce(..., d.slug).
func docRefSQL(p, d string) string {
	return p + `.key || '-' || upper(` + d + `.kind) || '-' || ` + d + `.number`
}

// logDocChange records one document mutation in the state log. Nine write
// paths in this file need it; the entity kind and the id formatting are
// stated here rather than re-typed at each of them.
func logDocChange(tx *sql.Tx, docID, eventID int64, change map[string]string) error {
	return LogChange(tx, docEntityKind, strconv.FormatInt(docID, 10), eventID, change)
}

// logRuleChange dirties every live document that arranges rule ruleID, so the
// projector re-renders their declared graphs (WL-REQ-1709).
func logRuleChange(tx *sql.Tx, ruleID, eventID int64, change map[string]string) error {
	rows, err := tx.Query(
		`SELECT DISTINCT dr.doc_id FROM doc_rules dr JOIN docs d ON d.id = dr.doc_id
		  WHERE dr.rule_id = $1 AND d.deleted_at IS NULL ORDER BY dr.doc_id`, ruleID)
	if err != nil {
		return fmt.Errorf("docs arranging rule %d: %w", ruleID, err)
	}
	docs, err := scanColumn[int64](rows, fmt.Sprintf("docs arranging rule %d", ruleID))
	if err != nil {
		return err
	}
	for _, d := range docs {
		if err := logDocChange(tx, d, eventID, change); err != nil {
			return err
		}
	}
	return nil
}

// CreateDoc inserts a document, its section rows and its header-derived edges
// inside the given transaction, and appends a state_log row attributed to
// eventID. Call it from a RecordDocEvent apply callback with the store's clock
// as now.
//
// Title comes from the body's H1, falling back to the slug; issued comes from
// the header. A parse failure, a malformed issued date, or (on a spec or ADR)
// an anchor defect is ErrInvalidInput.
//
// CreateDoc is the one writer that still reads a header, until `lode doc add`
// sends its fields structured (WL-PLAN-145 Task 10): it writes the rows the
// header states and stores the body without it (WL-REQ-168).
//
// Status is the corpus importer's affordance. Creating a spec or ADR straight
// at accepted must therefore establish what AcceptDoc would have: the WL-REQ-165
// depth gate runs here too and the sections land published. It supersedes
// nothing: a new document's rules are new, so no rule edge leaves them yet.
func CreateDoc(tx *sql.Tx, now time.Time, in DocInput, eventID int64) (*model.Doc, error) {
	if !validDocKinds[in.Kind] {
		return nil, fmt.Errorf("doc kind %q: %w", in.Kind, ErrInvalidInput)
	}
	if in.Slug == "" {
		return nil, fmt.Errorf("doc slug must not be empty: %w", ErrInvalidInput)
	}
	if in.Number < 0 {
		return nil, fmt.Errorf("a %s needs a non-negative corpus number, got %d: %w", in.Kind, in.Number, ErrInvalidInput)
	}
	// Every kind draws its number from its project's (project_id, kind) row in
	// project_entity_seq — the same counter deliverables and, as of WL-REQ-122's
	// plan-numbers cutover, plans already use. An explicit in.Number
	// stays legal — the rare case of reserving one, or a corpus import
	// preserving the number already in a spec/ADR's filename — checked for
	// collision by docs_project_kind_number below; the upsert then bumps the
	// counter past it so a later auto-assign never retraces it.
	docSeqKind := strings.ToUpper(in.Kind)
	docNumber := int64(in.Number)
	if docNumber == 0 {
		// The upsert both creates the counter row on a project's first
		// document of this kind (next = 2, ordinal 1) and advances it
		// afterwards, holding the row lock for the rest of the transaction
		// so two concurrent creates cannot draw the same number.
		if err := tx.QueryRow(
			`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, 2)
			 ON CONFLICT (project_id, kind) DO UPDATE SET next = project_entity_seq.next + 1
			 RETURNING next - 1`,
			in.Project, docSeqKind,
		).Scan(&docNumber); err != nil {
			return nil, fmt.Errorf("allocate %s number: %w", in.Kind, err)
		}
	} else if _, err := tx.Exec(
		`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, $3 + 1)
		 ON CONFLICT (project_id, kind) DO UPDATE
		   SET next = GREATEST(project_entity_seq.next, $3 + 1)`,
		in.Project, docSeqKind, docNumber,
	); err != nil {
		return nil, fmt.Errorf("reserve %s number %d: %w", in.Kind, docNumber, err)
	}
	status := in.Status
	if status == "" {
		status = "draft"
	}
	if !validDocStatuses[status] {
		return nil, fmt.Errorf("doc status %q: %w", status, ErrInvalidInput)
	}

	parsed, err := parseWrittenDocSource(in.Kind, in.Body)
	if err != nil {
		return nil, err
	}
	// The header is read off before normalising: Normalize does not know
	// frontmatter.
	fm, issued := parsed.doc.Frontmatter, parsed.issued
	parsed.doc.Frontmatter = nil
	body, parsed, err := normalizeDocWrite(in.Kind, strings.TrimLeft(string(parsed.doc.Bytes()), "\n"))
	if err != nil {
		return nil, err
	}
	parsed.issued = issued
	// Created accepted: run AcceptDoc's first-accept gate. Plans skip it: they
	// carry no sections and no anchors (WL-REQ-172).
	acceptedAtCreate := status == "accepted" && in.Kind != "plan"
	if acceptedAtCreate {
		if v := designdoc.DepthViolations(parsed.doc, docDepthLimit); len(v) > 0 {
			return nil, fmt.Errorf("doc %s/%s cannot be created accepted: %s: %w",
				in.Project, in.Slug, strings.Join(v, "; "), ErrInvalidInput)
		}
	}

	title, ok := designdoc.Title(parsed.doc)
	if !ok {
		title = in.Slug
	}
	owner := in.Owner
	if owner == "" {
		owner = in.CreatedBy
	}
	ts := now.UTC().Truncate(time.Second)

	number := sql.NullInt64{Int64: docNumber, Valid: true}
	var id int64
	err = tx.QueryRow(
		`INSERT INTO docs (project_id, kind, number, slug, title, body, status, version,
		                   issued, owner, created_by, generated_by_task, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8::date, $9, $10, $11, $12, $12)
		 RETURNING id`,
		in.Project, in.Kind, number, in.Slug, title, body, status,
		nullText(parsed.issued), nullText(owner), nullText(in.CreatedBy),
		nullText(in.GeneratedByTask), ts,
	).Scan(&id)
	if err != nil {
		// The two unique indexes are the identity rules of WL-REQ-164, so a
		// caller sees one sentinel rather than having to decode pgconn.
		if isUniqueViolationOn(err, "docs_project_slug") {
			return nil, fmt.Errorf("project %s already has a doc slugged %s: %w",
				in.Project, in.Slug, ErrDocExists)
		}
		if isUniqueViolationOn(err, "docs_project_kind_number") {
			return nil, fmt.Errorf("project %s already has %s %d: %w",
				in.Project, in.Kind, docNumber, ErrDocExists)
		}
		// A worktree can outlive the task it was named for, so an authoring
		// task the backbone has never heard of is a caller mistake worth
		// naming rather than an anonymous constraint failure. ErrInvalidInput
		// and not ErrNotFound: the request names a document to create and a
		// bad field on it, and mapStoreErr flattens ErrNotFound to a bare
		// "not found" that would read as if the document were missing.
		if pgViolation(err, "23503", "docs_generated_by_task_fkey") {
			return nil, fmt.Errorf("generated_by_task names no task %q: %w",
				in.GeneratedByTask, ErrInvalidInput)
		}
		return nil, fmt.Errorf("insert doc %s/%s: %w", in.Project, in.Slug, err)
	}

	if err := rebuildSections(tx, id, in.Kind, parsed.doc, 1, eventID); err != nil {
		return nil, err
	}
	if acceptedAtCreate {
		if _, _, err := publishDocSections(tx, id, eventID); err != nil {
			return nil, err
		}
	}
	if err := rebuildEdges(tx, now, id, in.Kind, in.Project, fm); err != nil {
		return nil, err
	}
	// A reference resolves once, at write time, so references already stored
	// unresolved because this document did not exist yet are re-pointed now —
	// that is what makes corpus import order-independent (WL-130).
	if err := repointExternalEdges(tx, in.Project, id, eventID); err != nil {
		return nil, err
	}
	if err := logDocChange(tx, id, eventID,
		map[string]string{"field": "status", "new": status}); err != nil {
		return nil, err
	}
	if err := deriveDocRefs(tx, id, nil); err != nil {
		return nil, err
	}
	return getDocTx(tx, id)
}

// UpdateDocBody replaces a document's body in place, rebuilding its sections
// from the new source, and appends a state_log row attributed to eventID. It
// returns the updated row so the caller need not re-read it. The body carries
// no header, and writing it moves no title, issued date or edge: those are set
// with SetDocColumns and LinkDocEdge (WL-REQ-168).
//
// An accepted spec or ADR is ErrInvalidInput: those are revised, never edited
// in place, so their published anchors pass the WL-REQ-167 diff gate. Plans stay
// freely mutable at any status (WL-REQ-172).
//
// ifVersion is the caller's compare-and-swap; see checkDocVersion. Zero skips
// the check, which is what every caller did before the option existed.
func UpdateDocBody(tx *sql.Tx, now time.Time, id int64, body string, ifVersion int, eventID int64) (*model.Doc, error) {
	return updateDocBodyPinned(tx, now, id, body, ifVersion, eventID, nil)
}

// updateDocBodyPinned is UpdateDocBody with pin, when set, run after the version
// snapshot and before the arrangement is rebuilt, so a row it adds to
// doc_rules is matched by syncRules without entering the prior version.
func updateDocBodyPinned(tx *sql.Tx, now time.Time, id int64, body string, ifVersion int, eventID int64, pin func(*sql.Tx) error) (*model.Doc, error) {
	var kind, status, oldBody string
	var version int
	err := tx.QueryRow(
		`SELECT kind, status, version, body FROM docs WHERE id = $1 FOR UPDATE`, id,
	).Scan(&kind, &status, &version, &oldBody)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("load doc %d: %w", id, err)
	}
	if err := checkDocVersion(id, ifVersion, version); err != nil {
		return nil, err
	}
	if kind != "plan" && status != "draft" {
		return nil, fmt.Errorf("doc %d is %s: revise it instead of editing the body (WL-REQ-170): %w",
			id, status, ErrInvalidInput)
	}

	body, parsed, err := normalizeDocWrite(kind, body)
	if err != nil {
		return nil, err
	}
	// A spec's editable form fed back unchanged writes nothing (WL-REQ-1299).
	// docs.body is a template, so compare against the rendered text.
	if kind != "plan" && pin == nil {
		cur, err := getDocTx(tx, id)
		if err != nil {
			return nil, err
		}
		if storedBody(kind, body) == storedBody(kind, string(cur.Body)) {
			return cur, nil
		}
	}
	if kind == "plan" {
		if err := checkPlanTasksMinted(tx, id, parsed.doc); err != nil {
			return nil, err
		}
	}
	// Every body edit is the document's next version (WL-REQ-164):
	// bumpDocVersion snapshots the text being replaced, so an overwritten
	// draft stays readable through `lode doc versions`, and --if-version can
	// tell a second writer apart. A plan needs the bump for re-acceptance
	// too: the acceptance event's external id is derived from the document's
	// IRI and version (WL-RULE-179), so a re-accept at an unchanged version
	// collapses at the log.
	deriveDoc, err := refsBefore(tx, "doc", strconv.FormatInt(id, 10))
	if err != nil {
		return nil, err
	}
	if version, err = bumpDocVersion(tx, id, "edit"); err != nil {
		return nil, err
	}
	ts := now.UTC().Truncate(time.Second)

	if _, err := tx.Exec(
		`UPDATE docs SET body = $2, updated_at = $3 WHERE id = $1`, id, storedBody(kind, body), ts,
	); err != nil {
		return nil, fmt.Errorf("update doc %d body: %w", id, err)
	}
	if pin != nil {
		if err := pin(tx); err != nil {
			return nil, err
		}
	}
	if err := rebuildSections(tx, id, kind, parsed.doc, version, eventID); err != nil {
		return nil, err
	}
	if err := relocateDocThreads(tx, id, version-1, version, oldBody, eventID); err != nil {
		return nil, err
	}
	if err := logDocChange(tx, id, eventID,
		map[string]string{"field": "body"}); err != nil {
		return nil, err
	}
	if err := deriveDoc(); err != nil {
		return nil, err
	}
	return getDocTx(tx, id)
}

// SetDocColumns sets a document's title and issued date, the metadata a body
// no longer states (WL-REQ-168), logging each field it sets. A nil field is
// left alone; title must be non-empty and issued YYYY-MM-DD. It works at any
// status but superseded and withdrawn, and moves no version: neither column is
// part of the text a version pins.
func SetDocColumns(tx *sql.Tx, now time.Time, id int64, in model.DocColumnsInput, eventID int64) (*model.Doc, error) {
	if in.Title == nil && in.Issued == nil {
		return nil, fmt.Errorf("doc %d: nothing to set: name a title or an issued date: %w", id, ErrInvalidInput)
	}
	d, err := lockDoc(tx, id)
	if err != nil {
		return nil, err
	}
	if d.status == "superseded" || d.status == "withdrawn" {
		return nil, fmt.Errorf("doc %d is %s: its metadata no longer changes: %w", id, d.status, ErrInvalidInput)
	}
	cur, err := getDocTx(tx, id)
	if err != nil {
		return nil, err
	}
	deriveDoc, err := refsBefore(tx, "doc", strconv.FormatInt(id, 10))
	if err != nil {
		return nil, err
	}
	title, issued := cur.Title, cur.Issued
	var changes []map[string]string
	if in.Title != nil {
		title = model.Markdown(strings.TrimSpace(string(*in.Title)))
		if title == "" {
			return nil, fmt.Errorf("doc %d: title must not be empty: %w", id, ErrInvalidInput)
		}
		changes = append(changes, map[string]string{"field": "title", "old": string(cur.Title), "new": string(title)})
	}
	if in.Issued != nil {
		issued = strings.TrimSpace(*in.Issued)
		if _, err := time.Parse(docDateLayout, issued); err != nil {
			return nil, fmt.Errorf("doc %d: issued %q is not YYYY-MM-DD: %w", id, issued, ErrInvalidInput)
		}
		changes = append(changes, map[string]string{"field": "issued", "old": cur.Issued, "new": issued})
	}
	if _, err := tx.Exec(
		`UPDATE docs SET title = $2, issued = $3::date, updated_at = $4 WHERE id = $1`,
		id, title, nullText(issued), now.UTC().Truncate(time.Second),
	); err != nil {
		return nil, fmt.Errorf("set columns of doc %d: %w", id, err)
	}
	for _, c := range changes {
		if err := logDocChange(tx, id, eventID, c); err != nil {
			return nil, err
		}
	}
	if err := deriveDoc(); err != nil {
		return nil, err
	}
	return getDocTx(tx, id)
}

// AcceptDoc is the manual commit of WL-REQ-170: draft -> accepted, gated on the
// owner. For a spec or ADR it freezes the document's published anchor set
// and supersedes every document whose rules this one's rules supersede
// (supersedeRetiredDocs), in the same transaction. For a plan it mints the plan's execution tasks
// instead (see acceptPlanDoc) — the second return is that minted set, in
// definition order, and nil for a spec or ADR.
//
// A plan is also accepted from accepted: re-acceptance is how a declaration
// added to an accepted plan reaches the task set (WL-REQ-172), and it mints only
// what has no row yet.
//
// The depth limit is evaluated at publication (WL-REQ-167 rule 6), so a first
// accept still rejects an anchored heading below the configured depth limit even
// though rules 1-3 exempt drafts.
func AcceptDoc(tx *sql.Tx, now time.Time, id int64, actorID string, eventID int64) (*model.Doc, []model.Task, error) {
	d, err := lockDoc(tx, id)
	if err != nil {
		return nil, nil, err
	}
	// Owner first, matching AcceptRevision: standing to touch the document
	// does not depend on its state, and checking state first would disclose it
	// to an actor who has none.
	if err := checkDocOwner(id, d.owner, actorID); err != nil {
		return nil, nil, err
	}
	if d.kind == "plan" {
		// A plan is accepted from draft and re-accepted while accepted
		// (WL-REQ-172): it stays freely mutable, and re-acceptance is how a
		// declaration added after the first accept reaches the task set.
		// Stale is accepted from too: WL-REQ-171's mark is "cleared by
		// re-acceptance", which is what re-planning the amended text ends in.
		// Superseded is still refused — there is nothing left to execute.
		// Only a plan can be stale, so no other kind reaches this branch.
		if d.status != "draft" && d.status != "accepted" && d.status != "stale" {
			return nil, nil, fmt.Errorf(
				"doc %d is %s: a plan is accepted from draft, re-accepted while accepted, or re-accepted out of stale (WL-REQ-170): %w",
				id, d.status, ErrInvalidInput)
		}
		doc, minted, err := acceptPlanDoc(tx, now, id, d, actorID, eventID)
		if err == nil {
			err = closeDocReview(tx, now, id, "accepted", eventID)
		}
		return doc, minted, err
	}
	// Draft-only for a spec or ADR: an accepted one is revised (WL-REQ-170), never
	// re-accepted.
	if d.status != "draft" {
		return nil, nil, fmt.Errorf("doc %d is %s, not draft: %w", id, d.status, ErrInvalidInput)
	}
	if err := checkDocReviewerGate(tx, id, d.version); err != nil {
		return nil, nil, err
	}

	parsed, err := parseDocBody(d.kind, d.body)
	if err != nil {
		return nil, nil, err
	}
	// The depth gate is the one rule a first accept still enforces: rules 1-3
	// need an accepted version to diff against, and there is none.
	if v := designdoc.DepthViolations(parsed.doc, docDepthLimit); len(v) > 0 {
		return nil, nil, fmt.Errorf("doc %d cannot be accepted: %s: %w", id, strings.Join(v, "; "), ErrInvalidInput)
	}

	ts := now.UTC().Truncate(time.Second)
	if _, err := tx.Exec(
		`UPDATE docs SET status = 'accepted', updated_at = $2 WHERE id = $1`, id, ts); err != nil {
		return nil, nil, fmt.Errorf("accept doc %d: %w", id, err)
	}
	ruleIDs, bumped, err := publishDocSections(tx, id, eventID)
	if err != nil {
		return nil, nil, err
	}
	if err := gateDocRuleVersions(tx, now, id, ruleIDs, bumped, d.owner, actorID, eventID); err != nil {
		return nil, nil, err
	}
	if err := supersedeRetiredDocs(tx, ts, id, eventID); err != nil {
		return nil, nil, err
	}
	if err := closeDocReview(tx, now, id, "accepted", eventID); err != nil {
		return nil, nil, err
	}
	if err := logDocChange(tx, id, eventID,
		map[string]string{"field": "status", "old": d.status, "new": "accepted"}); err != nil {
		return nil, nil, err
	}
	doc, err := getDocTx(tx, id)
	return doc, nil, err
}

// lockedDoc is the row the lifecycle writers read and lock before deciding.
type lockedDoc struct {
	kind    string
	status  string
	project string
	slug    string
	body    string
	owner   string
	version int
}

// lockDoc reads a document FOR UPDATE, so two accepts of one document
// serialise rather than racing.
func lockDoc(tx *sql.Tx, id int64) (lockedDoc, error) {
	var d lockedDoc
	var owner sql.NullString
	err := tx.QueryRow(
		`SELECT kind, status, project_id, slug, body, owner, version
		   FROM docs WHERE id = $1 FOR UPDATE`, id,
	).Scan(&d.kind, &d.status, &d.project, &d.slug, &d.body, &owner, &d.version)
	if errors.Is(err, sql.ErrNoRows) {
		return lockedDoc{}, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return lockedDoc{}, fmt.Errorf("load doc %d: %w", id, err)
	}
	d.owner = owner.String
	if d.kind != "plan" {
		texts, err := arrangedTexts(context.Background(), tx, "doc_rules", "x.doc_id = $1", id)
		if err != nil {
			return lockedDoc{}, err
		}
		d.body = renderBody(d.body, texts[id])
	}
	return d, nil
}

// checkDocVersion is the compare-and-swap behind `lode doc edit --if-version`:
// expected is the version the caller read and means to overwrite, stored is
// what the locked row actually holds. They disagree when another writer got
// there first, and the write is refused rather than applied — the race this
// closes is two agents reading one document and both writing their own body,
// where the second silently wins.
//
// Zero expected means the caller did not ask. The check is not a lock: it is
// only sound because both callers hold the row's FOR UPDATE lock when they
// run it, so no writer can land between the check and the write.
func checkDocVersion(id int64, expected, stored int) error {
	if expected == 0 || expected == stored {
		return nil
	}
	return fmt.Errorf("doc %d is at version %d, not the expected %d: %w",
		id, stored, expected, ErrVersionMismatch)
}

// checkDocOwner enforces WL-REQ-170's accept gate: acceptance is the owner's
// deliberate act. A document with no owner can be accepted by nobody, which
// is why CreateDoc defaults it to the creator.
func checkDocOwner(id int64, owner, actorID string) error {
	if owner == "" {
		return fmt.Errorf("doc %d has no owner to accept it: %w", id, ErrForbidden)
	}
	if owner != actorID {
		return fmt.Errorf("doc %d is owned by %s, not %s: %w", id, owner, actorID, ErrForbidden)
	}
	return nil
}

// CheckDocAcceptable re-runs AcceptDoc's gates without accepting anything, and
// returns the same sentinels: ErrNotFound, ErrForbidden for an actor that is
// not the owner, ErrInvalidInput for a document that is not draft.
//
// The first return says the accept has already happened and mints nothing
// more: an accepted plan re-accepted at a version it was accepted at. That is
// a legal no-op rather than a refusal (WL-REQ-172), and the caller answers with
// the document unchanged.
//
// It exists for one caller. The typed accept emission (WL-RULE-179) derives its
// external id from the document's IRI and version, so a second accept of the
// same version conflicts at the log and eventbus.Emit skips apply — which
// means AcceptDoc's gates never run and the handler has no store answer to
// return. Without this the request would report success for an accept that
// did not happen, to an actor who may not even be the owner. The gates live
// here, next to the ones AcceptDoc runs, so the two cannot drift.
func (s *Store) CheckDocAcceptable(ctx context.Context, id int64, actorID string) (settled bool, err error) {
	var kind, status, owner string
	var ownerCol sql.NullString
	var version int
	err = s.db.QueryRowContext(ctx,
		`SELECT kind, status, owner, version FROM docs WHERE id = $1`, id,
	).Scan(&kind, &status, &ownerCol, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("load doc %d: %w", id, err)
	}
	owner = ownerCol.String
	// Owner first, matching AcceptDoc: standing to touch the document does
	// not depend on its state, and checking state first would disclose it to
	// an actor who has none.
	if err := checkDocOwner(id, owner, actorID); err != nil {
		return false, err
	}
	if kind == "plan" && status == "accepted" {
		return true, nil
	}
	// A stale plan re-accepted at a version already accepted: the event
	// collapsed, so AcceptDoc never ran and the WL-REQ-171 mark is still there.
	// Saying "not draft" would send the caller looking for the wrong problem.
	if kind == "plan" && status == "stale" {
		return false, fmt.Errorf(
			"doc %d is stale and was already accepted at version %d: edit the plan, so re-accepting it clears the mark (WL-REQ-170): %w",
			id, version, ErrInvalidInput)
	}
	if status != "draft" {
		return false, fmt.Errorf("doc %d is %s, not draft: %w", id, status, ErrInvalidInput)
	}
	if kind != "plan" {
		if err := s.checkDocReviewerGateCtx(ctx, id, version); err != nil {
			return false, err
		}
	}
	return false, nil
}

// checkDocOwnerOrAdmin is checkDocOwner plus the admin bypass WL-REQ-170 gives
// ownership transfer: the current owner may always transfer, and so may an
// actor whose actors.admin column is set, whether or not they own the
// document. No caller plumbs an isAdmin flag into internal/store today, so
// this reads the column itself, in the same transaction as the row lock, next
// to the gate it extends.
//
// actorID != "" is required even on the owner-match branch: owner is "" for
// an ownerless document (nullable column, flattened by lockDoc), and an empty
// actorID must match nobody, including that empty owner — the same defense
// checkDocOwner and checkRevisionDiscarder both keep. An ownerless document
// is still reachable through the admin branch below.
func checkDocOwnerOrAdmin(tx *sql.Tx, id int64, owner, actorID string) error {
	if actorID != "" && owner == actorID {
		return nil
	}
	var admin bool
	err := tx.QueryRow(`SELECT admin FROM actors WHERE id = $1`, actorID).Scan(&admin)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load actor %s: %w", actorID, err)
	}
	if !admin {
		return fmt.Errorf("doc %d is owned by %s, not %s: %w", id, owner, actorID, ErrForbidden)
	}
	return nil
}

// TransferDocOwner reassigns a document's owner (WL-REQ-170), so a document
// whose owner has left the org is not stuck forever unacceptable. The current
// owner or an admin may transfer; anyone else is ErrForbidden. Transferring
// to the actor that already owns it is a legal no-op that still answers
// success — Task 5's bulk transfer is a client-side loop over many
// documents, and re-running it has to be safe.
func TransferDocOwner(tx *sql.Tx, now time.Time, id int64, newOwner, actorID string, eventID int64) (*model.Doc, error) {
	if newOwner == "" {
		return nil, fmt.Errorf("owner must not be empty: %w", ErrInvalidInput)
	}
	d, err := lockDoc(tx, id)
	if err != nil {
		return nil, err
	}
	if err := checkDocOwnerOrAdmin(tx, id, d.owner, actorID); err != nil {
		return nil, err
	}
	if newOwner == d.owner {
		return getDocTx(tx, id)
	}
	ts := now.UTC().Truncate(time.Second)
	if _, err := tx.Exec(
		`UPDATE docs SET owner = $2, updated_at = $3 WHERE id = $1`, id, newOwner, ts,
	); err != nil {
		// docs_assignee_fkey: ALTER TABLE ... RENAME COLUMN (0058_doc_owner)
		// renamed the column, not the constraint Postgres auto-named for it.
		if pgViolation(err, "23503", "docs_assignee_fkey") {
			return nil, fmt.Errorf("owner names no actor %q: %w", newOwner, ErrInvalidInput)
		}
		return nil, fmt.Errorf("transfer doc %d owner: %w", id, err)
	}
	if err := logDocChange(tx, id, eventID,
		map[string]string{"field": "owner", "old": d.owner, "new": newOwner}); err != nil {
		return nil, err
	}
	return getDocTx(tx, id)
}

// supersedeRetiredDocs supersedes, in the accepting transaction, every draft
// or accepted document that meets WL-REQ-170's three conditions: every rule
// it contains is withdrawn, each of those rules has a successor (a rule
// anywhere with a `supersedes` edge to it), and at least one of those
// successors is arranged by document docID. A document arranging no rule is
// never a candidate.
//
// A draft target moves too: a superseded draft is reachable by no verb, which
// is how a refactor retires specs that were never accepted. A tombstoned
// target does not move: it is found for the caller, not named by them, and
// flipping it would mutate and log against a row nothing can see (WL-REQ-117).
func supersedeRetiredDocs(tx *sql.Tx, ts time.Time, docID, eventID int64) error {
	rows, err := tx.Query(
		`UPDATE docs x SET status = 'superseded', updated_at = $2
		  WHERE x.id IN (
		        SELECT xr.doc_id
		          FROM doc_rules dr
		          JOIN rule_edges e ON e.from_rule = dr.rule_id AND e.type = 'supersedes'
		          JOIN doc_rules xr ON xr.rule_id = e.to_rule
		         WHERE dr.doc_id = $1 AND xr.doc_id <> $1)
		    AND x.status IN ('draft', 'accepted') AND x.deleted_at IS NULL
		    AND NOT EXISTS (
		        SELECT 1 FROM doc_rules xr JOIN rules r ON r.id = xr.rule_id
		         WHERE xr.doc_id = x.id
		           AND (r.status <> 'withdrawn' OR NOT EXISTS (
		                SELECT 1 FROM rule_edges e
		                 WHERE e.to_rule = r.id AND e.type = 'supersedes')))
		 RETURNING x.id`, docID, ts)
	if err != nil {
		return fmt.Errorf("supersede docs retired by %d: %w", docID, err)
	}
	moved, err := scanColumn[int64](rows, fmt.Sprintf("supersede docs retired by %d", docID))
	if err != nil {
		return err
	}
	slices.Sort(moved)
	for _, target := range moved {
		if err := logDocChange(tx, target, eventID,
			map[string]string{
				"field":         "status",
				"new":           "superseded",
				"superseded_by": strconv.FormatInt(docID, 10),
			}); err != nil {
			return err
		}
	}
	return nil
}

// parsedDoc is a body parsed and validated once, for the fields both write
// paths derive from it.
type parsedDoc struct {
	doc    *designdoc.Document
	issued string
}

// errStoredHeader is parseDocBody's refusal of a body that opens with a
// header (WL-REQ-168).
var errStoredHeader = fmt.Errorf(
	"a stored body carries no header: set metadata with `lode doc edit --title/--issued` and edges with `lode doc link` (WL-REQ-168): %w",
	ErrInvalidInput)

// storedBody is body as docs.body keeps it: a spec written in the editable
// form loses its rule= attributes once syncRules has read them (WL-REQ-1299).
// A plan is stored as written.
func storedBody(kind, body string) string {
	if kind == "plan" {
		return body
	}
	return designdoc.StripRuleRefs(body)
}

// parseDocBody parses a stored body: parseDocSource, refusing a header.
func parseDocBody(kind, body string) (parsedDoc, error) {
	p, err := parseDocSource(kind, body)
	if err != nil {
		return p, err
	}
	if p.doc.Frontmatter != nil {
		return parsedDoc{}, errStoredHeader
	}
	return p, nil
}

// parseSpecWrite parses a body a writer is about to store: parseDocBody plus
// the spec write gate, checkSpecHeadings.
func parseSpecWrite(kind, body string) (parsedDoc, error) {
	p, err := parseDocBody(kind, body)
	if err != nil {
		return p, err
	}
	return p, checkSpecHeadings(kind, p.doc)
}

// normalizeDocWrite is parseSpecWrite over body's stored form (WL-REQ-1867).
// body is checked before normalising too, so a header is refused rather than
// normalised into prose.
func normalizeDocWrite(kind, body string) (string, parsedDoc, error) {
	if _, err := parseSpecWrite(kind, body); err != nil {
		return "", parsedDoc{}, err
	}
	body = normalizeBody("doc", body)
	p, err := parseSpecWrite(kind, body)
	return body, p, err
}

// checkSpecHeadings is WL-REQ-1295's write gate: a spec carries rules,
// spec headings and template text, so a heading within the anchor depth
// that has no anchor is refused, quoted. A deeper heading is content of the
// rule above it. Plans are exempt.
func checkSpecHeadings(kind string, doc *designdoc.Document) error {
	if kind == "plan" {
		return nil
	}
	var bad []string
	for _, sec := range doc.Sections {
		if sec.Anchor == "" && sec.Level <= docDepthLimit {
			bad = append(bad, strconv.Quote(strings.TrimRight(sec.Heading(), "\r\n")))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("a spec heading at depth %d or less needs an anchor (WL-REQ-1295); anchor it, make it deeper, or remove it: %s: %w",
		docDepthLimit, strings.Join(bad, ", "), ErrInvalidInput)
}

// parseDocSource parses body and rejects what the schema cannot express: an
// unparseable document, an issued date that is not YYYY-MM-DD, and (on a spec
// or ADR) an anchor defect. Only CreateDoc reads a source with a header.
func parseDocSource(kind, body string) (parsedDoc, error) {
	doc, err := designdoc.Parse([]byte(body))
	if err != nil {
		return parsedDoc{}, fmt.Errorf("parse document body: %w: %w", err, ErrInvalidInput)
	}
	var issued string
	if doc.Frontmatter != nil {
		issued = strings.TrimSpace(doc.Frontmatter.Issued)
	}
	if issued != "" {
		if _, err := time.Parse(docDateLayout, issued); err != nil {
			return parsedDoc{}, fmt.Errorf("frontmatter issued %q is not YYYY-MM-DD: %w", issued, ErrInvalidInput)
		}
	}
	// Plans carry no anchors (WL-REQ-172), so the lint applies to specs and ADRs
	// only. designdoc.LintAnchors is the one implementation; `lode doc
	// anchors` reports its findings as a pre-accept lint, and here any finding
	// refuses the write.
	if kind != "plan" {
		if v := designdoc.LintAnchors(doc); len(v) > 0 {
			return parsedDoc{}, fmt.Errorf("%s: %w", strings.Join(v, "; "), ErrInvalidInput)
		}
	}
	return parsedDoc{doc: doc, issued: issued}, nil
}

// parseWrittenDocSource is parseDocSource for CreateDoc's header. On top of
// parseDocSource it refuses the retired amendment and supersession keys
// (WL-REQ-168): those are rule edges.
func parseWrittenDocSource(kind, body string) (parsedDoc, error) {
	p, err := parseDocSource(kind, body)
	if err != nil {
		return p, err
	}
	if keys := p.doc.Frontmatter.RetiredRelKeys(); len(keys) > 0 {
		return parsedDoc{}, fmt.Errorf(
			"header key %s: amendment and supersession are rule edges, not document keys (WL-REQ-168); "+
				"remove the key and use `lode rule link <A> --amends <B>` or `lode rule supersede`: %w",
			strings.Join(keys, ", "), ErrInvalidInput)
	}
	return p, nil
}

// priorSection is the accept-time state rebuildSections carries forward,
// keyed by the entry it belongs to (entryKey): numbers and anchors are
// derived (WL-REQ-165), so an anchor does not follow an entry that moves.
type priorSection struct {
	lastRevisedIn int
	published     bool
	// patched is WL-REQ-171's mark: this section was amended in place since the
	// document was last approved as a whole. Carried forward like the other
	// two, so a later patch of another section does not clear it.
	patched bool
	// key is the entry's identity, entryKey.
	key string
}

// entryKeySQL is an entry's identity in the doc_rules row aliased a: its rule,
// or a spec heading's text.
const entryKeySQL = `coalesce('rule:' || a.rule_id, 'heading:' || a.heading)`

// rebuildSections replaces a document's section rows from its parsed source,
// reading the prior state itself. Callers that already hold that map — the
// accept path reads it to gate the revision — call rebuildSectionsFrom instead
// and skip the reread.
func rebuildSections(tx *sql.Tx, docID int64, kind string, doc *designdoc.Document, version int, eventID int64) error {
	if kind == "plan" {
		return nil
	}
	prior, err := priorSections(tx, docID)
	if err != nil {
		return err
	}
	_, err = rebuildSectionsFrom(tx, docID, kind, doc, version, prior, "doc_entries", eventID)
	return err
}

// rebuildSectionsFrom replaces a document's section rows from its parsed
// source, preserving last_revised_in and published for every entry in prior
// that survives: those are accept-time facts about the section, not facts
// about the current text. A new entry starts unpublished at the document's
// current version. Plans have no sections (WL-REQ-172), so nothing is
// written for one. Each row carries the anchor and number its place derives
// (WL-REQ-165) at its entry's position, and doc's sections are rewritten to
// them. The returned map, keyed by entry, is the state the rebuilt rows
// carry, so a caller needing to compare before against after does not have
// to read them back. priorTable is where syncRules reads the arrangement the
// text is matched against.
//
// When the rewrite mints a rule, plans' to_external covers entries naming
// this document are re-resolved in the same transaction (WL-903).
func rebuildSectionsFrom(tx *sql.Tx, docID int64, kind string, doc *designdoc.Document, version int,
	prior map[string]priorSection, priorTable string, eventID int64) (map[string]priorSection, error) {

	after := map[string]priorSection{}
	if kind == "plan" {
		return after, nil
	}
	minted, derive, err := syncRules(tx, docID, doc, priorTable, eventID)
	if err != nil {
		return nil, err
	}
	if err := storeSpecTemplate(tx, docID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM doc_sections WHERE doc_id = $1`, docID); err != nil {
		return nil, fmt.Errorf("clear sections of doc %d: %w", docID, err)
	}
	keys, err := entryKeys(tx, docID)
	if err != nil {
		return nil, err
	}
	byKey := map[string]priorSection{}
	for _, p := range prior {
		byKey[p.key] = p
	}
	doc.DeriveAnchors()

	// One INSERT over parallel arrays rather than one per section: a 60-section
	// spec is a round trip per heading otherwise, and every accept pays it.
	var (
		anchors   []string
		numbers   []*string
		headings  []string
		depths    []int32
		positions []int32
		revisions []int32
		published []bool
		patched   []bool
	)
	for _, sec := range doc.Sections {
		if sec.Anchor == "" {
			continue
		}
		var key string
		if n := len(positions); n < len(keys) {
			key = keys[n]
		}
		p := priorSection{lastRevisedIn: version}
		if q, ok := byKey[key]; ok && key != "" {
			p = q
		}
		p.key = key
		anchors = append(anchors, sec.Anchor)
		numbers = append(numbers, nullTextPtr(sec.Number))
		headings = append(headings, sec.Title)
		depths = append(depths, int32(sec.Level))
		positions = append(positions, int32(len(positions)))
		revisions = append(revisions, int32(p.lastRevisedIn))
		published = append(published, p.published)
		patched = append(patched, p.patched)
		after[key] = p
	}
	if len(anchors) > 0 {
		if _, err := tx.Exec(
			`INSERT INTO doc_sections (doc_id, anchor, number, heading, depth, position, last_revised_in, published, patched)
		 SELECT $1::bigint, s.anchor, s.number, s.heading, s.depth, s.position,
		        s.last_revised_in, s.published, s.patched
		   FROM unnest($2::text[], $3::text[], $4::text[], $5::int[], $6::int[], $7::int[], $8::boolean[], $9::boolean[])
		        AS s(anchor, number, heading, depth, position, last_revised_in, published, patched)`,
			docID, anchors, numbers, headings, depths, positions, revisions, published, patched,
		); err != nil {
			return nil, fmt.Errorf("insert sections of doc %d: %w", docID, err)
		}
	}
	// References and covers resolve against the anchors just written
	// (doc_entries).
	if err := derive(); err != nil {
		return nil, err
	}
	if minted {
		if _, err := resolveExternalCovers(tx, docID, eventID); err != nil {
			return nil, err
		}
	}
	return after, nil
}

// entryKeys is each entry of document docID's arrangement, in position
// order, as its identity (entryKeySQL).
func entryKeys(tx *sql.Tx, docID int64) ([]string, error) {
	rows, err := tx.Query(`SELECT `+entryKeySQL+` FROM doc_rules a WHERE a.doc_id = $1 ORDER BY a.position`, docID)
	if err != nil {
		return nil, fmt.Errorf("read entries of doc %d: %w", docID, err)
	}
	return scanColumn[string](rows, fmt.Sprintf("entries of doc %d", docID))
}

// priorSections reads the accept-time state of a document's current sections,
// keyed by anchor, each naming its entry.
func priorSections(tx *sql.Tx, docID int64) (map[string]priorSection, error) {
	rows, err := tx.Query(
		`SELECT s.anchor, s.last_revised_in, s.published, s.patched, coalesce(`+entryKeySQL+`, 'anchor:' || s.anchor)
		   FROM doc_sections s
		   LEFT JOIN doc_rules a ON a.doc_id = s.doc_id AND a.position = s.position
		  WHERE s.doc_id = $1`, docID)
	if err != nil {
		return nil, fmt.Errorf("read sections of doc %d: %w", docID, err)
	}
	defer rows.Close()
	out := map[string]priorSection{}
	for rows.Next() {
		var anchor string
		var p priorSection
		if err := rows.Scan(&anchor, &p.lastRevisedIn, &p.published, &p.patched, &p.key); err != nil {
			return nil, fmt.Errorf("scan section of doc %d: %w", docID, err)
		}
		out[anchor] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read sections of doc %d: %w", docID, err)
	}
	return out, nil
}

// docColumns is the SELECT list scanDoc expects, in order. The three
// tombstone columns (migration 0034) are last so positional scans elsewhere
// are unaffected by their addition; they are all-null or all-set together.
const docColumns = `id, project_id, kind, number, former_adr, slug, title, body, status, version, issued, owner, created_by, generated_by_task, created_at, updated_at, deleted_at, deleted_by, delete_justification`

// docColumnsD is docColumns under the `d` alias, for the queries that join
// docs against a table carrying a column of the same name (doc_sections.number).
var docColumnsD = qualifyColumns(docColumns, "d")

func scanDoc(row rowScanner) (*model.Doc, error) {
	var d model.Doc
	var number, formerADR sql.NullInt64
	var issued sql.NullTime
	var owner, createdBy, generatedByTask sql.NullString
	var deletedAt sql.NullTime
	var deletedBy, justification sql.NullString
	if err := row.Scan(&d.ID, &d.Project, &d.Kind, &number, &formerADR, &d.Slug, &d.Title, &d.Body,
		&d.Status, &d.Version, &issued, &owner, &createdBy, &generatedByTask,
		&d.CreatedAt, &d.UpdatedAt,
		&deletedAt, &deletedBy, &justification); err != nil {
		return nil, err
	}
	d.Tombstone = tombstoneFrom(deletedAt, deletedBy, justification)
	d.Number = int(number.Int64)
	d.FormerADR = int(formerADR.Int64)
	if issued.Valid {
		d.Issued = issued.Time.Format(docDateLayout)
	}
	d.Owner = owner.String
	d.CreatedBy = createdBy.String
	d.GeneratedByTask = generatedByTask.String
	d.CreatedAt = d.CreatedAt.UTC()
	d.UpdatedAt = d.UpdatedAt.UTC()
	return &d, nil
}

// getDocTx reads one document inside an open transaction, so a writer can
// return the row it just wrote without a second round trip.
func getDocTx(tx *sql.Tx, id int64) (*model.Doc, error) {
	d, err := scanDoc(tx.QueryRow(`SELECT `+docColumns+` FROM docs WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get doc %d: %w", id, err)
	}
	return d, renderDocs(context.Background(), tx, d)
}

// GetDoc looks up one document by id. Returns ErrNotFound if it does not
// exist. Reviewers and ReviewersAwaiting are populated here and nowhere
// else (WL-359) — see model.Doc's doc comment on both fields for why
// ListDocs leaves them nil.
func (s *Store) GetDoc(ctx context.Context, id int64) (*model.Doc, error) {
	d, err := scanDoc(s.db.QueryRowContext(ctx, `SELECT `+docColumns+` FROM docs WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get doc %d: %w", id, err)
	}
	if err := renderDocs(ctx, s.db, d); err != nil {
		return nil, err
	}
	if d.Reviewers, err = s.docReviewersCtx(ctx, id); err != nil {
		return nil, err
	}
	if d.ReviewersAwaiting, err = s.DocReviewersAwaiting(ctx, id); err != nil {
		return nil, err
	}
	return d, nil
}

// ListDocs returns the matching documents in corpus order: kind, then number
// (plans, which have none, last within their kind), then slug. A spec's Body
// is the stored body, not its rendered text (WL-REQ-1299): no list
// reader uses it, and rendering the corpus on every list would parse every
// spec. Read the text with GetDoc.
func (s *Store) ListDocs(ctx context.Context, f DocFilter) ([]model.Doc, error) {
	// WL-REQ-117: a tombstoned document is out of every list by default.
	where := "deleted_at IS NULL"
	if f.Deleted {
		where = "deleted_at IS NOT NULL"
	}
	var args []any
	for _, c := range []struct {
		column string
		value  string
	}{{"project_id", f.Project}, {"kind", f.Kind}, {"status", f.Status}, {"owner", f.Owner}} {
		if c.value == "" {
			continue
		}
		args = append(args, c.value)
		where += fmt.Sprintf(" AND %s = $%d", c.column, len(args))
	}
	if f.HasNotes {
		where += " AND EXISTS (SELECT 1 FROM review_threads n WHERE n.doc_id = docs.id AND n.review_id IS NULL)"
	}
	if f.HideTerminal && f.Status == "" && !f.Deleted {
		where += " AND status NOT IN ('withdrawn', 'superseded', 'executed')"
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+docColumns+` FROM docs WHERE `+where+
			` ORDER BY project_id, kind, number NULLS LAST, slug`, args...)
	if err != nil {
		return nil, fmt.Errorf("list docs: %w", err)
	}
	docs, err := collectRows(rows, "list docs", byValue(scanDoc))
	if err != nil {
		return nil, err
	}
	return docs, renderDocList(ctx, s.db, docs)
}

// GeneratedDocs returns the live documents taskID wrote (WL-REQ-177), oldest
// first, each with the review tasks minted about it (WL-RULE-179). Empty
// for a task that wrote none.
func (s *Store) GeneratedDocs(ctx context.Context, taskID string) ([]model.TaskGeneratedDoc, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.slug, coalesce(`+docRefSQL("p", "d")+`, d.slug), d.title, d.status
		   FROM docs d JOIN projects p ON p.id = d.project_id
		  WHERE d.generated_by_task = $1 AND d.deleted_at IS NULL
		  ORDER BY d.id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("docs generated by %s: %w", taskID, err)
	}
	out, err := collectRows(rows, "docs generated by "+taskID, func(row rowScanner) (model.TaskGeneratedDoc, error) {
		g := model.TaskGeneratedDoc{Reviews: []model.Task{}}
		err := row.Scan(&g.ID, &g.Slug, &g.Ref, &g.Title, &g.Status)
		return g, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		reviews, err := s.ListTasks(ctx, TaskFilter{AboutDoc: out[i].ID, Kind: "review"})
		if err != nil {
			return nil, err
		}
		out[i].Reviews = append(out[i].Reviews, reviews...)
	}
	return out, nil
}

// scanDocVersionSummary scans one row of ListDocVersions' union: version,
// title, issued, created_at, change, in that order.
func scanDocVersionSummary(row rowScanner) (model.DocVersionSummary, error) {
	var v model.DocVersionSummary
	var issued sql.NullTime
	if err := row.Scan(&v.Version, &v.Title, &issued, &v.CreatedAt, &v.Change); err != nil {
		return model.DocVersionSummary{}, err
	}
	if issued.Valid {
		v.Issued = issued.Time.Format(docDateLayout)
	}
	v.CreatedAt = v.CreatedAt.UTC()
	return v, nil
}

// ListDocVersions returns every version of a document, newest first: its
// current row (docs) and every version it has superseded (doc_versions),
// (WL-REQ-164).
func (s *Store) ListDocVersions(ctx context.Context, id int64) (out []model.DocVersionSummary, err error) {
	defer func() { s.metrics.docOp("list-versions", err) }()

	rows, err := s.db.QueryContext(ctx,
		`WITH v AS (
		     SELECT version, title, issued, updated_at AS at FROM docs WHERE id = $1
		     UNION ALL
		     SELECT version, title, issued, created_at FROM doc_versions WHERE doc_id = $1)
		 SELECT v.version, v.title, v.issued, v.at, coalesce(p.change, 'edit')
		   FROM v LEFT JOIN doc_versions p ON p.doc_id = $1 AND p.version = v.version - 1
		  ORDER BY v.version DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("list versions of doc %d: %w", id, err)
	}
	out, err = collectRows(rows, fmt.Sprintf("list versions of doc %d", id), scanDocVersionSummary)
	return out, err
}

// GetDocVersion returns one version of a document, current or superseded
// (WL-REQ-164): the live docs row when version equals its current version,
// otherwise the matching doc_versions row. ErrNotFound if neither exists.
func (s *Store) GetDocVersion(ctx context.Context, id int64, version int) (out model.DocVersion, err error) {
	defer func() { s.metrics.docOp("get-version", err) }()

	var issued sql.NullTime
	err = s.db.QueryRowContext(ctx,
		`SELECT version, title, body, issued, updated_at FROM docs
		  WHERE id = $1 AND version = $2`, id, version,
	).Scan(&out.Version, &out.Title, &out.Body, &issued, &out.CreatedAt)
	if err == nil {
		out.Doc = id
		if issued.Valid {
			out.Issued = issued.Time.Format(docDateLayout)
		}
		out.CreatedAt = out.CreatedAt.UTC()
		texts, err := arrangedTexts(ctx, s.db, "doc_rules", "x.doc_id = $1", id)
		if err != nil {
			return model.DocVersion{}, err
		}
		out.Body = renderBody(out.Body, texts[id])
		if out.Edges, _, err = s.ListDocEdges(ctx, id); err != nil {
			return model.DocVersion{}, err
		}
		if out.Rules, err = s.docVersionRules(ctx, id, version, false); err != nil {
			return model.DocVersion{}, err
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return model.DocVersion{}, fmt.Errorf("get version %d of doc %d: %w", version, id, err)
	}

	out = model.DocVersion{}
	err = s.db.QueryRowContext(ctx,
		`SELECT title, body, issued, created_at FROM doc_versions
		  WHERE doc_id = $1 AND version = $2`, id, version,
	).Scan(&out.Title, &out.Body, &issued, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.DocVersion{}, fmt.Errorf("doc %d has no version %d: %w", id, version, ErrNotFound)
	}
	if err != nil {
		return model.DocVersion{}, fmt.Errorf("get version %d of doc %d: %w", version, id, err)
	}
	out.Doc = id
	out.Version = version
	if issued.Valid {
		out.Issued = issued.Time.Format(docDateLayout)
	}
	out.CreatedAt = out.CreatedAt.UTC()
	// A past version shows the rule versions it arranged then (WL-REQ-1299),
	// not the ones its rules have moved to since.
	// A draft rule version may have been rewritten since, so only accepted
	// ones are read back; the snapshot body holds the draft text as shown.
	texts, err := arrangedTexts(ctx, s.db, "doc_rule_versions",
		`x.doc_id = $1 AND x.version = $2 AND (x.rule_id IS NULL OR EXISTS (
		     SELECT 1 FROM rules r WHERE r.id = x.rule_id AND (r.version > x.rule_version OR r.status <> 'draft')))`,
		id, version)
	if err != nil {
		return model.DocVersion{}, err
	}
	out.Body = renderBody(out.Body, texts[id])
	if out.Edges, err = s.docEdgeSnapshot(ctx, id, version); err != nil {
		return model.DocVersion{}, err
	}
	if out.Rules, err = s.docVersionRules(ctx, id, version, true); err != nil {
		return model.DocVersion{}, err
	}
	return out, nil
}

// BareSupersededRules returns the withdrawn rules no rule supersedes: WL-REQ-167
// rule 2's bare superseded section, read as a derived query (WL-REQ-167).
// Each rule is reported once, with the first live document arranging it; a
// rule no live document arranges reports an empty Doc. project and kind (the
// arranging document's) both narrow the answer; "" in either does not filter.
//
// Not answered here: rule 2's other branch, a reason text saying why a
// section went away with no successor (WL-150).
func (s *Store) BareSupersededRules(ctx context.Context, project, kind string) ([]model.BareRule, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT rule, doc, anchor, heading FROM (
		     SELECT DISTINCT ON (r.id) p.key AS key, r.number AS number,
		            `+ruleRefSQL("p", "r")+` AS rule,
		            coalesce(`+docRefSQL("dp", "d")+`, '') AS doc,
		            CASE WHEN d.id IS NULL THEN '' ELSE dr.anchor END AS anchor,
		            v.heading AS heading
		       FROM rules r
		       JOIN projects p ON p.id = r.project_id
		       JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		       LEFT JOIN doc_entries dr ON dr.rule_id = r.id
		       LEFT JOIN docs d ON d.id = dr.doc_id AND d.deleted_at IS NULL
		       LEFT JOIN projects dp ON dp.id = d.project_id
		      WHERE r.status = 'withdrawn'
		        AND NOT EXISTS (SELECT 1 FROM rule_edges e
		                         WHERE e.to_rule = r.id AND e.type = 'supersedes')
		        AND ($1 = '' OR r.project_id = $1)
		        AND ($2 = '' OR d.kind = $2)
		      ORDER BY r.id, (d.id IS NULL), d.id, dr.position
		 ) bare
		 ORDER BY key, number`, project, kind)
	if err != nil {
		return nil, fmt.Errorf("list bare superseded rules: %w", err)
	}
	return collectRows(rows, "list bare superseded rules", func(r rowScanner) (model.BareRule, error) {
		var b model.BareRule
		err := r.Scan(&b.Rule, &b.Doc, &b.Anchor, &b.Heading)
		return b, err
	})
}

// appendScan lets scanDoc read a row that carries extra trailing columns: it
// forwards the document's own destinations and appends the caller's. Without
// it every query that joins something onto docs would need its own copy of
// the fourteen-column scan.
type appendScan struct {
	rowScanner
	extra []any
}

func (a appendScan) Scan(dest ...any) error {
	return a.rowScanner.Scan(append(dest, a.extra...)...)
}

// ListDocSections returns a document's sections in document order. A plan
// carries none (WL-REQ-172), which is an empty result rather than an error.
// A section's heading is the one its arranged entry shows, and Pending names
// a newer draft version of its rule (WL-REQ-1298).
func (s *Store) ListDocSections(ctx context.Context, docID int64) ([]model.DocSection, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.anchor, coalesce(s.number,''), coalesce(dr.heading, v.heading, s.heading), s.depth, s.position,
		        s.last_revised_in, s.published, s.patched,
		        CASE WHEN dr.heading IS NOT NULL THEN 'heading' ELSE coalesce(r.kind, '') END,
		        coalesce(`+ruleRefSQL("p", "r")+`, ''),
		        CASE WHEN r.status = 'draft' AND r.version > dr.rule_version THEN r.version ELSE 0 END
		   FROM doc_sections s
		   LEFT JOIN doc_rules dr ON dr.doc_id = s.doc_id AND dr.position = s.position
		   LEFT JOIN rules r ON r.id = dr.rule_id
		   LEFT JOIN projects p ON p.id = r.project_id
		   LEFT JOIN rule_versions v ON v.rule_id = dr.rule_id AND v.version = dr.rule_version
		  WHERE s.doc_id = $1 ORDER BY s.position`, docID)
	if err != nil {
		return nil, fmt.Errorf("list sections of doc %d: %w", docID, err)
	}
	return collectRows(rows, fmt.Sprintf("list sections of doc %d", docID), func(r rowScanner) (model.DocSection, error) {
		var sec model.DocSection
		if err := r.Scan(&sec.Anchor, &sec.Number, &sec.Heading, &sec.Depth,
			&sec.Position, &sec.LastRevisedIn, &sec.Published, &sec.Patched, &sec.Kind,
			&sec.Rule, &sec.Pending); err != nil {
			return model.DocSection{}, err
		}
		return sec, nil
	})
}

// RecordDocEvent wraps RecordEvent for a document mutation, recording
// worklode_doc_operations_total{op,outcome}. op is one of
// create|update|accept|revise|discard|edges|transfer|resolve.
//
// The write functions themselves take a *sql.Tx rather than owning one, so a
// single transaction can host a document mutation and its consequences —
// plan acceptance mints tasks in the same commit (WL-REQ-172). This wrapper is
// where the metric lives because it is the one place every such mutation
// passes through.
func (s *Store) RecordDocEvent(
	ctx context.Context,
	op, source, externalID, typ string,
	payload []byte,
	apply func(tx *sql.Tx, eventID int64) error,
) (id int64, inserted bool, err error) {
	id, inserted, err = s.RecordEvent(ctx, source, externalID, typ, payload, apply)
	s.metrics.docOp(op, err)
	return id, inserted, err
}

// RecordDocOp records one document mutation's outcome
// (worklode_doc_operations_total) for a caller that records its event
// through eventbus.Emit rather than RecordDocEvent — the typed emission
// path of WL-RULE-179, which cannot go through the wrapper because the
// payload needs the event id before the insert. Nil-safe.
func (s *Store) RecordDocOp(op string, err error) { s.metrics.docOp(op, err) }

// DocIRI is a document's subject CURIE as event payloads store it
// (WL-REQ-248), e.g. wlid:doc/spec-worklode-079.
func DocIRI(d model.Doc) string {
	return iri.CURIE(iri.Doc(iri.DocKey(d.Kind, d.Project, d.Number)))
}

// docIRIExpr is DocIRI in SQL, for the resolvers below.
const docIRIExpr = `'wlid:doc/' || kind || '-' || project_id || '-' || lpad(number::text, 3, '0')`

// DocBySubjectIRI resolves an event's wl:subject back to its row.
//
// Reconstructs the IRI in SQL and compares, rather than parsing iri in Go:
// a project id may contain hyphens, so wlid:doc/<kind>-<project>-<nnn> is
// not unambiguously splittable back into its parts.
func (s *Store) DocBySubjectIRI(ctx context.Context, iri string) (*model.Doc, error) {
	d, err := scanDoc(s.db.QueryRowContext(ctx,
		`SELECT `+docColumns+` FROM docs
		  WHERE `+docIRIExpr+` = $1`,
		iri))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("doc with subject %q: %w", iri, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve doc subject %q: %w", iri, err)
	}
	return d, renderDocs(ctx, s.db, d)
}

// DocIDsBySubjectIRI resolves a batch of wl:subject IRIs to row ids in one
// query, for a reader holding a set of them rather than one — the Progress
// stream resolving a poll's worth of events (WL-REQ-1339). Same
// reconstruct-the-IRI-in-SQL comparison as DocBySubjectIRI, for the same
// reason.
//
// An IRI naming no live row is absent from the map rather than an error: the
// caller is reducing events to the ones it can show, not answering a request
// about one document.
func (s *Store) DocIDsBySubjectIRI(ctx context.Context, iris []string) (map[string]int64, error) {
	out := map[string]int64{}
	if len(iris) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+docIRIExpr+`, id FROM docs
		  WHERE `+docIRIExpr+` = ANY($1) AND deleted_at IS NULL`, iris)
	if err != nil {
		return nil, fmt.Errorf("resolve doc subjects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var iri string
		var id int64
		if err := rows.Scan(&iri, &id); err != nil {
			return nil, fmt.Errorf("scan doc subject: %w", err)
		}
		out[iri] = id
	}
	return out, rows.Err()
}

// ListCorpusSections is the cross-corpus section listing `scripts/secindex.py`
// used to write into docs/specs/index.yaml before the file corpus went away
// (WL-REQ-180): every section of every spec and ADR the caller asks for, in
// document order.
//
// project narrows to one project, "" answers over all of them. number
// narrows to one section by its number ("8.2") or its anchor ("sec-8.2"),
// which is the "which document defines §N" question; "" answers over every
// section. Deleted documents are excluded, as everywhere else (WL-REQ-117).
func (s *Store) ListCorpusSections(ctx context.Context, project, number string) ([]model.DocSectionRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.project_id, d.slug, d.kind, coalesce(d.number,0), d.title,
		        sec.anchor, coalesce(sec.number,''), sec.heading, sec.depth,
		        sec.position, sec.last_revised_in, sec.published
		   FROM doc_sections sec
		   JOIN docs d ON d.id = sec.doc_id
		  WHERE d.deleted_at IS NULL
		    AND ($1 = '' OR d.project_id = $1)
		    AND ($2 = '' OR sec.number = $2 OR sec.anchor = $2)
		  ORDER BY d.project_id, d.kind, d.number, sec.position`,
		project, number)
	if err != nil {
		return nil, fmt.Errorf("list corpus sections: %w", err)
	}
	return collectRows(rows, "list corpus sections", func(r rowScanner) (model.DocSectionRow, error) {
		var row model.DocSectionRow
		err := r.Scan(&row.Doc, &row.Project, &row.Slug, &row.DocKind, &row.DocNumber, &row.DocTitle,
			&row.Anchor, &row.Number, &row.Heading, &row.Depth,
			&row.Position, &row.LastRevisedIn, &row.Published)
		return row, err
	})
}

// claimedOpenStates is the SQL list of every state a claim holds short of
// delivery or abandonment — WL-REQ-171's "claimed but unfinished". Derived
// from the state machine (allStates) less the states a task occupies before
// anyone claims it and less deliveredStateSet, so a new mid-flight state
// joins the referrer set without an edit here.
var claimedOpenStates = func() string {
	var quoted []string
	for _, st := range allStates() {
		if st == "draft" || st == "ready" || deliveredStateSet[st] {
			continue
		}
		quoted = append(quoted, "'"+st+"'")
	}
	return strings.Join(quoted, ", ")
}()

// DocSectionReferrers answers WL-REQ-171: which open work points at this
// section, and would therefore have to be told if the section's text
// changed. See docSectionReferrers for what counts.
//
// The answer is about the section, not about who is asking: WL-REQ-171's patch
// gate excludes the plan its own patching task was minted from, which is a
// fact the caller holds and this reader does not.
func (s *Store) DocSectionReferrers(ctx context.Context, docID int64, anchor string) ([]model.DocReferrer, error) {
	return docSectionReferrers(ctx, s.db, docID, anchor)
}

// docSectionReferrers is DocSectionReferrers against any queryer, so the
// WL-REQ-171 patch gate can ask the same question inside the transaction that
// patches the section.
//
// Three parts. An accepted document holding an anchored requires/covers edge
// at the section has written text against it. A rule that amends or
// supersedes the section's rule reads it (WL-REQ-171). A plan is not
// counted as such a document: a plan's claim on a section is the work claimed
// from it, so it enters through its claimed-but-unfinished tasks instead, and
// an accepted covering plan whose tasks are all unclaimed or already delivered
// is WL-REQ-171's stale-marking business rather than a referrer.
func docSectionReferrers(ctx context.Context, q rowQueryer, docID int64, anchor string) ([]model.DocReferrer, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT 'doc' AS kind, coalesce(`+docRefSQL("dp", "d")+`, d.slug) AS ref, e.type AS rel, d.title
		   FROM doc_edges e
		   JOIN docs d ON d.id = e.from_doc
		   JOIN projects dp ON dp.id = d.project_id
		  WHERE e.to_doc = $1 AND e.to_anchor = $2
		    AND e.type IN ('requires','covers')
		    AND d.kind <> 'plan' AND d.status = 'accepted' AND d.deleted_at IS NULL
		  UNION ALL
		 SELECT 'rule', `+ruleRefSQL("p", "r")+`, e.type, v.heading
		   FROM doc_entries dr
		   JOIN rule_edges e ON e.to_rule = dr.rule_id AND e.type IN ('amends','supersedes')
		   JOIN rules r ON r.id = e.from_rule
		   JOIN projects p ON p.id = r.project_id
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE dr.doc_id = $1 AND dr.anchor = $2
		  UNION ALL
		 SELECT DISTINCT 'task', t.id, 'covers', t.title
		   FROM tasks t
		   JOIN docs p ON p.id = t.plan_doc
		    AND p.status = 'accepted' AND p.deleted_at IS NULL
		   JOIN covered_sections e ON e.plan_id = p.id
		    AND e.doc_id = $1 AND e.anchor = $2
		  WHERE t.deleted_at IS NULL AND t.state IN (`+claimedOpenStates+`)
		  ORDER BY kind, ref`,
		docID, anchor)
	if err != nil {
		return nil, fmt.Errorf("doc %d section %s referrers: %w", docID, anchor, err)
	}
	defer rows.Close()

	out := []model.DocReferrer{}
	for rows.Next() {
		var r model.DocReferrer
		if err := rows.Scan(&r.Kind, &r.Ref, &r.Rel, &r.Title); err != nil {
			return nil, fmt.Errorf("scan doc referrer: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
