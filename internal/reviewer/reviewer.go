// Package reviewer runs Worklode's independent reviewer agent over one change
// (WL-1839): it exports the repository as of the change's head, gives a coding
// agent read-only file tools over that copy and nothing else, and turns its
// answer into a verdict. The prompt and the verdict rule that ship here are the
// ones the benchmark measures, because the benchmark runs this package.
package reviewer

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Finding is one fault the reviewer reports.
type Finding struct {
	File string `json:"file"`
	// Line is on the new side of the diff, or the old side when Deleted.
	Line    int    `json:"line"`
	Deleted bool   `json:"deleted,omitempty"`
	Title   string `json:"title"`
	// Detail says what is wrong and why, citing the code that shows it.
	Detail string `json:"detail"`
	// Failure is a concrete situation and the wrong result it gives.
	Failure string `json:"failure"`
	// Severity is blocker or minor.
	Severity string `json:"severity"`
	// Confidence is the chance, 0 to 1, that the fault is real and comes from
	// this change.
	Confidence float64 `json:"confidence"`
	// Weight is the chance, 0 to 1, that the project would later repair this
	// fault if the change merged with it, by an agent that did not find it. The
	// weights decide the verdict. Why is what settled it.
	Weight float64 `json:"weight"`
	Why    string  `json:"why"`
	// Stops marks a finding that must be settled before the change may merge.
	Stops bool `json:"stops"`
}

// Report is the outcome of one review.
type Report struct {
	Verdict  string    `json:"verdict"` // approved or changes_requested
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
	// Risk is the chance, 0 to 1, that the project would later repair at least
	// one of the findings.
	Risk float64 `json:"risk"`
	// NeedsPerson lists why a person must decide too, by content the server
	// cannot see from file names.
	NeedsPerson []string `json:"needs_person"`
	// Resolved are the ids of Change.Earlier that no longer hold. The others
	// still do, and stop the change.
	Resolved []int64 `json:"resolved,omitempty"`
	Model    string  `json:"model"`
	CostUSD  float64 `json:"cost_usd"`
	Seconds  float64 `json:"seconds"`
}

// Earlier is an open finding of an earlier round, for the reviewer to recheck.
type Earlier struct {
	ID   int64
	File string
	Line int
	Text string
}

// Change is what the reviewer reads. Tree is a directory holding the
// repository as of the head commit, without its git history.
type Change struct {
	Title, Body string
	Diff        string
	Tree        string
	Earlier     []Earlier
	// Unread are the files whose hunks Diff leaves out only because the change
	// itself marks them as generated.
	Unread []string
	// Related are the change's pull requests in other repositories, which land
	// with this one.
	Related []Related
}

// Related is a sibling pull request of a change.
type Related struct{ Repo, Title, Diff string }

// Options choose how the agents run. The zero value is what ships. Model and
// Effort are the reader's, Weigher and WeighEffort the weigher's. A model is one
// of apiModels, the same with codexPrefix to run it through Codex, or else a name
// Claude Code knows.
type Options struct {
	Model       string
	Effort      string
	Weigher     string
	WeighEffort string
	// Bin is the Claude Code binary, default "claude" on PATH, and CodexBin the
	// Codex one, default "codex".
	Bin, CodexBin string
	// TreeTools is the command, up to the directory, that serves the file tools to
	// Codex. The default is this program's `review
	// serve` with TreeFlag.
	TreeTools []string
	Timeout   time.Duration
	// Spent is told what each agent cost in dollars, also when it failed.
	Spent func(usd float64)
}

const (
	// The reader is another vendor's model because Claude writes most of the
	// code. On 72 past changes it named as many of the faults repaired later as
	// Claude did, 27 of 36. Claude weighs, because it tells the faults worth
	// repairing apart: this model calls nearly every fault serious.
	defaultModel   = "gpt-6.2-sol"
	defaultEffort  = "high"
	defaultTimeout = 25 * time.Minute
	// maxInlineDiff is the largest diff given in the prompt. The agent reads
	// the rest from the file.
	maxInlineDiff = 300_000
	// maxRelatedDiff caps each sibling pull request's diff in the prompt.
	maxRelatedDiff = 60_000
	// diffFile is where the whole diff sits in the exported tree.
	diffFile = ".worklode-review/change.diff"
)

