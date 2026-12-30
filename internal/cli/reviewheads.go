// reviewheads.go keeps the pull request heads `lode review show` last showed on
// this machine, so that a verdict covers what its author read and nothing that
// was pushed since (WL-REQ-1777).
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// seenHeadsTTL is how long a record is kept. A verdict given later than that is
// one on a review never read here.
const seenHeadsTTL = 30 * 24 * time.Hour

// seenHeads are the heads of one review as they were shown at At.
type seenHeads struct {
	Heads []model.ReviewHead `json:"heads"`
	At    time.Time          `json:"at"`
}

// seenReviews maps a server's URL to its reviews by id, the content of
// ~/.cache/worklode/reviews.json.
type seenReviews map[string]map[string]seenHeads

func loadSeenReviews() (seenReviews, string, error) {
	path, err := homeFile(".cache", "worklode", "reviews.json")
	if err != nil {
		return nil, "", err
	}
	all := seenReviews{}
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &all) != nil {
		all = seenReviews{} // a corrupt file knows nothing
	}
	return all, path, nil
}

// RecordReviewHeads remembers the heads r was just shown with. A review with no
// pull requests is not recorded.
func (c *Client) RecordReviewHeads(r model.Review, now time.Time) error {
	if len(r.Pulls) == 0 {
		return nil
	}
	all, path, err := loadSeenReviews()
	if err != nil {
		return err
	}
	mine := all[c.ServerURL()]
	if mine == nil {
		mine = map[string]seenHeads{}
		all[c.ServerURL()] = mine
	}
	for id, s := range mine {
		if now.Sub(s.At) > seenHeadsTTL {
			delete(mine, id)
		}
	}
	mine[strconv.FormatInt(r.ID, 10)] = seenHeads{Heads: PullHeads(r), At: now.UTC()}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, "reviews-*.json", b)
}

// SeenReviewHeads returns the heads review id was last shown with on this
// machine, or nil when it was not shown here.
func (c *Client) SeenReviewHeads(id int64) []model.ReviewHead {
	all, _, err := loadSeenReviews()
	if err != nil {
		return nil
	}
	return all[c.ServerURL()][strconv.FormatInt(id, 10)].Heads
}

// PullHeads are the heads of r's open pull requests: what a verdict on it covers.
func PullHeads(r model.Review) []model.ReviewHead {
	heads := make([]model.ReviewHead, len(r.Pulls))
	for i, p := range r.Pulls {
		heads[i] = p.ReviewHead
	}
	return heads
}

// HeadsMoved says how the heads of r differ from seen, or "" when seen holds
// every one of them. A pull request that merged or closed since makes no
// difference.
func HeadsMoved(r model.Review, seen []model.ReviewHead) string {
	for _, h := range PullHeads(r) {
		if slices.Contains(seen, h) {
			continue
		}
		for _, s := range seen {
			if s.Repo == h.Repo && s.Number == h.Number {
				return fmt.Sprintf("%s#%d was at %s and is now at %s", h.Repo, h.Number, headAt(s), headAt(h))
			}
		}
		return fmt.Sprintf("%s#%d is new, at %s", h.Repo, h.Number, headAt(h))
	}
	return ""
}

// VerdictHeadsRender says which commits a verdict on review id covers. shown is
// false when the review was not read on this machine first.
func VerdictHeadsRender(w io.Writer, id int64, heads []model.ReviewHead, shown bool) {
	for _, h := range heads {
		fmt.Fprintf(w, "the verdict covers %s#%d at %s\n", h.Repo, h.Number, headAt(h))
	}
	if len(heads) > 0 && !shown {
		fmt.Fprintf(w, "review %d was not read here first, so these are the commits Worklode has now; read them with: lode review show %d\n", id, id)
	}
}

// headAt names a head's commit and base branch: "1234567 into main".
func headAt(h model.ReviewHead) string {
	return dash(h.HeadSHA[:min(7, len(h.HeadSHA))]) + " into " + dash(h.BaseRef)
}
