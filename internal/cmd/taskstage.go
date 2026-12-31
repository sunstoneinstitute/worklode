package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// taskStages maps `--stage` to the dependency kind it writes (WL-REQ-1901).
var taskStages = map[string]string{"spec": "specDependsOn", "build": "buildDependsOn", "deploy": "deployDependsOn"}

// newTaskStageCmd is newTaskEdgeCmd with the `--stage` flag block and unblock
// share. A bad stage is refused before any request. msg formats the task, the
// kind written or removed, and the other task.
func newTaskStageCmd(use, short string, msg func(id, kind, by string) string,
	call func(*cli.Client, context.Context, string, string, string) ([]byte, error)) *cobra.Command {
	var by, stage string
	cmd := &cobra.Command{
		Use:               use,
		Annotations:       remote(),
		Short:             short,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: taskIDAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := taskStages[stage]
			if kind == "" {
				return fmt.Errorf("--stage %q: want spec, build or deploy", stage)
			}
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			id, byID, err := resolveTaskIDPair(cmd.Context(), args[0], by, c, cfg)
			if err != nil {
				return err
			}
			raw, err := call(c, cmd.Context(), id, byID, kind)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.Fprintln(cmd.OutOrStdout(), msg(id, kind, byID))
			return nil
		},
	}
	cmd.Flags().StringVar(&by, "by", "", "id of the task to wait for (required)")
	cmd.MarkFlagRequired("by")
	cmd.Flags().StringVar(&stage, "stage", "build", "what waits on the other task: spec, build or deploy (deploy holds the merge, not the claim)")
	return cmd
}
