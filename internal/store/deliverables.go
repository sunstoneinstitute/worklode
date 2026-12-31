// deliverables.go implements WL-RULE-121's deliverable: a declared,
// checkable output of a project (a datapackage, a report PDF, a CMS post).
// It is a first-class entity, not a task kind — it cannot be claimed, worked,
// or closed — and it stores no state, because WL-RULE-121 makes deliverable state
// something emitters and probers report, never something a human asserts by
// closing a task. Only the three descriptive fields WL-RULE-121 gives a custom
// deliverable (name, description, optional URL) live in the row; the artifact
// address it is verified by is a declaration (see artifactevidence.go), and
// the state reported against that address is joined on read.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// DeliverableInput carries the fields for declaring a new deliverable.
type DeliverableInput struct {
	ProjectID   string
	Name        string
	Description string
	URL         string
	// Artifact is the address the deliverable is verified by (WL-RULE-121), or
	// "" when it declares none. It is not stored on the row: it becomes an
	// artifact_declarations entry, which is what the catalog ingest routes on.
	Artifact string
	// Label mints the project-scoped worklode.deliverable selector instead of
	// declaring an artifact address (WL-RULE-121).
	Label     bool
	CreatedBy string
	// MilestoneID attaches the deliverable to a milestone in the same
	// project at declaration time (WL-REQ-120), "" for none.
	MilestoneID string
}

// deliverableSeqKind is the deliverable's row key in project_entity_seq and
// the type segment of its id (WL-REQ-122's COW-DEL-3).
const deliverableSeqKind = refkind.DEL

// deliverableColumns is the deliverables table's own column list, in insert
// and scan order. milestone_id (migration 0062) is last, append-only, so a
// positional scan elsewhere is unaffected by its addition.
const deliverableColumns = `id, project_id, name, description, url, created_by, created_at, updated_at, milestone_id`

// deliverableSelect is what a read projects: the stored columns, then the
// declared artifact address and the newest state reported about that address.
// The last two are joined, never stored — WL-RULE-121 keeps deliverable state a
// reported fact, so the row itself has nothing to say about it.
const deliverableSelect = deliverableColumns + `,
	COALESCE(decl.selector, ''), COALESCE(decl.artifact_uri, ''),
	COALESCE(ev.state, ''), COALESCE(ev.provenance, ''), ev.occurred_at,
	COALESCE(ver.newest, ''), COALESCE(ev.revision, '')`

// deliverableFrom pairs the table with the declared address and the latest
// evidence filed against that same address. The two LATERALs are chained on
// purpose: artifact_declarations is unique per (kind, id, artifact_uri), so a
// deliverable can hold more than one declaration, and evidence picked without
// correlating on decl.artifact_uri could pair one address with a state
// reported about another. The projection shows the first declaration by id and
// only what was reported about it.
//
// Latest is by the emitter's own clock with id as the tiebreak: a fact
// reported late about an earlier moment does not displace a newer one. This is
// the only reader of artifact_evidence.
//
// The evidence correlation coalesces the declaration to the empty string, so a
// deliverable that declares no address still shows what a person reported
// about it (WL-RULE-121): ReportDeliverableState files against the empty address
// in that case. For a deliverable that does declare one the COALESCE is the
// identity, so the address it reports on is unchanged.
//
// ev.revision is the submitted version that report names (reportedRevisionSQL),
// ver.newest the version now up for sign-off.
var deliverableFrom = `FROM deliverables
	LEFT JOIN LATERAL (
	    SELECT ad.selector, ad.artifact_uri FROM artifact_declarations ad
	     WHERE ad.entity_kind = 'deliverable' AND ad.entity_id = deliverables.id
	     ORDER BY ad.id LIMIT 1
	) decl ON true
	LEFT JOIN LATERAL (
	    SELECT e.state, e.provenance, e.occurred_at, e.url AS reported_url,
	           ` + reportedRevisionSQL + ` AS revision
	      FROM artifact_evidence e
	     WHERE e.entity_kind = 'deliverable' AND e.entity_id = deliverables.id
	       AND e.artifact_uri = COALESCE(decl.artifact_uri, '')
	     ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1
	) ev ON true
	LEFT JOIN LATERAL (
	    SELECT 'v' || max(dv.n) AS newest FROM deliverable_versions dv
	     WHERE dv.deliverable_id = deliverables.id
	) ver ON true`

