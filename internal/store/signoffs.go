// signoffs.go holds a deliverable's versions and the sign-offs each version
// needs (WL-REQ-124, WL-REQ-1607). A version is what an approval binds to:
// 'v<n>' is the subject_revision of every sign-off of version n. Only a
// project whose flow governs the deliverable has any of this.
//
// Every writer here locks the project row, then the deliverable, then its
// approvals, so a new version and a decision on the old one cannot pass each
// other.

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// requireOpenProject locks the project row and refuses a closed project with
// ErrProjectClosed. The lock leaves room for the key-share locks other
// inserts take on the row, so filing a task never waits on a sign-off.
func requireOpenProject(tx *sql.Tx, projectID string) error {
	var closed bool
	err := tx.QueryRow(`SELECT closed_at IS NOT NULL FROM projects WHERE id = $1 FOR NO KEY UPDATE`,
		projectID).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("lock project %s: %w", projectID, err)
	}
	if closed {
		return ErrProjectClosed
	}
	return nil
}

// flowGoverns reports whether snap decides how versions of the deliverable
// called name are signed off: the flow lays out the project's deliverables,
// or it demands a sign-off of this one.
func flowGoverns(snap *model.ApprovalFlowSnapshot, name string) bool {
	return snap != nil && (len(snap.Flow.Milestones) > 0 ||
		len(RequirementsForEntity(snap.Flow, "deliverable", name)) > 0)
}

// flowDeliverable finds what a flow says about the deliverable called name,
// and its place in the flow's order; nil when the flow does not name it.
func flowDeliverable(f model.ApprovalFlow, name string) (*model.FlowDeliverable, int) {
	i := 0
	for _, m := range f.Milestones {
		for _, d := range m.Deliverables {
			if strings.EqualFold(d.Name, name) {
				return &d, i
			}
			i++
		}
	}
	return nil, i
}

// flowPieceNamed says which of the pieces a project's flow lays out is called
// name, whatever its case, and which deliverable of the project already is that
// piece; empty when there is none. The stages count each piece by its name and
// nobody can remove one, so a second would block the project for good. The
// caller holds the project's lock.
func flowPieceNamed(tx *sql.Tx, projectID, name string) (piece, deliverable string, err error) {
	snap, err := ProjectApprovalFlow(tx, projectID)
	if err != nil || snap == nil {
		return "", "", err
	}
	fd, _ := flowDeliverable(snap.Flow, name)
	if fd == nil {
		return "", "", nil
	}
	have, err := deliverablesNamed(tx, projectID, fd.Name)
	if err != nil || len(have) == 0 {
		return "", "", err
	}
	return fd.Name, have[0].id, nil
}

// flowSubject is one deliverable whose project's flow governs it, read under
// the project's and the deliverable's locks.
type flowSubject struct {
	id, name, project string
	snap              *model.ApprovalFlowSnapshot
	lanes             []model.ApprovalRequirement
	current           int // newest version, 0 when nothing was submitted
}

// revision is what an approval of the current version binds to, "" while
// nothing was submitted.
func (d *flowSubject) revision() string {
	if d.current == 0 {
		return ""
	}
	return revisionName(d.current)
}

