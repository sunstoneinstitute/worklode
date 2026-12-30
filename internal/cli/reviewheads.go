// reviewheads.go keeps the pull request heads `lode review show` last showed on
// this machine, so that a verdict covers what its author read and nothing that
// was pushed since (WL-REQ-1777).
package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// seenHeadsTTL is how long a record is kept. A verdict given later than that is
// one on a review never read here.
const seenHeadsTTL = 30 * 24 * time.Hour

// seenHeads is the content of one record: the heads of one review as they were last
// shown. Each review has a file of its own in ~/.cache/worklode/reviews, so that two
// commands that show different reviews at once do not lose each other's.
type seenHeads struct {
	Server string             `json:"server"`
	Review int64              `json:"review"`
	Heads  []model.ReviewHead `json:"heads"`
}

// seenHeadsPath is the file of review id of c's server.
func (c *Client) seenHeadsPath(id int64) (string, error) {
	server := sha256.Sum256([]byte(c.ServerURL()))
	return homeFile(".cache", "worklode", "reviews", fmt.Sprintf("%x-%d.json", server[:6], id))
}

// RecordReviewHeads remembers the heads r was just shown with, and forgets the
// records that are too old. A review with no pull requests is not recorded.
func (c *Client) RecordReviewHeads(r model.Review, now time.Time) error {
	if len(r.Pulls) == 0 {
		return nil
	}
	path, err := c.seenHeadsPath(r.ID)
	if err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json"))
	for _, f := range old {
		if fi, err := os.Stat(f); err == nil && now.Sub(fi.ModTime()) > seenHeadsTTL {
			os.Remove(f)
		}
	}
	b, err := json.MarshalIndent(seenHeads{Server: c.ServerURL(), Review: r.ID, Heads: PullHeads(r)}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, "*.tmp", b)
}

// SeenReviewHeads returns the heads review id was last shown with on this
// machine, or nil when it was not shown here.
func (c *Client) SeenReviewHeads(id int64) []model.ReviewHead {
	path, err := c.seenHeadsPath(id)
	if err != nil {
		return nil
	}
	var s seenHeads
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return nil
	}
	return s.Heads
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
