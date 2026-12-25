package cmd

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

func newBoardCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "board [project]",
		Annotations: remote(),
		Short:       "Show what the project page shows: past due, awaiting review, crew workloads, and open tasks",
		Args:        cobra.MaximumNArgs(1),
		// The positional is the older spelling of --project (see RunE), so it
		// completes from the same live project listing the flag does.
		ValidArgsFunction: projectKeyAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			// The positional project is the older spelling of --project; it
			// wins over the resolution chain the same way the flag does.
			if len(args) == 1 {
				if cmd.Flags().Changed("project") || cmd.Flags().Changed("repo") {
					return errors.New("pass the project either positionally or with --project/--repo, not both")
				}
				if err := cmd.Flags().Set("project", args[0]); err != nil {
					return err
				}
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			board, err := c.Board(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				return printJSON(cmd, board)
			}
			cli.BoardRender(cmd.OutOrStdout(), board)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "show one project's board")
	return cmd
}
