// approvalimpact.go holds who says what an upstream change means for a thing
// that was already approved (WL-REQ-124, WL-RULE-1447): the downstream owner
// writes the note first, and a prior approver decides after it.

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// noteOwnersColumn reads the people behind an impact review, for noteRulesFor:
// whoever wrote the thing under review (the submitter of a deliverable's
// current version, a document's owner), then the lead and the deputy of its
// project. It needs approvalEntityJoins and p, the project.
var noteOwnersColumn = `CASE WHEN a.review_kind = 'impact' THEN (
		     SELECT coalesce(jsonb_agg(jsonb_build_object('actor', act.id, 'name', coalesce(nullif(act.display_name, ''), act.id),
		                                         'on_crew', crew.held > 0)
		                      ORDER BY own.wrote DESC, crew.lead DESC, act.id), '[]')
		       FROM actors act
		       CROSS JOIN LATERAL (
		           SELECT coalesce(act.id = coalesce(d.owner, ` + deliverableAuthor("del") + `, tk.created_by), false)
		               OR coalesce(pr.author <> '' AND lower(act.github_username) = lower(pr.author), false) AS wrote) own
		       CROSS JOIN LATERAL (
		           SELECT count(*) AS held, coalesce(bool_or(pp.is_lead), false) AS lead,
		                  coalesce(bool_or(pp.is_deputy), false) AS deputy
		             FROM project_participants pp WHERE pp.project_id = p.id AND pp.actor_id = act.id) crew
		      WHERE act.kind = 'human' AND (own.wrote OR crew.lead OR crew.deputy)) END`

// noteRules say who may write the note on one impact review, read for one
// actor. Nil, for a row deleted before they were read, knows nobody.
type noteRules struct {
	actor    string
	governed bool // a flow governs the deliverable under review
	owners   []noteOwner
}

// noteOwner is one person who may write the note.
type noteOwner struct {
	Actor  string `json:"actor"`
	Name   string `json:"name"`
	OnCrew bool   `json:"on_crew"`
}

// noteRulesFor decodes noteOwnersColumn, nil on a row that is no impact
// review. The author of a version that a flow governs counts only while on the
// Crew; other work need not have a Crew.
func noteRulesFor(actor string, raw []byte, governed bool) (*noteRules, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	n := noteRules{actor: actor, governed: governed}
	if err := json.Unmarshal(raw, &n.owners); err != nil {
		return nil, fmt.Errorf("decode who may write an impact note: %w", err)
	}
	n.owners = slices.DeleteFunc(n.owners, func(p noteOwner) bool { return governed && !p.OnCrew })
	return &n, nil
}

// writers names the people who may write the note, for a refusal.
func (n *noteRules) writers() string {
	if n == nil {
		n = &noteRules{}
	}
	names := make([]string, len(n.owners))
	for i, p := range n.owners {
		names[i] = p.Name
	}
	switch {
	case len(names) > 0:
		return anyOf(names)
	case n.governed:
		return "the project's lead or deputy"
	}
	return "somebody who knows this work"
}

// anyOf lists names as people say it: "Ada, Bob or Eve".
func anyOf(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " or " + names[last]
}

// owned reports whether the actor is one of the people the note is for.
func (n *noteRules) owned() bool {
	return n != nil && slices.ContainsFunc(n.owners, func(p noteOwner) bool { return p.Actor == n.actor })
}

// anybodys reports whether the note is left to anyone: no flow governs the
// work, and it has neither a known author nor a lead.
func (n *noteRules) anybodys() bool { return n == nil || len(n.owners) == 0 && !n.governed }

// noted reports whether an impact review says what the change means.
func noted(a *Approval) bool { return a.Note != nil && strings.TrimSpace(string(*a.Note)) != "" }

// ImpactWaitsOn says whose turn an open impact review is, for the actor f was
// read for: theirs, or anybody's. Before the note it is the turn of whoever may
// write it, and then of whoever gave the approval that is in question. One that
// was open when its project closed is nobody's any more.
func ImpactWaitsOn(a *Approval, f DecisionFacts, groups []string) (theirs, anybodys bool) {
	v, governed := f.governed.(*versionRules)
	switch {
	case governed && v.closed:
		return false, true
	case !noted(a):
		return f.note.owned(), f.note.anybodys()
	case governed:
		return v.atStake(groups), false
	}
	return f.PriorApprover, false
}

// mayWrite refuses the note to anyone but the owners. Work that no flow
// governs and that has neither a known author nor a lead leaves it to anyone,
// or its question could never be answered.
func (n *noteRules) mayWrite() error {
	if n.owned() || n.anybodys() {
		return nil
	}
	whose := "whoever wrote what is under review, the project's lead and the deputy"
	if n.governed {
		whose = "whoever submitted the current version, the project's lead and the deputy, while they are on the Crew"
	}
	return plainly(ErrForbidden, "Only %s can write what this change means. That is for %s.", n.writers(), whose)
}

// required refuses a decision before somebody wrote what the change means.
func (n *noteRules) required(a *Approval) error {
	if noted(a) {
		return nil
	}
	return plainly(ErrProcess, "Nobody has written yet what this change means. This can be decided once %s has done that.", n.writers())
}