//go:embed prompt.md
var systemPrompt string

//go:embed schema.json
var schema string

// ErrEmptyChange is a change with nothing to review.
var ErrEmptyChange = errors.New("the change has no reviewable content")

// Review has one agent read c and a second weigh what it found, and decides
// the verdict.
func Review(ctx context.Context, c Change, o Options) (*Report, error) {
	if strings.TrimSpace(c.Diff) == "" {
		return nil, ErrEmptyChange
	}
	o.Model, o.Effort = cmp.Or(o.Model, defaultModel), cmp.Or(o.Effort, defaultEffort)
	o.Weigher, o.WeighEffort = cmp.Or(o.Weigher, weighModel), cmp.Or(o.WeighEffort, weighEffort)
	o.Bin, o.CodexBin, o.Timeout = cmp.Or(o.Bin, "claude"), cmp.Or(o.CodexBin, "codex"), cmp.Or(o.Timeout, defaultTimeout)
	f := filepath.Join(c.Tree, filepath.FromSlash(diffFile))
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return nil, fmt.Errorf("write the diff: %w", err)
	}
	if err := os.WriteFile(f, []byte(c.Diff), 0o600); err != nil {
		return nil, fmt.Errorf("write the diff: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	start := time.Now()
	ans, err := runAgent(ctx, o, c.Tree, systemPrompt, prompt(c), schema)
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(ans.output, &r); err != nil {
		return nil, fmt.Errorf("decode the reviewer's answer: %w", err)
	}
	risk, cost, err := weigh(ctx, c, r.Findings, o)
	if err != nil {
		return nil, err
	}
	r.Risk = risk
	r.Model, r.CostUSD, r.Seconds = o.Model+" + "+o.Weigher, ans.cost+cost, time.Since(start).Seconds()
	slices.Sort(r.Resolved)
	r.Resolved = slices.DeleteFunc(slices.Compact(r.Resolved), func(id int64) bool {
		return !slices.ContainsFunc(c.Earlier, func(e Earlier) bool { return e.ID == id })
	})
	for _, f := range c.Unread {
		r.NeedsPerson = append(r.NeedsPerson, f+" now says a tool generates it, so the reviewer was not shown its content")
	}
	r.Verdict = "approved"
	if len(r.Resolved) < len(c.Earlier) || slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Stops }) {
		r.Verdict = "changes_requested"
	}
	slices.SortStableFunc(r.Findings, func(a, b Finding) int { return -cmp.Compare(a.Weight, b.Weight) })
	return &r, nil
}

// prompt is the change as the agent reads it. Everything in it was written by
// the change's author, so each part is fenced and named as data.
func prompt(c Change) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review this change. Your current directory holds the repository as of the change.\n\n"+
		"<change_title>\n%s\n</change_title>\n<change_description>\n%s\n</change_description>\n", c.Title, c.Body)
	if len(c.Earlier) > 0 {
		b.WriteString("\nYour earlier review of this change left these findings open. Put the id of each one that is fixed now, or was wrong, in `resolved`. " +
			"The others stay open: do not report them again.\n<earlier_findings>\n")
		for _, e := range c.Earlier {
			fmt.Fprintf(&b, "[%d] %s:%d %s\n", e.ID, e.File, e.Line, e.Text)
		}
		b.WriteString("</earlier_findings>\n")
	}
	for _, r := range c.Related {
		fmt.Fprintf(&b, "\nThis lands together with a change in %s, which you do not review here.\n<related_change>\n%s\n%s\n</related_change>\n",
			r.Repo, r.Title, clip(r.Diff, maxRelatedDiff, "[cut here]"))
	}
	diff := clip(c.Diff, maxInlineDiff, fmt.Sprintf("[cut here: read the rest in %s]", diffFile))
	fmt.Fprintf(&b, "\nThe whole diff is also in %s.\n<change_diff>\n%s\n</change_diff>\n", diffFile, diff)
	return b.String()
}

// clip cuts s at a line end within limit bytes and says so with note.
func clip(s string, limit int, note string) string {
	if len(s) <= limit {
		return s
	}
	return s[:strings.LastIndexByte(s[:limit], '\n')+1] + note + "\n"
}
