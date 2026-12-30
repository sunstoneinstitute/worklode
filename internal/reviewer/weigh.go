package reviewer

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// The reader finds faults, and nearly all it finds are real. Most are still not
// worth stopping a merge for, and the reader cannot tell which: its own
// severity and confidence hardly separate the faults this repository later
// repaired from the ones it left alone. So a second agent, which did not find
// them, weighs each one against the code. On the tuning cases that halved the
// false alarms at the same number of bugs caught.

//go:embed weigh.md
var weighPrompt string

//go:embed weigh.json
var weighSchema string

const (
	weighModel  = "opus"
	weighEffort = "medium"
	// stopAt is the weight from which one finding stops the change.
	stopAt = 0.5
	// fixAt is the weight from which a finding must be settled once the change
	// is stopped anyway: the author has to push again, so the smaller faults
	// cost little to repair in the same round.
	fixAt = 0.25
	// maxWeighDiff caps the diff of the files the findings name.
	maxWeighDiff = 60_000
)

// weigh sets the Weight, Why and Stops of every finding in fs and returns what
// it cost. A finding the agent leaves out is an error: silence must not
// approve a change.
func weigh(ctx context.Context, c Change, fs []Finding, o Options) (float64, error) {
	if len(fs) == 0 {
		return 0, nil
	}
	o.Model, o.Effort = weighModel, weighEffort
	ans, err := runAgent(ctx, o, c.Tree, weighPrompt, weighInput(c, fs), weighSchema)
	if err != nil {
		return ans.cost, fmt.Errorf("weigh the findings: %w", err)
	}
	var out struct {
		Weights []struct {
			Finding int     `json:"finding"`
			Why     string  `json:"why"`
			Fix     float64 `json:"fix"`
		} `json:"weights"`
	}
	if err := json.Unmarshal(ans.output, &out); err != nil {
		return ans.cost, fmt.Errorf("decode the weights: %w", err)
	}
	weighed := make([]bool, len(fs))
	for _, w := range out.Weights {
		if w.Finding < 0 || w.Finding >= len(fs) {
			continue
		}
		fs[w.Finding].Weight, fs[w.Finding].Why, weighed[w.Finding] = w.Fix, w.Why, true
	}
	stop := false
	for i, f := range fs {
		if !weighed[i] {
			return ans.cost, fmt.Errorf("weigh the findings: no weight for %q", f.Title)
		}
		stop = stop || f.Weight >= stopAt
	}
	for i := range fs {
		fs[i].Stops = stop && fs[i].Weight >= fixAt
	}
	return ans.cost, nil
}

// weighInput is the change as the weigher reads it: the findings, and the diff
// of the files they name. The whole diff is in the tree.
func weighInput(c Change, fs []Finding) string {
	names := map[string]bool{}
	for _, f := range fs {
		names[f.File] = true
	}
	var near, all strings.Builder
	for _, part := range fileDiffs(c.Diff) {
		old, name := diffNames(part)
		if names[name] || names[old] {
			near.WriteString(part)
		}
		all.WriteString(name + "\n")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Weigh the findings on this change. Your current directory holds the repository as of the change.\n\n"+
		"<change_title>\n%s\n</change_title>\n<change_description>\n%s\n</change_description>\n<change_diff>\n%s\n"+
		"[Only the files the findings name are shown. The whole diff is in %s. All files changed:]\n%s</change_diff>\n<findings>\n",
		c.Title, c.Body, clip(near.String(), maxWeighDiff, "[cut here]"), diffFile, all.String())
	for i, f := range fs {
		fmt.Fprintf(&b, "[%d] %s:%d %s\n%s\nFailure: %s\n\n", i, f.File, f.Line, f.Title, f.Detail, f.Failure)
	}
	b.WriteString("</findings>")
	return b.String()
}