// lockFlowDeliverable locks a deliverable for a write the flow governs:
// the project row first, refusing a closed project, then the deliverable. It
// returns nil, having locked nothing, when no flow governs the deliverable,
// and ErrNotFound when it does not exist.
func lockFlowDeliverable(tx *sql.Tx, id string) (*flowSubject, error) {
	d := flowSubject{id: id}
	err := tx.QueryRow(`SELECT project_id, name FROM deliverables WHERE id = $1`, id).Scan(&d.project, &d.name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("deliverable %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("look up deliverable %s: %w", id, err)
	}
	if d.snap, err = ProjectApprovalFlow(tx, d.project); err != nil {
		return nil, err
	}
	if !flowGoverns(d.snap, d.name) {
		return nil, nil
	}
	if err := requireOpenProject(tx, d.project); err != nil {
		return nil, err
	}
	if err := lockRow(tx, "deliverables", id); err != nil {
		return nil, err
	}
	// Read again under the locks: another flow may have been applied, or
	// another version submitted, while this waited for them.
	if d.snap, err = ProjectApprovalFlow(tx, d.project); err != nil {
		return nil, err
	}
	if !flowGoverns(d.snap, d.name) {
		return nil, nil
	}
	d.lanes = RequirementsForEntity(d.snap.Flow, "deliverable", d.name)
	if err := tx.QueryRow(`SELECT coalesce(max(n), 0) FROM deliverable_versions WHERE deliverable_id = $1`,
		id).Scan(&d.current); err != nil {
		return nil, fmt.Errorf("current version of %s: %w", id, err)
	}
	return &d, nil
}

// revisionName renders version n as approvals name it.
func revisionName(n int) string { return fmt.Sprintf("v%d", n) }

// signOffs is a project's review flow, its deliverables, and every sign-off
// on them.
type signOffs struct {
	snap         *model.ApprovalFlowSnapshot
	deliverables []model.Deliverable
	approvals    map[string][]Approval // by deliverable, oldest first
}

// loadSignOffs reads a project's flow, deliverables and approvals.
func loadSignOffs(q queryer, projectID string) (*signOffs, error) {
	ctx := context.Background()
	what := "sign-offs of project " + projectID
	snap, err := ProjectApprovalFlow(q, projectID)
	if err != nil {
		return nil, err
	}
	p := &signOffs{snap: snap}
	rows, err := q.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+`
		  WHERE project_id = $1 ORDER BY created_at, length(id), id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if p.deliverables, err = collectRows(rows, what, byValue(scanDeliverable)); err != nil {
		return nil, err
	}
	if snap == nil {
		return p, nil
	}

	rows, err = q.QueryContext(ctx,
		`SELECT `+approvalColumnsA+`
		   FROM approvals a JOIN deliverables d ON d.id = a.entity_id
		  WHERE a.entity_kind = 'deliverable' AND d.project_id = $1 ORDER BY a.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	p.approvals, err = groupRows(rows, what, func(r rowScanner) (string, Approval, error) {
		a, err := scanApproval(r)
		if err != nil {
			return "", Approval{}, err
		}
		return a.EntityID, *a, nil
	})
	return p, err
}

// addedByHand reports whether somebody asked for a sign-off by hand
// (WL-REQ-1607). A flow's own rows carry its actor, also when a later flow
// drops their lane, and those of the GitHub ingest and of a reviewer list name
// nobody. A deliverable's row that names nobody predates the column.
func addedByHand(a Approval) bool {
	if a.CreatedBy == nil {
		return a.EntityKind == "deliverable"
	}
	return *a.CreatedBy != FlowActorID
}

// signedOffAt reports whether d has every sign-off it needs at one revision:
// those the flow requires and those added by hand.
func (p *signOffs) signedOffAt(d model.Deliverable, revision string) bool {
	at := slices.DeleteFunc(slices.Clone(p.approvals[d.ID]), func(a Approval) bool {
		return a.ReviewKind == "impact" || a.SubjectRevision != revision
	})
	for _, l := range RequirementsForEntity(p.snap.Flow, "deliverable", d.Name) {
		if !slices.ContainsFunc(at, func(a Approval) bool { return a.Lane == l.Lane && a.State == "approved" }) {
			return false
		}
	}
	return !slices.ContainsFunc(at, func(a Approval) bool { return addedByHand(a) && a.State != "approved" })
}

// revisionIsCommit is the ApprovalRequirement.Revision that binds a lane to a
// commit: the version must be a full commit hash.
const revisionIsCommit = "commit"

// commitHashLen is the length of a full git commit hash.
const commitHashLen = 40

// isCommitHash reports whether s is a full commit hash in lower case.
func isCommitHash(s string) bool {
	return len(s) == commitHashLen && strings.Trim(s, "0123456789abcdef") == ""
}

// normalizeRef trims a ref and writes a full commit hash in lower case, so
// one commit has one spelling.
func normalizeRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if lower := strings.ToLower(ref); isCommitHash(lower) {
		return lower
	}
	return ref
}

