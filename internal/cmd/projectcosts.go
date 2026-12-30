package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// newProjectCostsCmd is `lode project costs`: what each merged task cost and
// how well it held up.
func newProjectCostsCmd() *cobra.Command {
	var scope scopeFlags
	var days int
	var split string
	cmd := &cobra.Command{
		Use:         "costs",
		Annotations: remote(),
		Short:       "What each merged task cost, which models did it, and how well it held up",
		Long: `Print the project's merged tasks with totals per task kind: cost per task,
median, the share whose checks passed the first time, tasks reopened, and tasks
that needed a later fix.

COST KNOWN says how many tasks the money figures cover. A task is covered when
it has telemetry and every token of it has a price; a task without telemetry
shows "no telemetry", never 0. Checks passed first time looks at the first run
of each workflow on the pull request's first head, and is unknown when those
runs or that head are not on record. A later fix is a bug task filed after the
merge as a follow-up to the task. A task with child tasks is left out: its
children carry the work.

--split divides the totals into tasks merged before a day and from that day on.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if split != "" {
				if _, err := time.Parse(time.DateOnly, split); err != nil {
					return fmt.Errorf("--split %q: want YYYY-MM-DD", split)
				}
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			p := model.MergedTasksParams{Split: split}
			if from, to := costWindow(days); !from.IsZero() {
				p.From, p.To = from.Format(time.DateOnly), to.Format(time.DateOnly)
				if split != "" && split <= p.From {
					return fmt.Errorf("--split %s leaves nothing before it, since the window starts on %s: raise --days", split, p.From)
				}
			}
			m, raw, err := c.MergedTasks(cmd.Context(), sc.Project, p)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.MergedTasksRender(cmd.OutOrStdout(), m, costWindowLabel(days))
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	cmd.Flags().IntVar(&days, "days", 30, "tasks merged in the last N days; 0 for all time")
	cmd.Flags().StringVar(&split, "split", "", "also total the tasks merged before and from this day (YYYY-MM-DD)")
	return cmd
}
