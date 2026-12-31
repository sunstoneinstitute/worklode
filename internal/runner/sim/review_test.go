package sim

import (
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// The rules of a run hold every file of this repository that the simulator's
// own reading of WL-REQ-1325 sends to a person, and any new file beside it.
// Where they do not, one of the two is wrong: read the rule, and never copy the
// one into the other.
func TestReviewRulesHoldWhatThisReadingHolds(t *testing.T) {
	out, err := gitexec.Text("../../..", "ls-files", "-z")
	if err != nil {
		t.Skipf("this is no clone: %v", err)
	}
	all := map[string]bool{}
	for p := range strings.SplitSeq(strings.TrimRight(out, "\x00"), "\x00") {
		all[p] = true
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			all[path.Join(d, "all.txt")], all[path.Join(d, "new.go")] = true, true
		}
	}
	h, asked := &Hub{w: &World{}}, 0
	for _, p := range sortedKeys(all) {
		mine := needsReview([]string{filepath.ToSlash(p)})
		if mine == "" {
			continue
		}
		asked++
		old, line := h.baseline(p), "// task 1 step 1 by agent 1"
		d := run.Diff{Files: []run.DiffFile{{Path: p, Status: "M", Added: []string{line}, Old: old, New: old + line + "\n", Whole: true}}}
		if run.ReviewReason(d) == "" {
			t.Errorf("a change to %s merges without a person, and %s", p, mine)
		}
	}
	if asked < 100 {
		t.Errorf("only %d files need a person: the list or the repository has moved", asked)
	}
}
