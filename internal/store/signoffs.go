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
	"slices"
	"strings"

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
		return fmt.Errorf("%w: you can still read everything in it, but nothing changes any more",
			ErrProjectClosed)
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

// revisionName renders version n as approvals name it.
func revisionName(n int) string { return fmt.Sprintf("v%d", n) }

// namedRevisionSQL resolves raw, a revision ("v3") or an exact ref, to the
// revision of one deliverable's version, the newest when several carry the
// ref. It is ” when raw is the revision of one version and the ref of
// another, because guessing could name content nobody signed off, and NULL
// when raw names nothing.
func namedRevisionSQL(deliverableID, raw string) string {
	return `(SELECT CASE WHEN bool_or('v' || dv.n = ` + raw + `)
	                 AND bool_or(dv.ref = ` + raw + ` AND 'v' || dv.n <> ` + raw + `)
	                THEN '' ELSE 'v' || max(dv.n) END
	   FROM deliverable_versions dv
	  WHERE dv.deliverable_id = ` + deliverableID + `
	    AND (dv.ref = ` + raw + ` OR 'v' || dv.n = ` + raw + `))`
}

// reportedRevisionSQL is the version one artifact_evidence row e reports on.
// A person's report was resolved when it was filed; an emitter's own version
// string is resolved on read and shown as it came when nothing matches.
var reportedRevisionSQL = `CASE
	WHEN e.provenance = 'user_reported' AND e.detail->>'revision' <> '' THEN e.detail->>'revision'
	ELSE COALESCE(` + namedRevisionSQL("e.entity_id", "e.version") + `, e.version) END`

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
	var projectID, revision string
	err := q.QueryRowContext(context.Background(),
		`SELECT d.project_id, CASE WHEN $2 = '' THEN '' ELSE COALESCE(`+namedRevisionSQL("d.id", "$2")+`, '-') END
		   FROM deliverables d WHERE d.id = $1`,
		deliverableID, version).Scan(&projectID, &revision)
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
	if version == "" {
		revision = d.Version
	}
	g := p.gate(d, revision)
	if version == "" {
		return &g, nil
	}
	switch {
	case !flowGoverns(p.snap, d.Name):
		g.Version = version
	case revision == "-":
		g.Version = version
		g.Reasons = []string{fmt.Sprintf("Nobody submitted a version called %q here.", version)}
	case revision == "":
		g.Version = version
		g.Reasons = []string{fmt.Sprintf(
			"%q is the number of one version here and the name of another. Ask again without a version to get the newest one.", version)}
	}
	return &g, nil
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
// version, every sign-off the flow requires is given on it, no upstream
// change waits for an answer, and the project is open.
func (p *signOffs) gate(d model.Deliverable, revision string) model.PublishGate {
	g := model.PublishGate{Deliverable: d.ID, Name: d.Name, Version: revision,
		Reasons: []string{}, SignOffs: []Approval{}, Impact: []Approval{}}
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
			g.Impact = append(g.Impact, a)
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
			block("%s Someone who signed off %s has to say whether that still holds.",
				p.upstreamChange(a), revision)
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

// lanesAt returns the sign-offs the flow requires of d as they stand at one
// revision, and what is still missing, in words.
func (p *signOffs) lanesAt(d model.Deliverable, lanes []model.ApprovalRequirement, revision string) (rows []Approval, waiting []string) {
	for _, l := range lanes {
		i := slices.IndexFunc(p.approvals[d.ID], func(a Approval) bool {
			return a.ReviewKind != "impact" && a.Lane == l.Lane && a.SubjectRevision == revision
		})
		who, state := "the "+strings.ReplaceAll(l.Role, "-", " "), "awaiting"
		if i >= 0 {
			a := p.approvals[d.ID][i]
			rows, state = append(rows, a), a.State
			if a.RequiredActor != nil {
				who = cmp.Or(p.names[*a.RequiredActor], *a.RequiredActor)
			}
		}
		switch state {
		case "approved":
		case "changes_requested":
			waiting = append(waiting, fmt.Sprintf("Changes were asked for by %s (%s).", who, l.Lane))
		case "rejected":
			waiting = append(waiting, fmt.Sprintf("Turned down by %s (%s). Submit a new version.", who, l.Lane))
		default:
			waiting = append(waiting, fmt.Sprintf("Waiting for %s to sign off (%s).", who, l.Lane))
		}
	}
	return rows, waiting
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
