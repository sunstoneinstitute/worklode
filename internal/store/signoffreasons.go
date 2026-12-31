// signoffreasons.go says why a deliverable cannot take its first version yet.

package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// builtOn is what decides whether a deliverable can take its first version:
// the project's sign-offs, and when each version was submitted, oldest first,
// by deliverable.
type builtOn struct {
	*signOffs
	submitted map[string][]time.Time
}

func loadBuiltOn(q queryer, projectID string) (*builtOn, error) {
	p, err := loadSignOffs(q, projectID)
	if err != nil {
		return nil, err
	}
	what := "versions of project " + projectID
	rows, err := q.QueryContext(context.Background(),
		`SELECT v.deliverable_id, v.created_at FROM deliverable_versions v JOIN deliverables d ON d.id = v.deliverable_id
		  WHERE d.project_id = $1 ORDER BY v.deliverable_id, v.n`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	submitted, err := groupRows(rows, what, func(r rowScanner) (id string, at time.Time, err error) {
		err = r.Scan(&id, &at)
		return id, at, err
	})
	return &builtOn{p, submitted}, err
}

// firstVersionWaits says why a deliverable of the flow cannot take its first
// version yet, "" when it can. Everything it is built on needs a version whose
// sign-offs are complete, not necessarily the newest one (WL-REQ-1994). A name
// that two deliverables share is ready once both are.
func (b *builtOn) firstVersionWaits(fd *model.FlowDeliverable) string {
	var missing, unsigned []string
	for _, name := range fd.BuiltOn {
		found, submitted, signed := false, true, true
		for _, d := range b.deliverables {
			if strings.EqualFold(d.Name, name) {
				found, submitted, signed = true, submitted && len(b.submitted[d.ID]) > 0, signed && b.onceSignedOff(d)
			}
		}
		switch {
		case !found || !submitted:
			missing = append(missing, name)
		case !signed:
			unsigned = append(unsigned, name)
		}
	}
	if len(missing)+len(unsigned) == 0 {
		return ""
	}
	var parts []string
	what := func(names []string, one, many string) {
		switch len(names) {
		case 0:
		case 1:
			parts = append(parts, names[0]+", which "+one)
		default:
			parts = append(parts, strings.Join(names, " and ")+", which "+many)
		}
	}
	what(missing, "has no version yet", "have no version yet")
	what(unsigned, "is not signed off yet", "are not signed off yet")
	act, which := "submit", "that"
	if len(unsigned) > 0 {
		act = "finish"
	}
	if len(missing)+len(unsigned) > 1 {
		which = "those"
	}
	return fmt.Sprintf("%s is built on %s; %s %s first", fd.Name, strings.Join(parts, ", and "), act, which)
}

// onceSignedOff reports whether some version of d has every sign-off it needs.
// One that somebody added by hand and nobody gave goes along to the next
// version, so an earlier version still lacks it.
func (b *builtOn) onceSignedOff(d model.Deliverable) bool {
	versions := b.submitted[d.ID]
	for i := range versions {
		if !b.signedOffAt(d, revisionName(i+1)) {
			continue
		}
		if i+1 == len(versions) || !slices.ContainsFunc(b.approvals[d.ID], func(a Approval) bool {
			at, err := strconv.Atoi(strings.TrimPrefix(a.SubjectRevision, "v"))
			return err == nil && at > i+1 && addedByHand(a) && a.CreatedAt.Before(versions[i+1])
		}) {
			return true
		}
	}
	return false
}