// CheckImpactNote is CheckDecision for the note on an impact review: the
// review is open (ErrApprovalResolved), so is the project of a deliverable a
// flow governs (ErrProjectClosed), and the actor is an owner of what it is
// about (ErrForbidden).
func CheckImpactNote(a *Approval, f DecisionFacts) error {
	if a.State != "awaiting" && a.State != "changes_requested" {
		return ErrApprovalResolved
	}
	if v, ok := f.governed.(*versionRules); ok && v.closed {
		return ErrProjectClosed
	}
	return f.note.mayWrite()
}

// NoteSHA256 is the hash of the note on a, of the empty text while there is
// none, as the note's next writer sends it back.
func NoteSHA256(a *Approval) string { return TextSHA256(string(deref(a.Note))) }

// CheckNoteSeen refuses a note whose writer has not read what is there now: the
// question is about a newer change than in.Revision, or the note is another one
// than in.NoteSHA256 is the hash of. The same words again replace nothing, so
// they pass. The locks are SetImpactNote's, which the caller calls next, in the
// same transaction. An in that names neither is not checked.
func CheckNoteSeen(tx *sql.Tx, id int64, in model.ApprovalNoteInput) error {
	if in.Revision == "" && in.NoteSHA256 == "" {
		return nil
	}
	a, err := lockImpactReview(tx, id)
	if err != nil {
		return err
	}
	note := deref(a.Note)
	switch {
	case in.Revision != "" && in.Revision != a.SubjectRevision:
		return &ChangedError{Act: "recorded", What: a.EntityID, Why: "there was another change after you read about this one"}
	case note != in.Note && !sameSHA(in.NoteSHA256, string(note)):
		return &ChangedError{Act: "recorded", What: a.EntityID, Why: "somebody wrote or changed this note after you read it"}
	}
	return nil
}

// lockImpactReview locks what impact review id is about and then the review,
// and returns it. ErrNotFound; ErrInvalidInput on an ordinary review row.
func lockImpactReview(tx *sql.Tx, id int64) (*Approval, error) {
	// A closed project is CheckImpactNote's to refuse, as in DecideApproval.
	if err := lockApprovalSubject(tx, id); err != nil && !errors.Is(err, ErrProjectClosed) {
		return nil, err
	}
	a, err := scanApproval(tx.QueryRow(`SELECT `+approvalColumns+` FROM approvals WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load approval %d: %w", id, err)
	}
	if a.ReviewKind != "impact" {
		return nil, fmt.Errorf("%w: approval %d is not an impact review", ErrInvalidInput, id)
	}
	return a, nil
}

// openQuestions words every impact question on the publish gates of one
// project, each as a sentence without its full stop: what changed under which
// deliverable, and who says whether its sign-offs still hold.
func openQuestions(ctx context.Context, q queryer, gates []model.PublishGate) ([]string, error) {
	var ids []int64
	var who []string
	called := map[string]string{}
	for _, g := range gates {
		called[g.Deliverable] = g.Name
		for _, i := range g.Impact {
			ids = append(ids, i.ID)
		}
		for _, a := range g.SignOffs {
			if a.State == "approved" && a.ResolvingActor != nil {
				who = append(who, *a.ResolvingActor)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	facts, err := decisionFacts(ctx, q, "", ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id, coalesce(nullif(display_name, ''), id) FROM actors WHERE id = ANY($1)`, who)
	if err != nil {
		return nil, fmt.Errorf("who signed off: %w", err)
	}
	names, err := groupRows(rows, "who signed off", func(r rowScanner) (id, name string, err error) {
		err = r.Scan(&id, &name)
		return id, name, err
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range gates {
		var approvers []string
		for _, a := range g.SignOffs {
			if a.State == "approved" && a.ResolvingActor != nil && !slices.Contains(approvers, names[*a.ResolvingActor][0]) {
				approvers = append(approvers, names[*a.ResolvingActor][0])
			}
		}
		for _, i := range g.Impact {
			_, upstream, revision := splitImpactRevision(i.SubjectRevision)
			s := fmt.Sprintf("%s has an open question: do its sign-offs still hold now that %s has a new version (%s)? ",
				g.Name, cmp.Or(called[upstream], upstream), revision)
			if !noted(&i.Approval) {
				s += "First, " + facts[i.ID].note.writers() + " writes what that changes, then "
			}
			out = append(out, s+anyOf(approvers)+" answers it")
		}
	}
	return out, nil
}

// SetImpactNote records actorID's note on an open impact review: what the
// upstream change means for this entity. It replaces an earlier note, until a
// prior approver decides; CheckNoteSeen keeps one its writer has not read.
// CheckImpactNote says who may; ErrInvalidInput on an
// ordinary review row or an empty note.
func SetImpactNote(tx *sql.Tx, id int64, actorID, note string) error {
	a, err := lockImpactReview(tx, id)
	if err != nil {
		return err
	}
	facts, err := decisionFacts(context.Background(), tx, actorID, []int64{id})
	if err != nil {
		return err
	}
	if err := CheckImpactNote(a, facts[id]); err != nil {
		return err
	}
	if strings.TrimSpace(note) == "" {
		return fmt.Errorf("%w: an impact note needs text", ErrInvalidInput)
	}
	derive, err := refsBefore(tx, model.NodeKindApproval, strconv.FormatInt(id, 10))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE approvals SET note = $1 WHERE id = $2`, note, id); err != nil {
		return fmt.Errorf("set impact note on approval %d: %w", id, err)
	}
	return derive()
}