// Field bounds of a submitted version, in runes. They keep a stray paste out
// of the database, as a deliverable's own bounds do.
const (
	maxVersionRef  = 500
	maxVersionURL  = 2000
	maxVersionNote = 4000
)

// SubmitVersion records a new version of a deliverable and opens every
// sign-off on it (WL-REQ-124). Sign-offs still open move to the new version;
// decided ones stay as history and a fresh one opens beside them. Nothing
// else changes.
//
// Only the Crew submits, while the project is open, and a first version once
// everything the deliverable is built on has a version whose sign-offs are
// complete (WL-REQ-1994).
func SubmitVersion(tx *sql.Tx, now time.Time, eventID int64, deliverableID, actorID string,
	in model.SubmitVersionInput) (*model.DeliverableVersion, error) {
	d, err := lockFlowDeliverable(tx, deliverableID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, fmt.Errorf("%w: this project follows no review flow for %s, so there is no version to sign off; report its state instead",
			ErrProcess, deliverableID)
	}
	if err := requireCrew(tx, d.project, actorID); err != nil {
		return nil, err
	}
	if in, err = checkVersionInput(d.lanes, in); err != nil {
		return nil, err
	}
	builtOn, err := builtOnVersions(tx, d)
	if err != nil {
		return nil, err
	}
	if d.current == 0 {
		if err := requireBuiltOn(tx, d); err != nil {
			return nil, err
		}
	} else {
		var ref string
		if err := tx.QueryRow(`SELECT ref FROM deliverable_versions WHERE deliverable_id = $1 AND n = $2`,
			d.id, d.current).Scan(&ref); err != nil {
			return nil, fmt.Errorf("current version of %s: %w", d.id, err)
		}
		if ref == in.Ref {
			return nil, fmt.Errorf("%w: %s is already the current version of %s (%s)",
				ErrProcess, in.Ref, d.name, d.revision())
		}
	}

	v := &model.DeliverableVersion{Deliverable: d.id, N: d.current + 1, Revision: revisionName(d.current + 1),
		Ref: in.Ref, URL: in.URL, Note: in.Note, CreatedBy: actorID,
		CreatedAt: now.UTC().Truncate(time.Microsecond), BuiltOn: builtOn}
	if _, err := tx.Exec(
		`INSERT INTO deliverable_versions (deliverable_id, n, ref, url, note, created_by, created_at, event_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		v.Deliverable, v.N, v.Ref, v.URL, v.Note, v.CreatedBy, v.CreatedAt, eventID); err != nil {
		return nil, fmt.Errorf("insert %s of %s: %w", v.Revision, d.id, err)
	}
	d.current = v.N
	refs := make([]GovernedRef, len(builtOn))
	for i, b := range builtOn {
		refs[i] = GovernedRef{Kind: "deliverable", ID: b.Deliverable, Revision: b.Revision}
	}
	if err := InsertGovernedRefs(tx, now, &actorID, "deliverable", d.id, v.Revision, refs); err != nil {
		return nil, err
	}
	return v, openSignOffs(tx, now, eventID, d)
}

// requireCrew refuses anyone who is not in the project's Crew.
func requireCrew(tx *sql.Tx, projectID, actorID string) error {
	member, err := inCrew(tx, projectID, actorID)
	if err != nil {
		return err
	}
	if !member {
		return fmt.Errorf("%w: only the project's Crew submits versions; ask the lead to add you", ErrForbidden)
	}
	return nil
}

// checkVersionInput trims a submission and refuses one that does not say which
// version it is and where to open it. A lane bound to a commit needs a full
// commit hash.
func checkVersionInput(lanes []model.ApprovalRequirement, in model.SubmitVersionInput) (model.SubmitVersionInput, error) {
	in.Ref, in.URL = normalizeRef(in.Ref), strings.TrimSpace(in.URL)
	in.Note = model.Markdown(strings.TrimSpace(string(in.Note)))
	byCommit := slices.ContainsFunc(lanes, func(l model.ApprovalRequirement) bool { return l.Revision == revisionIsCommit })
	switch {
	case in.Ref == "":
		return in, fmt.Errorf("%w: say which version this is, by commit hash, version name or fingerprint", ErrInvalidInput)
	case byCommit && !isCommitHash(in.Ref):
		return in, fmt.Errorf("%w: give the full commit hash, 40 characters; branch names and short hashes can change meaning", ErrInvalidInput)
	case utf8.RuneCountInString(in.Ref) > maxVersionRef:
		return in, fmt.Errorf("%w: the version name is too long", ErrInvalidInput)
	case utf8.RuneCountInString(in.URL) > maxVersionURL:
		return in, fmt.Errorf("%w: the link is too long", ErrInvalidInput)
	case utf8.RuneCountInString(string(in.Note)) > maxVersionNote:
		return in, fmt.Errorf("%w: the note is too long", ErrInvalidInput)
	}
	// Everybody who signs the version off opens it there (WL-REQ-1994).
	if in.URL == "" {
		return in, fmt.Errorf("%w: give the address where people can open this version, starting with https://", ErrInvalidInput)
	}
	if u, err := url.Parse(in.URL); err != nil || u.Scheme != "https" || u.Host == "" {
		return in, fmt.Errorf("%w: the address must be a full one that starts with https://", ErrInvalidInput)
	}
	return in, nil
}

// deliverablesNamed lists a project's deliverables called name, with their
// newest version, 0 for none.
func deliverablesNamed(tx *sql.Tx, projectID, name string) ([]flowSubject, error) {
	rows, err := tx.Query(
		`SELECT d.id, d.name, (SELECT coalesce(max(n), 0) FROM deliverable_versions WHERE deliverable_id = d.id)
		   FROM deliverables d WHERE d.project_id = $1 AND lower(d.name) = lower($2) ORDER BY d.id`, projectID, name)
	if err != nil {
		return nil, fmt.Errorf("deliverables called %q: %w", name, err)
	}
	return collectRows(rows, "deliverables called "+name, func(r rowScanner) (flowSubject, error) {
		d := flowSubject{project: projectID}
		err := r.Scan(&d.id, &d.name, &d.current)
		return d, err
	})
}

// requireBuiltOn refuses the first version of d while something it is built on
// is not signed off.
func requireBuiltOn(tx *sql.Tx, d *flowSubject) error {
	fd, _ := flowDeliverable(d.snap.Flow, d.name)
	if fd == nil {
		return nil
	}
	b, err := loadBuiltOn(tx, d.project)
	if err != nil {
		return err
	}
	if waits := b.firstVersionWaits(fd); waits != "" {
		return plainly(ErrProcess, "%s", waits)
	}
	return nil
}

// builtOnVersions returns the current version of everything d is built on.
func builtOnVersions(tx *sql.Tx, d *flowSubject) ([]model.VersionRef, error) {
	out := []model.VersionRef{}
	fd, _ := flowDeliverable(d.snap.Flow, d.name)
	if fd == nil {
		return out, nil
	}
	for _, name := range fd.BuiltOn {
		ups, err := deliverablesNamed(tx, d.project, name)
		if err != nil {
			return nil, err
		}
		for _, u := range ups {
			if u.current > 0 {
				out = append(out, model.VersionRef{Deliverable: u.id, Name: u.name, Revision: u.revision()})
			}
		}
	}
	return out, nil
}

// openSignOffs gives every lane of d one open sign-off on its current
// version. The lanes are those the flow requires and any somebody added by
// hand.
func openSignOffs(tx *sql.Tx, now time.Time, eventID int64, d *flowSubject) error {
	rows, err := ListApprovalsForEntity(tx, "deliverable", d.id) // newest first
	if err != nil {
		return err
	}
	newest := map[string]*Approval{} // by lane; an open row wins over a decided one
	for i := range rows {
		a := &rows[i]
		if a.SubjectRevision == d.revision() {
			// Filed before this version existed, so nobody can have seen it.
			// The row stays as history under a revision nothing will claim.
			a.SubjectRevision = fmt.Sprintf("%s (filed before it was submitted, %d)", a.SubjectRevision, a.ID)
			if _, err := tx.Exec(`UPDATE approvals SET subject_revision = $2 WHERE id = $1`,
				a.ID, a.SubjectRevision); err != nil {
				return fmt.Errorf("retire approval %d: %w", a.ID, err)
			}
		}
		if have := newest[a.Lane]; have == nil {
			newest[a.Lane] = a
		} else if isOpen(a) {
			if isOpen(have) {
				if err := withdrawApproval(tx, eventID, a, "the lane has a newer open sign-off"); err != nil {
					return err
				}
				continue
			}
			newest[a.Lane] = a
		}
	}

	worklode := FlowActorID
	open := func(lane string, role, actor, createdBy *string) error {
		if a := newest[lane]; a != nil && isOpen(a) {
			if _, err := tx.Exec(
				`UPDATE approvals SET subject_revision = $2, required_role = $3, required_actor = $4, state = 'awaiting',
				   resolving_actor = NULL, resolved_at = NULL, decision_note = NULL, exception_authorized_by = NULL
				 WHERE id = $1`, a.ID, d.revision(), role, actor); err != nil {
				return fmt.Errorf("move approval %d to %s: %w", a.ID, d.revision(), err)
			}
			return nil
		}
		_, err := InsertAwaitingApproval(tx, now, "deliverable", d.id, d.revision(), lane, role, actor, createdBy)
		return err
	}
	for _, l := range d.lanes {
		role, actor := laneRequirement(*d.snap, l)
		if err := open(l.Lane, role, actor, &worklode); err != nil {
			return err
		}
		delete(newest, l.Lane)
	}
	for lane, a := range newest {
		if err := open(lane, a.RequiredRole, a.RequiredActor, a.CreatedBy); err != nil {
			return err
		}
	}
	return nil
}

// isOpen reports whether a sign-off still waits for its final decision.
func isOpen(a *Approval) bool { return a.State == "awaiting" || a.State == "changes_requested" }

// laneRequirement says who owes a lane: the reviewer the project named, else
// anyone holding the lane's role. Naming one replaces the role: re-demanding
// the group would refuse a reviewer the project named on purpose.
func laneRequirement(snap model.ApprovalFlowSnapshot, l model.ApprovalRequirement) (role, actor *string) {
	if a := snap.Reviewers[l.Lane]; a != "" {
		return nil, &a
	}
	return &l.Role, nil
}

// withdrawApproval deletes an open question nobody needs to answer any more,
// and logs why on the entity it was about.
func withdrawApproval(tx *sql.Tx, eventID int64, a *Approval, why string) error {
	if err := deleteInlineRefs(tx, model.NodeKindApproval, strconv.FormatInt(a.ID, 10)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM approvals WHERE id = $1`, a.ID); err != nil {
		return fmt.Errorf("withdraw approval %d: %w", a.ID, err)
	}
	return LogChange(tx, a.EntityKind, a.EntityID, eventID, map[string]any{
		"field": "approval", "op": "withdraw", "old": a.SubjectRevision, "new": why, "approval": a.ID, "lane": a.Lane,
	})
}

