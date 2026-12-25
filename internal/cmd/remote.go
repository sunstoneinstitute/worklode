package cmd

import "github.com/spf13/cobra"

// Every leaf command carries exactly one of these cobra annotations, set where
// the command is built (WL-REQ-1863). The MCP lode tool runs a command only
// when it is remote: it reads and writes through /api/v1 and needs nothing
// from the caller's machine. TestEveryLeafIsMarkedRemoteOrLocal fails on a
// leaf with neither.
const (
	annotationRemote = "lode.remote"
	annotationLocal  = "lode.local"
	// annotationRemoteWhen names the one condition under which a local
	// command is remote, for a caller that can check it (task claim with
	// --worktree, doc lint given "-").
	annotationRemoteWhen = "lode.remote-when"
)

func remote() map[string]string { return map[string]string{annotationRemote: "true"} }

func local() map[string]string { return map[string]string{annotationLocal: "true"} }

// localUnless marks a command local except when cond holds.
func localUnless(cond string) map[string]string {
	return map[string]string{annotationLocal: "true", annotationRemoteWhen: cond}
}

func isRemote(c *cobra.Command) bool { return c.Annotations[annotationRemote] == "true" }
func isLocal(c *cobra.Command) bool  { return c.Annotations[annotationLocal] == "true" }

// markCompletionRemote marks cobra's generated completion scripts remote: they
// are printed from the tree and touch nothing on the machine. WL-REQ-1863 does
// not list them as local.
func markCompletionRemote(root *cobra.Command) {
	if c, _, err := root.Find([]string{"completion"}); err == nil && c != root {
		for _, s := range c.Commands() {
			s.Annotations = remote()
		}
	}
}
