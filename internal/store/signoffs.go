// signoffs.go holds a deliverable's versions, the sign-offs each version
// needs, and the publish gate that reads them (WL-REQ-124, WL-REQ-1607,
// WL-REQ-1608). A version is what an approval binds to: 'v<n>' is the
// subject_revision of every sign-off of version n. Only a project whose flow
// governs the deliverable has any of this; every other deliverable is
// reported on as before.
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

// namedRevisionSQL resolves raw, a revision ("v3") or an exact ref, to the
// revision of one deliverable's version, the newest when several carry the
// ref. A ref names its content whenever it was submitted, but a number is
// Worklode's only for a version that existed at the moment at: before that,
// whoever said "v3" was counting for themselves. The answer is empty when raw
// is the revision of one version and the ref of another, or the number of a
// later one, because guessing could name content nobody signed off, and NULL
// when raw names nothing.
func namedRevisionSQL(deliverableID, raw, at string) string {
	byNumber := `('v' || dv.n = ` + raw + ` AND dv.created_at <= ` + at + `)`
	byRef := `dv.ref = ` + raw
	return `(SELECT CASE WHEN count(*) = 0 THEN NULL
	                WHEN bool_or(` + byNumber + `) AND bool_or(` + byRef + ` AND 'v' || dv.n <> ` + raw + `) THEN ''
	                ELSE coalesce('v' || max(dv.n) FILTER (WHERE ` + byNumber + ` OR ` + byRef + `), '') END
	   FROM deliverable_versions dv
	  WHERE dv.deliverable_id = ` + deliverableID + `
	    AND (` + byRef + ` OR 'v' || dv.n = ` + raw + `))`
}

// reportedRevisionSQL is the version one artifact_evidence row e reports on.
// A person's report was resolved when it was filed; an emitter's own version
// string is resolved on read and shown as it came when nothing matches. An
// emitter dates its own report, but it cannot have known more than Worklode did
// when the report came in. A clock with whole seconds means any moment of that
// second.
var reportedRevisionSQL = `CASE
	WHEN e.provenance = 'user_reported' AND e.detail->>'revision' <> '' THEN e.detail->>'revision'
	ELSE COALESCE(` + namedRevisionSQL("e.entity_id", "e.version",
	`LEAST(e.occurred_at + CASE WHEN e.occurred_at = date_trunc('second', e.occurred_at)
	                            THEN interval '999999 microseconds' ELSE interval '0' END, (SELECT ev.received_at FROM events ev WHERE ev.id = e.event_id))`) + `, e.version) END`

// PublishGates answers the publish gate for the current version of every
// deliverable of a project, in the flow's order; deliverables the flow does
// not name follow in creation order.
func PublishGates(q queryer, projectID string) ([]model.PublishGate, error) {
	p, err := loadSignOffs(q, projectID)
	if err != nil {
		return nil, err
	}
	gates := make([]model.PublishGate, len(p.deliverables))
	for i, d := range p.deliverables {
		gates[i] = p.gate(d, d.Version)
	}
	return gates, nil
}

