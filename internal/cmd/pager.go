package cmd

import (
	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// pagerFlagUsage is the --pager/-p flag's usage string, shared by every
// command that registers it (show.go, task.go) so the wording can't drift.
const pagerFlagUsage = "page output through $PAGER (falls back to less -R) when connected to a terminal"

// pagerFn is cli.Pager, indirected through a package var so tests can stub
// it out. cli.Pager can exec a real external process, which a unit test must
// never do: run from an interactive terminal, `go test` would otherwise block
// on a real `less` waiting for a 'q' keypress that never comes.
var pagerFn = cli.Pager

// withPager wires cmd's output through a pager when requested, returning a
// cleanup func the caller must defer. A no-op — cmd is left completely
// unchanged — under WithClient, or whenever pagerFn declines to page (see
// cli.Pager: not requested, stdout isn't a terminal, or the pager couldn't
// start).
func withPager(cmd *cobra.Command, requested bool) func() {
	if notTerminal(cmd) {
		return func() {}
	}
	w, cleanup := pagerFn(requested, cmd.OutOrStdout(), cmd.ErrOrStderr())
	if w == nil {
		return func() {}
	}
	cmd.SetOut(w)
	return func() {
		// nil clears cmd's own writer so OutOrStdout falls back to its
		// parent's again — the same inheritance cmd had before this call.
		// Restoring a *resolved* snapshot (cmd.OutOrStdout() as captured
		// before SetOut) would instead pin that snapshot permanently onto
		// cmd, breaking inheritance for any later caller that changes the
		// parent's writer (e.g. a long-lived command tree reused across
		// tests).
		cmd.SetOut(nil)
		cleanup()
	}
}
