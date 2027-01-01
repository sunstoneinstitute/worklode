package cmd

import (
	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// newDocSyncCmd is `lode doc sync`: the repair, one project at a time, of specs
// that an older server left behind the newest accepted version of a rule.
func newDocSyncCmd() *cobra.Command {
	var scope scopeFlags
	var apply bool
	cmd := &cobra.Command{
		Use:         "sync",
		Annotations: remote(),
		Short:       "List a project's specs that show older rule text than the newest accepted one; --apply moves them",
		Long: `List every spec of one project that shows a rule at an older version than the
rule's newest accepted one (WL-REQ-1298): the spec, the section, the rule, the
version shown and the accepted one. Accepting a rule moves the specs that arrange
it, so only specs that an older server left behind are listed.

--apply moves them all at once and prints what moved. An accepted spec gets a new
version, and the version before keeps its text. A draft gets no new version.
Nobody is asked to review, because each text was accepted already, and no plan
becomes stale. Running it again changes nothing.

Anybody who reads the project's documents may list. The project's lead, its
deputy and an administrator may apply. A closed project keeps its specs as they
were.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
			call := c.DocsBehind
			if apply {
				call = c.SyncDocs
			}
			d, raw, err := call(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.DocSyncRender(cmd.OutOrStdout(), d)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	cmd.Flags().BoolVar(&apply, "apply", false, "move the listed specs")
	return cmd
}