// PublishGateFor answers the publish gate for one version of a deliverable:
// a revision or an exact ref, "" for the current version.
func PublishGateFor(q queryer, deliverableID, version string) (*model.PublishGate, error) {
	version = normalizeRef(version)
	var projectID string
	err := q.QueryRowContext(context.Background(), `SELECT project_id FROM deliverables WHERE id = $1`,
		deliverableID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("deliverable %s: %w", deliverableID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("look up deliverable %s: %w", deliverableID, err)
	}
	p, err := loadSignOffs(q, projectID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(p.deliverables, func(d model.Deliverable) bool { return d.ID == deliverableID })
	if i < 0 {
		return nil, fmt.Errorf("deliverable %s: %w", deliverableID, ErrNotFound)
	}
	d := p.deliverables[i]
	if version == "" || !flowGoverns(p.snap, d.Name) {
		g := p.gate(d, cmp.Or(version, d.Version))
		return &g, nil
	}
	revision, problem, err := namedRevision(q, d.ID, version)
	if err != nil {
		return nil, err
	}
	g := p.gate(d, revision)
	if problem != "" {
		g.Version, g.Allowed, g.Published = version, false, false
		g.Reasons, g.SignOffs, g.Impact = []string{problem}, []Approval{}, []model.ImpactQuestion{}
	}
	return &g, nil
}

// namedRevision resolves what a caller calls a version to its revision, or
// says in words why it names none.
func namedRevision(q queryer, deliverableID, version string) (revision, problem string, err error) {
	var named sql.NullString
	if err := q.QueryRowContext(context.Background(), `SELECT `+namedRevisionSQL("$1", "$2", "'infinity'"),
		deliverableID, version).Scan(&named); err != nil {
		return "", "", fmt.Errorf("version %q of %s: %w", version, deliverableID, err)
	}
	switch {
	case !named.Valid:
		return "", fmt.Sprintf("Nobody submitted a version called %q here.", version), nil
	case named.String == "":
		return "", fmt.Sprintf("%q is the number of one version here and the name of another. "+
			"Leave the version out to get the newest one.", version), nil
	}
	return named.String, "", nil
}

// signOffs is everything the publish gate reads about one project.
type signOffs struct {
	snap         *model.ApprovalFlowSnapshot
	closed       bool
	deliverables []model.Deliverable
	approvals    map[string][]Approval // by deliverable, oldest first
	names        map[string]string     // actor id to display name
}

// loadSignOffs reads a project's flow, deliverables and approvals.
func loadSignOffs(q queryer, projectID string) (*signOffs, error) {
	ctx := context.Background()
	what := "sign-offs of project " + projectID
	snap, err := ProjectApprovalFlow(q, projectID)
	if err != nil {
		return nil, err
	}
	p := &signOffs{snap: snap, names: map[string]string{}}
	if err := q.QueryRowContext(ctx, `SELECT closed_at IS NOT NULL FROM projects WHERE id = $1`,
		projectID).Scan(&p.closed); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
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
	slices.SortStableFunc(p.deliverables, func(a, b model.Deliverable) int {
		_, i := flowDeliverable(snap.Flow, a.Name)
		_, j := flowDeliverable(snap.Flow, b.Name)
		return cmp.Compare(i, j)
	})

	rows, err = q.QueryContext(ctx,
		`SELECT `+qualifyColumns(approvalColumns, "a")+`
		   FROM approvals a JOIN deliverables d ON d.id = a.entity_id
		  WHERE a.entity_kind = 'deliverable' AND d.project_id = $1 ORDER BY a.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if p.approvals, err = groupRows(rows, what, func(r rowScanner) (string, Approval, error) {
		a, err := scanApproval(r)
		if err != nil {
			return "", Approval{}, err
		}
		return a.EntityID, *a, nil
	}); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx,
		`SELECT id, coalesce(nullif(display_name, ''), id) FROM actors
		  WHERE id IN (SELECT a.required_actor FROM approvals a JOIN deliverables d ON d.id = a.entity_id
		                WHERE a.entity_kind = 'deliverable' AND d.project_id = $1)`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		p.names[id] = name
	}
	return p, rows.Err()
}

// gate answers for one revision of d. Allowed means: it is the current
// version, every sign-off is given on it, those the flow requires and those
// added by hand, no upstream change waits for an answer, and the project is
// open.
func (p *signOffs) gate(d model.Deliverable, revision string) model.PublishGate {
	g := model.PublishGate{Deliverable: d.ID, Name: d.Name, Version: revision,
		Reasons: []string{}, SignOffs: []Approval{}, Impact: []model.ImpactQuestion{}}
	block := func(format string, args ...any) { g.Reasons = append(g.Reasons, fmt.Sprintf(format, args...)) }

	live := liveDeliverableStates[d.ReportedState]
	if p.closed {
		block("This project is closed.")
	}
	if !flowGoverns(p.snap, d.Name) {
		g.Published, g.Allowed = live, !p.closed
		return g
	}

	lanes := RequirementsForEntity(p.snap.Flow, "deliverable", d.Name)
	given, waiting := p.lanesAt(d, lanes, revision)
	g.SignOffs = nonNil(given)
	for _, a := range p.approvals[d.ID] {
		if a.ReviewKind == "impact" && a.State == "awaiting" &&
			strings.HasPrefix(a.SubjectRevision, revision+"+") {
			g.Impact = append(g.Impact, model.ImpactQuestion{Approval: a})
		}
	}
	switch {
	case d.Version == "":
		block("No version has been submitted yet. Someone in the Crew submits one first.")
		if live {
			block("What is live now was never submitted, so it does not count as published.")
		}
	case revision != d.Version:
		block("%s is not the current version. The current one is %s.", revision, d.Version)
	default:
		g.Reasons = append(g.Reasons, waiting...)
		for _, a := range g.Impact {
			if p.closed {
				block("%s Nobody had said whether the sign-offs of %s still hold when the project closed.", p.upstreamChange(a.Approval), revision)
				continue
			}
			first := ""
			if a.Note == nil {
				first = fmt.Sprintf(" First, whoever submitted %s or the project's lead or deputy writes what that means.", revision)
			}
			block("%s%s Someone who signed off %s has to say whether that still holds.",
				p.upstreamChange(a.Approval), first, revision)
		}
		signedOff := len(waiting) == 0
		liveNow := live && d.ReportedVersion == d.Version
		g.Published = liveNow && signedOff
		if liveNow && !signedOff {
			block("%s is already live without every sign-off, so it does not count as published.", revision)
		}
	}
	g.Allowed = len(g.Reasons) == 0
	return g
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

// addedByHandSQL is addedByHand in a query, for the approvals row n.
const addedByHandSQL = `CASE WHEN n.created_by IS NULL THEN n.entity_kind = 'deliverable'
	ELSE n.created_by <> '` + FlowActorID + `' END`

// lanesAt returns the sign-offs d needs as they stand at one revision, those
// the flow requires and then those added by hand, and what is still missing,
// in words.
func (p *signOffs) lanesAt(d model.Deliverable, lanes []model.ApprovalRequirement, revision string) (rows []Approval, waiting []string) {
	at := slices.DeleteFunc(slices.Clone(p.approvals[d.ID]), func(a Approval) bool {
		return a.ReviewKind == "impact" || a.SubjectRevision != revision
	})
	required := make([]Approval, 0, len(lanes)+len(at))
	for _, l := range lanes {
		i := slices.IndexFunc(at, func(a Approval) bool { return a.Lane == l.Lane })
		if i < 0 {
			required = append(required, Approval{Lane: l.Lane, RequiredRole: &l.Role})
			continue
		}
		rows, required = append(rows, at[i]), append(required, at[i])
		at = slices.Delete(at, i, i+1)
	}
	for _, a := range at {
		if addedByHand(a) {
			rows, required = append(rows, a), append(required, a)
		}
	}
	for _, a := range required {
		who, lane := "somebody", a.Lane
		if lane == "" || model.LaneByHand(lane) {
			lane = "added by hand"
		}
		switch {
		case a.RequiredActor != nil:
			who = cmp.Or(p.names[*a.RequiredActor], *a.RequiredActor)
		case a.RequiredRole != nil:
			who = "the " + strings.ReplaceAll(*a.RequiredRole, "-", " ")
		}
		switch a.State {
		case "approved":
		case "changes_requested":
			waiting = append(waiting, fmt.Sprintf("Changes were asked for by %s (%s).", who, lane))
		case "rejected":
			waiting = append(waiting, fmt.Sprintf("Turned down by %s (%s). Submit a new version.", who, lane))
		default:
			waiting = append(waiting, fmt.Sprintf("Waiting for %s to sign off (%s).", who, lane))
		}
	}
	return rows, waiting
}

// publishedStates is what WL-REQ-120's milestone progress counts, by
// deliverable id: the reported state where the deliverable counts as
// published, "" where it does not. A version that went live without its
// sign-offs is not live to anyone who reads progress.
func (p *signOffs) publishedStates() map[string]string {
	out := make(map[string]string, len(p.deliverables))
	for _, d := range p.deliverables {
		if p.gate(d, d.Version).Published {
			out[d.ID] = d.ReportedState
		}
	}
	return out
}

// upstreamChange says in words what an impact question is about: its
// subject_revision is ImpactRevision's "<revision>+<upstream>@<revision>".
func (p *signOffs) upstreamChange(a Approval) string {
	_, upstream, _ := strings.Cut(a.SubjectRevision, "+")
	id, revision, _ := strings.Cut(upstream, "@")
	for _, d := range p.deliverables {
		if d.ID == id {
			id = d.Name
			break
		}
	}
	return fmt.Sprintf("It is built on %s, which has a new version (%s).", id, revision)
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
// decided ones stay as history and a fresh one opens beside them. Each
// deliverable built directly on this one, whose current version somebody
// signed off, gets the question whether that still holds. Nothing else
// changes.
//
// Only the Crew submits, while the project is open, from the stage the flow
// names, and once everything the deliverable is built on has a version.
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
	if err := requireStageFor(tx, d); err != nil {
		return nil, err
	}
	builtOn, err := builtOnVersions(tx, d)
	if err != nil {
		return nil, err
	}
	if d.current > 0 {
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
	if err := openSignOffs(tx, now, eventID, d); err != nil {
		return nil, err
	}
	return v, askDependents(tx, now, d)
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

// checkVersionInput trims a submission and refuses what cannot identify or
// open the content. A lane bound to a commit needs a full commit hash.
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
	if in.URL != "" {
		// Reviewers click it, so nothing but a web address is stored.
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return in, fmt.Errorf("%w: the link must be a full http or https address", ErrInvalidInput)
		}
	}
	return in, nil
}

// requireStageFor refuses a version before the project reached the stage the
// flow gives the deliverable. A deliverable the flow does not name has none.
func requireStageFor(tx *sql.Tx, d *flowSubject) error {
	fd, _ := flowDeliverable(d.snap.Flow, d.name)
	if fd == nil {
		return nil
	}
	stage, err := currentStage(tx, d.project)
	if err != nil {
		return err
	}
	if slices.Index(model.Stages, stage) >= slices.Index(model.Stages, fd.Stage) {
		return nil
	}
	return fmt.Errorf("%w: %s takes versions once the project is in the %s stage; the project lead starts it",
		ErrProcess, d.name, fd.Stage)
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

// builtOnVersions returns the current version of everything d is built on,
// and refuses when one of them has none.
func builtOnVersions(tx *sql.Tx, d *flowSubject) ([]model.VersionRef, error) {
	out := []model.VersionRef{}
	fd, _ := flowDeliverable(d.snap.Flow, d.name)
	if fd == nil {
		return out, nil
	}
	var missing []string
	for _, name := range fd.BuiltOn {
		ups, err := deliverablesNamed(tx, d.project, name)
		if err != nil {
			return nil, err
		}
		if len(ups) == 0 {
			missing = append(missing, name)
		}
		for _, u := range ups {
			if u.current == 0 {
				missing = append(missing, u.name)
				continue
			}
			out = append(out, model.VersionRef{Deliverable: u.id, Name: u.name, Revision: u.revision()})
		}
	}
	if len(missing) > 0 {
		return nil, plainly(ErrProcess, "%s", nothingToBuildOn(d.name, missing))
	}
	return out, nil
}

// openSignOffs gives every lane of d one open sign-off on its current
// version. The lanes are those the flow requires and any somebody added by
// hand and did not withdraw. d's own open questions about upstream changes are withdrawn: they
// asked about approvals of a version that is no longer current.
func openSignOffs(tx *sql.Tx, now time.Time, eventID int64, d *flowSubject) error {
	rows, err := ListApprovalsForEntity(tx, "deliverable", d.id) // newest first
	if err != nil {
		return err
	}
	newest := map[string]*Approval{} // by lane; an open row wins over a decided one
	for i := range rows {
		a := &rows[i]
		switch {
		case a.ReviewKind == "impact":
			if a.State == "awaiting" {
				if err := withdrawApproval(tx, eventID, a, "a new version was submitted"); err != nil {
					return err
				}
			}
			continue
		case a.SubjectRevision == d.revision():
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
		if !isOpen(a) {
			if gone, err := isWithdrawn(tx, a.ID); err != nil || gone {
				if err != nil {
					return err
				}
				continue
			}
		}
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
	return logWithdrawal(tx, eventID, a, why)
}

// askDependents opens the impact question on every deliverable built
// directly on d whose current version somebody signed off: does that still
// hold on the new version of d? A question about d that is still open moves
// to the new version, so one upstream never asks twice at once.
func askDependents(tx *sql.Tx, now time.Time, d *flowSubject) error {
	for _, m := range d.snap.Flow.Milestones {
		for _, fd := range m.Deliverables {
			if !slices.ContainsFunc(fd.BuiltOn, func(n string) bool { return strings.EqualFold(n, d.name) }) {
				continue
			}
			deps, err := deliverablesNamed(tx, d.project, fd.Name)
			if err != nil {
				return err
			}
			for _, dep := range deps {
				if err := askDependent(tx, now, d, &dep); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func askDependent(tx *sql.Tx, now time.Time, d, dep *flowSubject) error {
	if dep.current == 0 {
		return nil
	}
	question := ImpactRevision(dep.revision(), d.id, d.revision())
	rows, err := ListApprovalsForEntity(tx, "deliverable", dep.id)
	if err != nil {
		return err
	}
	signedOff := false
	for _, a := range rows {
		if a.ReviewKind != "impact" {
			signedOff = signedOff || a.State == "approved" && a.SubjectRevision == dep.revision()
			continue
		}
		if a.State != "awaiting" || !strings.HasPrefix(a.SubjectRevision, dep.revision()+"+"+d.id+"@") {
			continue
		}
		// The note answered what the earlier version meant.
		if err := deleteInlineRefs(tx, model.NodeKindApproval, strconv.FormatInt(a.ID, 10)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE approvals SET subject_revision = $2, note = NULL WHERE id = $1`,
			a.ID, question); err != nil {
			return fmt.Errorf("move impact question %d to %s: %w", a.ID, question, err)
		}
		return nil
	}
	if !signedOff {
		return nil
	}
	if _, err := tx.Exec(
		`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, state, review_kind, created_at, created_by)
		 VALUES ('deliverable', $1, $2, '', 'awaiting', 'impact', $3, $4)`,
		dep.id, question, now.UTC(), FlowActorID); err != nil {
		return fmt.Errorf("ask %s about %s: %w", dep.id, question, err)
	}
	return nil
}

// versionRules are the rules on deciding one deliverable's version.
type versionRules struct {
	current string // the revision up for sign-off, "" before the first
	closed  bool   // the project is closed
	// approvedAs holds the role each sign-off the decider gave on the current
	// version asked for, "" where it asked for none.
	approvedAs []string
}

// mayDecide refuses what the path does not allow on a deliverable's version:
// anything in a closed project, a decision by an agent, one on a version that
// is no longer current, one owed by somebody else, or an answer to an impact
// question by someone whose approval is not at stake. CheckDecision itself
// refuses the wrong role and the version's submitter.
func (v *versionRules) mayDecide(a *Approval, actorID string, groups []string, humanSession bool) error {
	about, _, _ := strings.Cut(a.SubjectRevision, "+")
	switch {
	case v.closed:
		return ErrProjectClosed
	case !humanSession:
		return fmt.Errorf("%w: a person signs off a version, never an agent or a service", ErrForbidden)
	case about != v.current:
		return ErrStaleRevision
	case a.ReviewKind != "impact":
		if a.RequiredActor != nil && *a.RequiredActor != actorID {
			return ErrNotNamedReviewer
		}
		return nil
	case a.State != "awaiting":
		return ErrApprovalResolved
	}
	if v.atStake(groups) {
		return nil
	}
	return ErrNotPriorApprover
}

// atStake reports whether the decider signed the current version off in a role
// they still hold.
func (v *versionRules) atStake(groups []string) bool {
	return slices.ContainsFunc(v.approvedAs, func(role string) bool { return QualifiedForRole(&role, groups) })
}

// reopenSignOffs is what a prior approver's "no, it does not hold" does: the
// deliverable's own approved sign-offs on that version open again. Its other
// open questions are withdrawn, since the approvals they asked about are
// gone and the new review covers them.
func reopenSignOffs(tx *sql.Tx, impact *Approval, in DecideInput) error {
	revision, _, _ := strings.Cut(impact.SubjectRevision, "+")
	rows, err := ListApprovalsForEntity(tx, impact.EntityKind, impact.EntityID)
	if err != nil {
		return err
	}
	for _, a := range rows {
		switch {
		case a.ID == impact.ID:
		case a.ReviewKind == "impact" && a.State == "awaiting":
			if err := withdrawApproval(tx, in.EventID, &a, "the sign-offs were reopened"); err != nil {
				return err
			}
		case a.ReviewKind != "impact" && a.State == "approved" && a.SubjectRevision == revision:
			if _, err := tx.Exec(
				`UPDATE approvals SET state = 'awaiting', resolving_actor = NULL, resolved_at = NULL,
				   decision_note = NULL, exception_authorized_by = NULL WHERE id = $1`, a.ID); err != nil {
				return fmt.Errorf("reopen approval %d: %w", a.ID, err)
			}
			if err := LogChange(tx, a.EntityKind, a.EntityID, in.EventID, map[string]any{
				"field": "approval", "old": "approved", "new": "awaiting", "approval": a.ID, "lane": a.Lane,
				"was_decided_by": a.ResolvingActor,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// reportedRevision is the version a person's report is about: the one they
// name, else the newest. Calling it published or updated needs the publish
// gate, and the refusal says what is missing.
func reportedRevision(tx *sql.Tx, d *flowSubject, state, version string) (string, error) {
	if !liveDeliverableStates[state] {
		if version == "" {
			return d.revision(), nil
		}
		revision, problem, err := namedRevision(tx, d.id, version)
		if err == nil && problem != "" {
			err = fmt.Errorf("%w: %s", ErrInvalidInput, problem)
		}
		return revision, err
	}
	g, err := PublishGateFor(tx, d.id, version)
	if err != nil {
		return "", err
	}
	if !g.Allowed {
		return "", fmt.Errorf("%w: %s cannot be reported as published. %s",
			ErrProcess, d.name, strings.Join(g.Reasons, " "))
	}
	return g.Version, nil
}

// versionAnEmitterMeant is the version an emitter's unnamed "it is live" is
// about, or "" when that cannot be known: the version current at that moment,
// if it was the only one or had every sign-off by then. An open version never
// counts, because what went live may be the one before. A report that comes in
// late is judged by its own moment: what was signed off since says nothing
// about it.
func versionAnEmitterMeant(tx *sql.Tx, deliverableID string, at time.Time) (string, error) {
	submitted := at
	if at.Nanosecond() == 0 {
		// A clock that has whole seconds means any moment of this one
		submitted = at.Add(time.Second - time.Microsecond)
	}
	var current sql.NullString
	var versions int
	if err := tx.QueryRow(
		`SELECT 'v' || max(n), count(*)
		   FROM deliverable_versions WHERE deliverable_id = $1 AND created_at <= $2`,
		deliverableID, submitted).Scan(&current, &versions); err != nil {
		return "", fmt.Errorf("versions of %s: %w", deliverableID, err)
	}
	if current.String == "" || versions == 1 {
		return current.String, nil
	}
	var projectID, name string
	if err := tx.QueryRow(`SELECT project_id, name FROM deliverables WHERE id = $1`, deliverableID).
		Scan(&projectID, &name); err != nil {
		return "", fmt.Errorf("look up deliverable %s: %w", deliverableID, err)
	}
	p, err := loadSignOffs(tx, projectID)
	if err != nil {
		return "", err
	}
	if p.snap == nil {
		return "", nil
	}
	then := p.approvals[deliverableID][:0]
	for _, a := range p.approvals[deliverableID] {
		if a.ResolvedAt == nil || a.ResolvedAt.After(at) {
			a.State = "awaiting"
		}
		if !(addedByHand(a) && a.CreatedAt.After(at)) {
			then = append(then, a)
		}
	}
	p.approvals[deliverableID] = then
	_, waiting := p.lanesAt(model.Deliverable{ID: deliverableID},
		RequirementsForEntity(p.snap.Flow, "deliverable", name), current.String)
	if len(waiting) > 0 {
		return "", nil
	}
	return current.String, nil
}

// adhocApprovalRevision is the revision an approval filed by hand binds to
// (WL-REQ-124), and the refusal of one that would stand in for a sign-off the
// process requires: an editorial lane on a task, a lane the flow demands of a
// deliverable, a version nobody can have seen, or a reviewer who does not
// exist or could never give it. What the approval is about stays locked.
func adhocApprovalRevision(tx *sql.Tx, entityKind, entityID, lane, reviewer, asked string) (string, error) {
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
				err = checkReviewer(tx, "actor", reviewer, true)
			}
			return d.revision(), err
		}
	}
	if err := lockSubject(tx, entityKind, entityID); err != nil {
		return "", err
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
		err = checkReviewer(tx, "actor", reviewer, false)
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

// PublishGate is PublishGateFor read from one snapshot, so the answer was
// true at one moment even while versions and decisions keep arriving.
func (s *Store) PublishGate(ctx context.Context, deliverableID, version string) (*model.PublishGate, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	g, err := PublishGateFor(tx, deliverableID, version)
	if err != nil {
		return nil, err
	}
	return g, explainGate(tx, g)
}
