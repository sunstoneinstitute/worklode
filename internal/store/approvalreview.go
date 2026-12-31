// approvalreview.go carries a verdict given in a pull request review on GitHub
// over to the approvals that wait for it (WL-REQ-118, WL-REQ-124).

package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// GroupsFreshFor is how old the last sync of somebody's groups may be before
// they no longer show that this person holds a role (WL-REQ-1608).
const GroupsFreshFor = 24 * time.Hour

// GroupsFresh reports whether a's groups were synced recently enough.
func GroupsFresh(a *Actor, now time.Time) bool {
	return a.GroupsSyncedAt != nil && now.Sub(*a.GroupsSyncedAt) <= GroupsFreshFor
}

// PRReview is one review that decides something: State is approved or
// changes_requested, Login the reviewer's GitHub account and Commit the commit
// they read, "" when the report does not say.
type PRReview struct {
	Repo   string
	Number int64
	State  string
	Login  string
	Commit string
	At     time.Time
}

// ResolveByReview gives the review's verdict to every open approval of its
// pull request that the reviewer may decide (reviewDecides), and returns how
// many that were and how many stay open. The approvals are the pull request's
// own and one somebody asked for by hand without naming a lane; a named lane
// and a question whether an earlier approval still holds are never among them.
// resolving_actor is NULL when the reviewer maps to no actor.
func ResolveByReview(tx *sql.Tx, now time.Time, r PRReview) (resolved, left int, err error) {
	entityID := PREntityID(r.Repo, r.Number)
	// Locks the pull request before its approvals, as a push does.
	head, err := DefaultSubjectRevision(tx, "pr", entityID)
	if err != nil {
		return 0, 0, err
	}
	reviews, err := lockReviews(tx, "pr", entityID)
	if err != nil {
		return 0, 0, err
	}
	var open []*Approval
	for i, a := range reviews {
		if (a.Lane == "" || a.Lane == model.ApprovalLaneByHand) && (a.State == "awaiting" || a.State == "changes_requested") {
			open = append(open, &reviews[i])
		}
	}
	if len(open) == 0 {
		return 0, 0, nil
	}
	// An earlier push may have left the pull request's own review behind.
	if r.Commit != "" && r.Commit == head {
		for _, a := range open {
			if a.CreatedBy == nil && !slices.ContainsFunc(reviews, func(b Approval) bool { return b.Lane == a.Lane && b.SubjectRevision == head }) {
				if err := rebindApproval(tx, a, head); err != nil {
					return 0, 0, err
				}
			}
		}
	}
	var reviewer *Actor
	var resolver *string
	id, err := ActorIDForGitHubLogin(tx, r.Login)
	if err != nil {
		return 0, 0, err
	}
	if id != "" {
		if reviewer, err = scanActor(tx.QueryRow(`SELECT `+actorColumns+` FROM actors WHERE id = $1`, id)); err != nil {
			return 0, 0, fmt.Errorf("reviewer %s: %w", id, err)
		}
		resolver = &id
	}
	ids := make([]int64, len(open))
	for i, a := range open {
		ids[i] = a.ID
	}
	facts, err := decisionFacts(context.Background(), tx, id, ids)
	if err != nil {
		return 0, 0, err
	}
	project, err := subjectProject(tx, approvalSubject("pr", entityID))
	if err != nil {
		return 0, 0, err
	}
	exact, err := isInvestigation(tx, project)
	if err != nil {
		return 0, 0, err
	}
	for _, a := range open {
		if !reviewDecides(a, facts[a.ID], reviewer, r, exact, now) {
			left++
			continue
		}
		if err := ResolveApproval(tx, a.ID, r.State, resolver, r.At); err != nil {
			return 0, 0, err
		}
		resolved++
	}
	return resolved, left, nil
}

// reviewDecides reports whether review r on GitHub decides approval a. The one
// the ingest opens with a pull request asks for any review there: the reviewer
// it names is only the one GitHub asked first. exact, for an investigation,
// has an approval count only for the commit it was given on, as it always does
// where somebody asked by hand; changes that were asked for stay asked for, as
// they do when a push comes after them. A sign-off that somebody asked of a
// role or a person is decided as in Worklode (CheckDecision), by an actor who
// holds the role or is that person and did not write the pull request, and
// only by a review of its own commit.
func reviewDecides(a *Approval, f DecisionFacts, reviewer *Actor, r PRReview, exact bool, now time.Time) bool {
	role := a.RequiredRole != nil && *a.RequiredRole != ""
	person := a.RequiredActor != nil && a.CreatedBy != nil
	itsCommit := strings.EqualFold(r.Commit, a.SubjectRevision)
	if !role && !person {
		return itsCommit || r.Commit == "" || r.State != "approved" || !exact && a.CreatedBy == nil
	}
	switch {
	case reviewer == nil,
		!itsCommit,
		person && *a.RequiredActor != reviewer.ID,
		role && !GroupsFresh(reviewer, now),
		IsSelfApproval(f.Author, f.Decider):
		return false
	}
	_, err := CheckDecision(a, f, reviewer.Groups, false)
	return err == nil
}