// CreateDeliverable allocates the next <KEY>-DEL-<n> id from the project's
// DEL counter and inserts the deliverable inside the given transaction. Like
// CreateTask it is meant to be called from a RecordEvent apply callback with
// the store's clock as now. An unknown project is ErrNotFound and a blank
// name is ErrInvalidInput — both checked before the id is allocated, so a
// rejected input never burns an ordinal. A non-empty MilestoneID is checked
// the same way UpdateTaskFields checks a task's milestone (WL-REQ-120): it must
// name a milestone in the same project, or the create is ErrInvalidInput —
// also checked before the ordinal is allocated. A second deliverable with the
// name of one the project's flow lays out is refused: see flowPieceNamed.
func CreateDeliverable(tx *sql.Tx, now time.Time, in DeliverableInput) (*model.Deliverable, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, &FieldError{Field: "name", Msg: "A name is required."}
	}
	artifact := strings.TrimSpace(in.Artifact)
	if in.Label && artifact != "" {
		return nil, &FieldError{Field: "artifact", Msg: "Declare an artifact address or a label, not both."}
	}
	milestoneID := strings.TrimSpace(in.MilestoneID)
	if err := requireOpenProject(tx, in.ProjectID); err != nil {
		return nil, err
	}

	var key string
	projectQuery := `SELECT key FROM projects WHERE id = $1`
	if in.Label {
		// The project row serializes label minting before the duplicate check:
		// two creators of the same title cannot both clear that check and then
		// allocate distinct deliverable ordinals.
		projectQuery += ` FOR UPDATE`
	}
	if err := tx.QueryRow(projectQuery, in.ProjectID).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("project %s: %w", in.ProjectID, ErrNotFound)
		}
		return nil, fmt.Errorf("look up project %s: %w", in.ProjectID, err)
	}
	if piece, other, err := flowPieceNamed(tx, in.ProjectID, name); err != nil {
		return nil, err
	} else if other != "" {
		return nil, &FieldError{Field: "name", Msg: fmt.Sprintf("This project already has its %s, %s. Choose another name.", piece, other)}
	}

	if milestoneID != "" {
		var milestoneProject string
		if err := tx.QueryRow(`SELECT project_id FROM milestones WHERE id = $1`, milestoneID).
			Scan(&milestoneProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &FieldError{Field: "milestone", Msg: fmt.Sprintf("There is no milestone %s.", milestoneID)}
			}
			return nil, fmt.Errorf("look up milestone %s: %w", milestoneID, err)
		}
		if milestoneProject != in.ProjectID {
			return nil, &FieldError{Field: "milestone", Msg: fmt.Sprintf("Milestone %s is in project %s, not in %s.",
				milestoneID, milestoneProject, in.ProjectID)}
		}
	}

	label := ""
	if in.Label {
		label = "worklode.deliverable=" + key + "/" + SlugifyTitle(name)
		var exists bool
		if err := tx.QueryRow(
			`SELECT EXISTS (
				SELECT 1 FROM artifact_declarations ad
				JOIN deliverables d ON d.id = ad.entity_id
				WHERE ad.entity_kind = 'deliverable' AND ad.selector = 'label'
				  AND ad.artifact_uri = $1 AND d.project_id = $2
			)`, label, in.ProjectID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("check label %s: %w", label, err)
		}
		if exists {
			// The label is minted from the name, so the name is what to change
			return nil, &FieldError{Field: "name", Msg: fmt.Sprintf("This project already has a deliverable with the label %s. Choose another name.", label)}
		}
	}

	// The upsert both creates the counter row on a project's first
	// deliverable (next = 2, ordinal 1) and advances it afterwards, holding
	// the row lock for the rest of the transaction so two concurrent creates
	// cannot draw the same ordinal.
	var n int64
	if err := tx.QueryRow(
		`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, 2)
		 ON CONFLICT (project_id, kind) DO UPDATE SET next = project_entity_seq.next + 1
		 RETURNING next - 1`,
		in.ProjectID, deliverableSeqKind,
	).Scan(&n); err != nil {
		return nil, fmt.Errorf("allocate deliverable id: %w", err)
	}
	id := fmt.Sprintf("%s-%s-%d", key, deliverableSeqKind, n)

	ts := now.UTC().Truncate(time.Second)
	var createdBy sql.NullString
	if in.CreatedBy != "" {
		createdBy = sql.NullString{String: in.CreatedBy, Valid: true}
	}
	d := &model.Deliverable{
		ID:          id,
		Project:     in.ProjectID,
		Name:        name,
		Description: model.Markdown(strings.TrimSpace(in.Description)),
		URL:         strings.TrimSpace(in.URL),
		CreatedBy:   in.CreatedBy,
		CreatedAt:   ts,
		UpdatedAt:   ts,
		Artifact:    artifact,
		Label:       label,
		Milestone:   milestoneID,
	}
	var milestoneVal sql.NullString
	if milestoneID != "" {
		milestoneVal = sql.NullString{String: milestoneID, Valid: true}
	}
	if _, err := tx.Exec(
		`INSERT INTO deliverables (`+deliverableColumns+`)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		d.ID, d.Project, d.Name, d.Description, d.URL, createdBy, d.CreatedAt, d.UpdatedAt, milestoneVal,
	); err != nil {
		return nil, fmt.Errorf("insert deliverable %s: %w", id, err)
	}
	if d.Artifact != "" {
		if err := DeclareArtifact(tx, now, "deliverable", d.ID, "address", d.Artifact); err != nil {
			return nil, err
		}
	}
	if d.Label != "" {
		if err := DeclareArtifact(tx, now, "deliverable", d.ID, "label", d.Label); err != nil {
			return nil, err
		}
	}
	return d, deriveNodeRefs(tx, "deliverable", d.ID, nil)
}

// scanDeliverable reads one row selected with deliverableSelect. It is the
// single scan point for both readers, so neither can drift on the projection.
func scanDeliverable(row rowScanner) (*model.Deliverable, error) {
	var d model.Deliverable
	var createdBy, milestone sql.NullString
	var selector, key string
	var reportedAt sql.NullTime
	if err := row.Scan(&d.ID, &d.Project, &d.Name, &d.Description, &d.URL,
		&createdBy, &d.CreatedAt, &d.UpdatedAt, &milestone,
		&selector, &key, &d.ReportedState, &d.ReportedProvenance, &reportedAt,
		&d.Version, &d.ReportedVersion); err != nil {
		return nil, err
	}
	d.CreatedBy = createdBy.String
	d.Milestone = milestone.String
	if selector == "label" {
		d.Label = key
	} else {
		d.Artifact = key
	}
	if reportedAt.Valid {
		t := reportedAt.Time
		d.ReportedAt = &t
	}
	return &d, nil
}

// ListDeliverables returns a project's declared deliverables in declaration
// order. An unknown project yields an empty slice, not an error — callers
// that need the project to exist (every current one) load it first.
func (s *Store) ListDeliverables(ctx context.Context, projectID string) ([]model.Deliverable, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+`
		 WHERE project_id = $1 ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list deliverables for %s: %w", projectID, err)
	}
	out, err := collectRows(rows, fmt.Sprintf("list deliverables for %s", projectID), byValue(scanDeliverable))
	if err != nil {
		return nil, err
	}
	return nonNil(out), nil
}

