package cli

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestReviewRenderLanding: a review says of each approved pull request why it has
// not merged, and nothing of one with no such reason.
func TestReviewRenderLanding(t *testing.T) {
	pull := func(repo string, n int64, landing string) model.ReviewPull {
		return model.ReviewPull{ReviewHead: model.ReviewHead{Repo: repo, Number: n}, Landing: landing}
	}
	var out strings.Builder
	ReviewRender(&out, model.Review{ID: 1, Subject: "change", Task: "WL-1", State: "approved",
		Pulls: []model.ReviewPull{pull("o/a", 7, "It has merge conflicts"), pull("o/b", 8, "")}})
	if !strings.Contains(out.String(), "  o/a#7 has not merged yet: It has merge conflicts\n") || strings.Contains(out.String(), "o/b") {
		t.Errorf("rendered:\n%s", out.String())
	}
}
