package cmd

import (
	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

func newDocProgressCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:               "progress [spec]",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "How much of each spec in a project exists, and what moves it next",
		Long: `Print the project's derived progress (WL-REQ-1334): one line per spec, grouped
by the act that moves it next. NEXT ends with the spec's open tasks per stall
reason (WL-REQ-1962), e.g. "2 your turn · 1 failing · 3 idle".

This is the same reading the cockpit's Progress page draws, so an agent
sees what a person sees. Nothing here is stored — every state is
recomputed from the covers edges, the plans and their minted tasks on
each call.

Only requirements count. A spec's other rules and its explanatory text are
nothing a plan builds. ` + "`lode doc todo`" + ` also lists a catalogue no plan covers.

` + "`lode doc todo <ref>`" + ` answers the same question for one spec, in more
detail; this is the whole project at a glance. There is no completion
percentage, by design.

Given a spec, it prints that spec alone for you (WL-REQ-1963): its plans in
blockedBy order, each plan's tasks indented under it with why each open task
is not landed (your turn, failing, blocked, machine, working, idle), and the
count of tasks per reason. Tasks you may not read are counted, never named.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				id, err := resolveDocID(cmd.Context(), c, args[0])
				if err != nil {
					return err
				}
				sp, raw, err := c.SpecProgress(cmd.Context(), id)
				if err != nil {
					return err
				}
				if jsonOut(cmd) {
					printRaw(cmd, raw)
					return nil
				}
				cli.SpecProgressRender(cmd.OutOrStdout(), sp)
				return nil
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			if sc.Project == "" {
				return errNoProject
			}
			p, raw, err := c.ProjectProgress(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProgressTable(cmd.OutOrStdout(), p)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	return cmd
}