// GetDeliverable looks up one deliverable by id. Returns ErrNotFound if it
// does not exist.
func (s *Store) GetDeliverable(ctx context.Context, id string) (*model.Deliverable, error) {
	d, err := scanDeliverable(s.db.QueryRowContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+` WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		if to, ok := s.renamedTo(ctx, "deliverable", id); ok {
			return s.GetDeliverable(ctx, to)
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deliverable %s: %w", id, err)
	}
	return d, nil
}

// ReportDeliverableState files a user-reported evidence row against the
// deliverable's first declaration (the projection's rule: lowest declaration
// id), or against an empty artifact_uri when it declares none — a state change
// with no address still has a subject, and that is the entity itself
// (WL-RULE-121). Provenance is user_reported unconditionally: this path
// records what a person claims, never an observed fact, and the projection
// carries that distinction to every reader.
//
// Where the project's flow governs the deliverable, a report is about one
// submitted version, the newest when version is "", and calling it published
// or updated needs the publish gate (WL-REQ-1608): ErrProcess says what is
// missing. Elsewhere version is kept as given.
//
// state must be one of model.ArtifactStates, checked here so a caller's typo
// is ErrInvalidInput rather than a CHECK violation reaching mapStoreErr's 500.
// An unknown deliverable is ErrNotFound. Redelivery-safe by way of
// InsertArtifactEvidence's (entity, artifact, event) conflict key.
func ReportDeliverableState(tx *sql.Tx, eventID int64, now time.Time,
	deliverableID, state, version, source, actorID, note string) error {
	if !slices.Contains(model.ArtifactStates, state) {
		return fmt.Errorf("state %q must be one of %s: %w",
			state, strings.Join(model.ArtifactStates, ", "), ErrInvalidInput)
	}
	version = normalizeRef(version)
	governed, err := lockFlowDeliverable(tx, deliverableID)
	if err != nil {
		return err
	}
	detailFields := map[string]string{"actor": actorID, "note": note}
	if governed != nil {
		if version, err = reportedRevision(tx, governed, state, version); err != nil {
			return err
		}
		detailFields["revision"] = version
	}
	var artifact string
	if err := tx.QueryRow(
		`SELECT COALESCE((
		     SELECT ad.artifact_uri FROM artifact_declarations ad
		      WHERE ad.entity_kind = 'deliverable' AND ad.entity_id = d.id
		      ORDER BY ad.id LIMIT 1), '')
		   FROM deliverables d WHERE d.id = $1`, deliverableID).Scan(&artifact); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("deliverable %s: %w", deliverableID, ErrNotFound)
		}
		return fmt.Errorf("look up deliverable %s: %w", deliverableID, err)
	}
	detail, err := json.Marshal(detailFields)
	if err != nil {
		return fmt.Errorf("encode report detail for %s: %w", deliverableID, err)
	}
	_, err = InsertArtifactEvidence(tx, eventID, model.ArtifactEvidence{
		EntityKind: "deliverable",
		EntityID:   deliverableID,
		Artifact:   artifact,
		Source:     source,
		State:      state,
		Provenance: "user_reported",
		Version:    version,
		Detail:     detail,
		OccurredAt: now,
	})
	return err
}

// SetDeliverableMilestone reparents one deliverable ("" detaches) inside
// the given transaction. Same-project containment per WL-REQ-122; bumps
// updated_at. A deliverable the project's review flow created stays where the
// flow put it (ErrProcess). Callers reach it through RecordEvent with event type
// "deliverable.updated".
func SetDeliverableMilestone(tx *sql.Tx, now time.Time, id, milestoneID string) error {
	var deliverableProject, current string
	if err := tx.QueryRow(`SELECT project_id, coalesce(milestone_id, '') FROM deliverables WHERE id = $1`, id).
		Scan(&deliverableProject, &current); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("deliverable %s: %w", id, ErrNotFound)
		}
		return fmt.Errorf("look up deliverable %s: %w", id, err)
	}
	if err := requireOpenProject(tx, deliverableProject); err != nil {
		return err
	}
	if milestoneID != current {
		if err := keepFlowPiece(tx, "deliverables", id); err != nil {
			return err
		}
	}

	var milestoneVal sql.NullString
	if milestoneID != "" {
		var milestoneProject string
		if err := tx.QueryRow(`SELECT project_id FROM milestones WHERE id = $1`, milestoneID).
			Scan(&milestoneProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("unknown milestone %s: %w", milestoneID, ErrInvalidInput)
			}
			return fmt.Errorf("look up milestone %s: %w", milestoneID, err)
		}
		if milestoneProject != deliverableProject {
			return fmt.Errorf("cross-project milestone %s (%s) for deliverable %s (%s): %w",
				milestoneID, milestoneProject, id, deliverableProject, ErrInvalidInput)
		}
		milestoneVal = sql.NullString{String: milestoneID, Valid: true}
	}

	if _, err := tx.Exec(`UPDATE deliverables SET milestone_id = $1, updated_at = $2 WHERE id = $3`,
		milestoneVal, now.UTC(), id); err != nil {
		return fmt.Errorf("set milestone for deliverable %s: %w", id, err)
	}
	return nil
}

// DeleteDeliverable removes one deliverable and the rows that exist only to
// describe it, inside the given transaction. It is the cascade arm of
// DeleteMilestone and has no other caller yet; a standalone `lode deliverable
// delete` would use it unchanged.
//
// Two kinds of row hang off a deliverable, and they are not the same kind of
// fact. Its reported states (artifact_evidence, WL-RULE-121) and its references
// (entity_edges, WL-REQ-122) describe the deliverable and say nothing once it is
// gone, so they go with it — no surface can remove either on its own. Its
// versions and approvals (WL-REQ-124) are a governance record about a
// revision that was reviewed; deleting one is a decision this function will
// not take silently, so a deliverable carrying either is refused instead,
// naming them.
//
// The event log keeps the deliverable's whole history either way (WL-REQ-77);
// what goes is the row and the projections read off it.
func DeleteDeliverable(tx *sql.Tx, id string) error {
	ctx := context.Background()

	var approvals int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM approvals WHERE entity_kind = 'deliverable' AND entity_id = $1`, id,
	).Scan(&approvals); err != nil {
		return fmt.Errorf("count approvals of deliverable %s: %w", id, err)
	}
	if approvals > 0 {
		return fmt.Errorf(
			"deliverable %s carries %d approval(s), which are a governance record and are not deleted here: %w",
			id, approvals, ErrInvalidInput)
	}

	var versions int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM deliverable_versions WHERE deliverable_id = $1`, id).Scan(&versions); err != nil {
		return fmt.Errorf("count versions of deliverable %s: %w", id, err)
	}
	if versions > 0 {
		return fmt.Errorf("deliverable %s has %d submitted version(s), which are a governance record and are not deleted here: %w",
			id, versions, ErrInvalidInput)
	}

	for _, q := range []struct{ what, stmt string }{
		{"reported states", `DELETE FROM artifact_evidence WHERE entity_kind = 'deliverable' AND entity_id = $1`},
		{"inbound references", `DELETE FROM entity_edges WHERE to_kind = 'deliverable' AND to_id = $1`},
		{"outbound references", `DELETE FROM entity_edges WHERE from_kind = 'deliverable' AND from_id = $1`},
	} {
		if _, err := tx.ExecContext(ctx, q.stmt, id); err != nil {
			return fmt.Errorf("delete %s of deliverable %s: %w", q.what, id, err)
		}
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM deliverables WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete deliverable %s: %w", id, err)
	}
	if err := requireOneAffected(res, "delete deliverable "+id,
		fmt.Errorf("deliverable %s: %w", id, ErrNotFound)); err != nil {
		return err
	}
	return deleteInlineRefs(tx, "deliverable", id)
}
