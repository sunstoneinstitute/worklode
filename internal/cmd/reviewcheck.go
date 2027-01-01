package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/reviewer"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// errChangesRequested is `lode review check` finding a fault worth stopping
// for. The findings are already printed.
var errChangesRequested = errors.New("the reviewer asks for changes")

// newReviewCheckCmd is `lode review check`: the reviewer agent over a local
// range, with no server (WL-1839).
func newReviewCheckCmd() *cobra.Command {
	var base, head string
	var o reviewer.Options
	cmd := &cobra.Command{
		Use:         "check [--base <commit>] [--head <commit>]",
		Annotations: local(),
		Short:       "Review a local change with the independent reviewer agent",
		Long: `Review the commits between the merge base of --base and --head with the
independent reviewer agent, and print its verdict and findings. Uncommitted
work is not reviewed.

By default another vendor's model reads the change, with the API key in
OPENAI_API_KEY, and Claude weighs what it found, through Claude Code, which must
be installed and signed in. With --model codex:gpt-6.2-sol the same model reads
through Codex, which must be installed and signed in, and uses its ChatGPT plan
instead of the key. With --model sonnet Claude does both. An agent
reads an exported copy of --head and can neither run commands nor reach your
checkout. Exits non-zero when it asks for changes.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := worktreeRoot(cmd.Context())
			if err != nil {
				return err
			}
			if base == "" {
				b, err := worktree.DefaultBranch(root)
				if err != nil {
					return fmt.Errorf("name the branch to compare with, --base: %w", err)
				}
				base = "origin/" + b
			}
			dir, err := os.MkdirTemp("", "lode-review-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			c, err := reviewer.Load(cmd.Context(), root, base, head, dir)
			if err != nil {
				return err
			}
			r, err := reviewer.Review(cmd.Context(), c, o)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(r); err != nil {
					return err
				}
			} else {
				printReport(cmd.OutOrStdout(), r)
			}
			if r.Verdict != "approved" {
				return errChangesRequested
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&base, "base", "", "the commit or branch the change starts from (default the remote's default branch)")
	cmd.Flags().StringVar(&head, "head", "HEAD", "the last commit of the change")
	addReviewerFlags(cmd, &o)
	return cmd
}

// addReviewerFlags binds what `review check` and `review serve` share.
func addReviewerFlags(cmd *cobra.Command, o *reviewer.Options) {
	cmd.Flags().StringVar(&o.Model, "model", "", "the model that reads the change (default the one its benchmark used)")
	cmd.Flags().StringVar(&o.Effort, "effort", "", "the reasoning effort it reads with (default the one its benchmark used)")
	cmd.Flags().StringVar(&o.Weigher, "weigher", "", "the model that weighs the findings (default the one its benchmark used)")
	cmd.Flags().DurationVar(&o.Timeout, "agent-timeout", 0, "how long one review may take (default 25m)")
}

func printReport(w io.Writer, r *reviewer.Report) {
	fmt.Fprintf(w, "%s (risk %.2f)\n\n%s\n", r.Verdict, r.Risk, r.Summary)
	for _, f := range r.Findings {
		kind := "note"
		if f.Stops {
			kind = "must change"
		}
		fmt.Fprintf(w, "\n%s:%d  %s (%s, weight %.2f)\n%s\nFailure: %s\nWeighed: %s\n", f.File, f.Line, f.Title, kind, f.Weight, f.Detail, f.Failure, f.Why)
	}
	for _, n := range r.NeedsPerson {
		fmt.Fprintf(w, "\nA person should decide too: %s\n", n)
	}
	fmt.Fprintf(w, "\n%s, $%.2f, %s\n", r.Model, r.CostUSD, (time.Duration(r.Seconds) * time.Second).String())
}
