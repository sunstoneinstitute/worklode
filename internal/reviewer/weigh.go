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
// them, weighs each one against the code, and the weights add up to one risk
// for the change. On past changes that stopped about as many bugs as the
// worker's own review with a third of the false alarms.

//go:embed weigh.md
var weighPrompt string

//go:embed weigh.json
var weighSchema string

const (
	weighModel  = "opus"
	weighEffort = "medium"
	// stopAt is the risk from which the change is stopped: the chance that the
	// project would later repair at least one of the findings.
	stopAt = 0.85
	// fixAt is the weight from which a finding must be settled in a stopped
	// change. A change with no such finding is not stopped.
	fixAt = 0.25
	// maxWeighDiff caps the diff of the files the findings name.
	maxWeighDiff = 60_000
)

// weigh sets the Weight, Why and Stops of every finding in fs and returns the
// risk of the change and what the agent cost. A finding the agent leaves out is
// an error: silence must not approve a change.
func weigh(ctx context.Context, c Change, fs []Finding, o Options) (risk, cost float64, err error) {
	if len(fs) == 0 {
		return 0, 0, nil
	}
	o.Model, o.Effort = o.Weigher, o.WeighEffort
	ans, err := runAgent(ctx, o, c.Tree, weighPrompt, weighInput(c, fs), weighSchema)
	if err != nil {
		return 0, ans.cost, fmt.Errorf("weigh the findings: %w", err)
	}
	var out struct {
		Weights []struct {
			Finding int     `json:"finding"`
			Why     string  `json:"why"`
			Fix     float64 `json:"fix"`
		} `json:"weights"`
	}
	if err := json.Unmarshal(ans.output, &out); err != nil {
		return 0, ans.cost, fmt.Errorf("decode the weights: %w", err)
	}
	weighed := make([]bool, len(fs))
	for _, w := range out.Weights {
		if w.Finding < 0 || w.Finding >= len(fs) {
			continue
		}
		if weighed[w.Finding] {
			return 0, ans.cost, fmt.Errorf("weigh the findings: two weights for %q", fs[w.Finding].Title)
		}
		if !(w.Fix >= 0 && w.Fix <= 1) {
			return 0, ans.cost, fmt.Errorf("weigh the findings: %v is no chance", w.Fix)
		}
		fs[w.Finding].Weight, fs[w.Finding].Why, weighed[w.Finding] = w.Fix, w.Why, true
	}
	fine := 1.0 // the chance that no finding is ever repaired
	for i, f := range fs {
		if !weighed[i] {
			return 0, ans.cost, fmt.Errorf("weigh the findings: no weight for %q", f.Title)
		}
		fine *= 1 - f.Weight
	}
	for i := range fs {
		fs[i].Stops = 1-fine >= stopAt && fs[i].Weight >= fixAt
	}
	return 1 - fine, ans.cost, nil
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