// versionRules are the rules on deciding one deliverable's version.
type versionRules struct {
	current string // the revision up for sign-off, "" before the first
	closed  bool   // the project is closed
}

// mayDecide refuses what the path does not allow on a deliverable's version:
// anything in a closed project, a decision by an agent, one on a version that
// is no longer current, or one owed by somebody else. CheckDecision itself
// refuses the wrong role and the version's submitter.
func (v *versionRules) mayDecide(a *Approval, actorID string, groups []string, humanSession bool) error {
	switch {
	case v.closed:
		return ErrProjectClosed
	case !humanSession:
		return fmt.Errorf("%w: a person signs off a version, never an agent or a service", ErrForbidden)
	case a.SubjectRevision != v.current:
		return ErrStaleRevision
	case a.RequiredActor != nil && *a.RequiredActor != actorID:
		return ErrNotNamedReviewer
	}
	return nil
}

// AdhocApprovalRevision is the revision an approval filed by hand binds to
// (WL-REQ-124), and the refusal of one that would stand in for a sign-off the
// process requires: an editorial lane on a task, a lane the flow demands of a
// deliverable, a version nobody can have seen, or a reviewer who does not
// exist or could never give it.
func AdhocApprovalRevision(tx *sql.Tx, entityKind, entityID, lane, reviewer, asked string) (string, error) {
	if entityKind == "task" && strings.HasPrefix(lane, "editorial/") {
		return "", fmt.Errorf("%w: editorial sign-offs open when an idea passes Gate 2, never by hand", ErrProcess)
	}
	if entityKind == "deliverable" {
		d, err := lockFlowDeliverable(tx, entityID)
		if err != nil {
			return "", err
		}
		if d != nil {
			if slices.ContainsFunc(d.lanes, func(l model.ApprovalRequirement) bool { return strings.EqualFold(l.Lane, lane) }) {
				return "", fmt.Errorf("%w: the project's review flow already asks for the %s sign-off on %s",
					ErrProcess, lane, d.name)
			}
			if asked != "" && asked != d.revision() {
				return "", fmt.Errorf("%w: %s is not the current version of %s", ErrProcess, asked, d.name)
			}
			if reviewer != "" {
				err = checkNamedReviewer(tx, "actor", reviewer, true)
			}
			return d.revision(), err
		}
	}
	revision, err := DefaultSubjectRevision(tx, entityKind, entityID)
	if err != nil {
		return "", err
	}
	if entityKind == "pr" {
		// So asking again finds a sign-off from before it had its own lane.
		if _, err := lockReviews(tx, entityKind, entityID); err != nil {
			return "", err
		}
	}
	if reviewer != "" {
		err = checkNamedReviewer(tx, "actor", reviewer, false)
	}
	return cmp.Or(asked, revision), err
}

