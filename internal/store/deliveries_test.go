package store

import "testing"

// TestDeliverableReviewState walks WL-REQ-1913's table: the first condition
// that holds wins.
func TestDeliverableReviewState(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		total, rejected, changes, awaiting int
		want                               string
	}{
		{4, 1, 1, 1, "rejected"},
		{4, 0, 1, 1, "changes_requested"},
		{4, 0, 0, 1, "awaiting"},
		{4, 0, 0, 0, "approved"},
		{0, 0, 0, 0, "none"},
	} {
		if got, _ := deliverableReviewState(c.total, c.rejected, c.changes, c.awaiting); got != c.want {
			t.Errorf("%+v = %q", c, got)
		}
	}
}
