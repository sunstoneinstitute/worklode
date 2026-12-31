package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func headsOf(id int64, sha string) model.Review {
	return model.Review{ID: id, Pulls: []model.ReviewPull{{ReviewHead: model.ReviewHead{
		Repo: "acme/widgets", Number: id, HeadSHA: strings.Repeat(sha, 40), BaseRef: "main"}}}}
}

// TestSeenReviewHeadsAtOnce: commands that show reviews at the same time keep each
// other's records. A lost one would let a verdict cover commits nobody read
// (WL-REQ-1777).
func TestSeenReviewHeadsAtOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := NewClient(Config{ServerURL: "https://one.example"})
	other := NewClient(Config{ServerURL: "https://two.example"})
	const n = 40
	var wg sync.WaitGroup
	for id := int64(1); id <= n; id++ {
		wg.Go(func() {
			if err := c.RecordReviewHeads(headsOf(id, "a"), time.Now()); err != nil {
				t.Error(err)
			}
		})
	}
	if err := other.RecordReviewHeads(headsOf(1, "b"), time.Now()); err != nil {
		t.Error(err)
	}
	wg.Wait()
	for id := int64(1); id <= n; id++ {
		if got, want := c.SeenReviewHeads(id), PullHeads(headsOf(id, "a")); !reflect.DeepEqual(got, want) {
			t.Errorf("review %d: seen %+v, want %+v", id, got, want)
		}
	}
	if got, want := other.SeenReviewHeads(1), PullHeads(headsOf(1, "b")); !reflect.DeepEqual(got, want) {
		t.Errorf("review 1 of the other server: seen %+v, want %+v", got, want)
	}
	if got := other.SeenReviewHeads(2); got != nil {
		t.Errorf("a review never shown: seen %+v, want none", got)
	}
}

// TestSeenReviewHeadsExpire: a record is replaced by the next show, and goes after
// seenHeadsTTL.
func TestSeenReviewHeadsExpire(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := NewClient(Config{ServerURL: "https://one.example"})
	for _, sha := range []string{"a", "b"} {
		if err := c.RecordReviewHeads(headsOf(1, sha), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := c.SeenReviewHeads(1), PullHeads(headsOf(1, "b")); !reflect.DeepEqual(got, want) {
		t.Errorf("shown again: seen %+v, want %+v", got, want)
	}
	if err := c.RecordReviewHeads(headsOf(2, "a"), time.Now().Add(seenHeadsTTL+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := c.SeenReviewHeads(1); got != nil {
		t.Errorf("after the TTL: seen %+v, want none", got)
	}
	files, err := os.ReadDir(filepath.Join(home, ".cache", "worklode", "reviews"))
	if err != nil || len(files) != 1 {
		t.Errorf("files left = %v, %v, want one", files, err)
	}
}