// ListDeliverableVersions returns a deliverable's versions, newest first,
// each with what it was built on. ErrNotFound for an unknown deliverable.
func (s *Store) ListDeliverableVersions(ctx context.Context, deliverableID string) ([]model.DeliverableVersion, error) {
	what := "versions of " + deliverableID
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deliverables WHERE id = $1)`,
		deliverableID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if !exists {
		return nil, fmt.Errorf("deliverable %s: %w", deliverableID, ErrNotFound)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT dv.n, dv.ref, dv.url, dv.note, coalesce(dv.created_by, ''), dv.created_at,
		        e.to_id, coalesce(u.name, '')
		   FROM deliverable_versions dv
		   LEFT JOIN entity_edges e ON e.from_kind = 'deliverable' AND e.from_id = dv.deliverable_id || '@v' || dv.n
		        AND e.rel = 'references_revision' AND e.to_kind = 'deliverable'
		   LEFT JOIN deliverables u ON u.id = split_part(e.to_id, '@', 1)
		  WHERE dv.deliverable_id = $1 ORDER BY dv.n DESC, e.to_id`, deliverableID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := []model.DeliverableVersion{}
	for rows.Next() {
		v := model.DeliverableVersion{Deliverable: deliverableID, BuiltOn: []model.VersionRef{}}
		var upstream sql.NullString
		var name string
		if err := rows.Scan(&v.N, &v.Ref, &v.URL, &v.Note, &v.CreatedBy, &v.CreatedAt, &upstream, &name); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		v.Revision, v.CreatedAt = revisionName(v.N), v.CreatedAt.UTC()
		if n := len(out); n == 0 || out[n-1].N != v.N {
			out = append(out, v)
		}
		if upstream.Valid {
			id, revision, _ := strings.Cut(upstream.String, "@")
			last := &out[len(out)-1]
			last.BuiltOn = append(last.BuiltOn, model.VersionRef{Deliverable: id, Name: name, Revision: revision})
		}
	}
	return out, rows.Err()
}
