// approvalreview.go carries a verdict given in a pull request review on GitHub
// over to the approvals that wait for it (WL-REQ-118, WL-REQ-124).

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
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
// pull request in one lane that the reviewer may decide (reviewDecides), and
// returns how many that were and how many stay open. A question whether an
// earlier approval still holds is never one of them. resolving_actor is NULL
// when the reviewer maps to no actor.
func ResolveByReview(tx *sql.Tx, now time.Time, lane string, r PRReview) (resolved, left int, err error) {
	what := "open reviews of " + PREntityID(r.Repo, r.Number)
	rows, err := tx.Query(
		`SELECT `+approvalColumns+` FROM approvals
		  WHERE entity_kind = 'pr' AND entity_id = $1 AND lane = $2 AND review_kind = 'review'
		    AND state IN ('awaiting', 'changes_requested')
		  ORDER BY id FOR UPDATE`, PREntityID(r.Repo, r.Number), lane)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", what, err)
	}
	open, err := collectRows(rows, what, byValue(scanApproval))
	if err != nil || len(open) == 0 {
		return 0, 0, err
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
	for _, a := range open {
		if !reviewDecides(&a, facts[a.ID], reviewer, r.Commit, now) {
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

// reviewDecides reports whether a review on GitHub decides approval a. The one
// the ingest opens with a pull request asks for any review there: the reviewer
// it names is only the one GitHub asked first. One that somebody asked of a
// role or a person is decided as in Worklode (CheckDecision), by an actor who
// holds the role or is that person and did not write the pull request, and
// only by a review of its own commit.
func reviewDecides(a *Approval, f DecisionFacts, reviewer *Actor, commit string, now time.Time) bool {
	role := a.RequiredRole != nil && *a.RequiredRole != ""
	person := a.RequiredActor != nil && a.CreatedBy != nil
	if !role && !person {
		return true
	}
	switch {
	case reviewer == nil,
		!strings.EqualFold(commit, a.SubjectRevision),
		person && *a.RequiredActor != reviewer.ID,
		role && !GroupsFresh(reviewer, now),
		IsSelfApproval(f.Author, f.Decider):
		return false
	}
	_, err := CheckDecision(a, f, reviewer.Groups, false)
	return err == nil
}
