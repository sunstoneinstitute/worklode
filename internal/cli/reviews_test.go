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
	if !strings.Contains(out.String(), "  o/a#7 has not merged yet: It has merge conflicts\n") || strings.Contains(out.String(), "o/b#8 has") {
		t.Errorf("rendered:\n%s", out.String())
	}
}

// TestReviewSubjectOfAPullRequest: a change review with no task is of its pull
// request, and is shown with the commit a verdict covers and what the gate says.
func TestReviewSubjectOfAPullRequest(t *testing.T) {
	r := model.Review{ID: 3, Subject: "change", PRRepo: "o/a", PRNumber: 7, State: "open",
		Gate:  &model.ReviewGate{Mode: "enforce", State: "missing", Summary: "Waits for a review by bot"},
		Pulls: []model.ReviewPull{{ReviewHead: model.ReviewHead{Repo: "o/a", Number: 7, HeadSHA: "0123456789", BaseRef: "main"}, Title: "Faster"}}}
	if !r.IsChange() || (model.Review{Subject: "doc", Doc: 1}).IsChange() {
		t.Error("IsChange is wrong")
	}
	var list, full strings.Builder
	ReviewTable(&list, []model.Review{r})
	ReviewRender(&full, r)
	if !strings.Contains(list.String(), "o/a#7") {
		t.Errorf("list:\n%s", list.String())
	}
	for _, want := range []string{"review 3  o/a#7  open", "  gate (enforce)  missing  Waits for a review by bot\n", "  o/a#7  0123456 into main  Faster\n"} {
		if !strings.Contains(full.String(), want) {
			t.Errorf("no %q in:\n%s", want, full.String())
		}
	}
}
