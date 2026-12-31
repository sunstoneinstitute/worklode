package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// Every leaf command carries exactly one of these cobra annotations, set where
// the command is built (WL-REQ-1863). The MCP lode tool runs a command only
// when it is remote: it reads and writes through /api/v1 and needs nothing
// from the caller's machine. TestEveryLeafIsMarkedRemoteOrLocal fails on a
// leaf with neither.
const (
	annotationRemote = "lode.remote"
	annotationLocal  = "lode.local"
	// annotationRemoteWhen names the one condition under which a local
	// command is remote. remoteChecks holds it as code.
	annotationRemoteWhen = "lode.remote-when"
)

// Flag annotations the MCP lode tool reads (WL-REQ-1862).
const (
	// annotationPath marks a flag whose value is a path on the caller's
	// machine. Its value is pathOrStdin when "-" reads standard input.
	annotationPath = "lode.path"
	pathOrStdin    = "stdin"
	pathOnly       = "path"
	// annotationScope marks the --repo of the --project/--repo pair: it names
	// a project as --project does.
	annotationScope = "lode.scope"
)

func remote() map[string]string { return map[string]string{annotationRemote: "true"} }

func local() map[string]string { return map[string]string{annotationLocal: "true"} }

// localUnless marks a command local except when cond holds. The command's
// entry in remoteChecks checks cond.
func localUnless(cond string) map[string]string {
	return map[string]string{annotationLocal: "true", annotationRemoteWhen: cond}
}

func isRemote(c *cobra.Command) bool { return c.Annotations[annotationRemote] == "true" }
func isLocal(c *cobra.Command) bool  { return c.Annotations[annotationLocal] == "true" }

// pathFlag marks cmd's flag name as naming a file on the caller's machine;
// stdinOK when "-" reads standard input instead.
func pathFlag(cmd *cobra.Command, name string, stdinOK bool) {
	v := pathOnly
	if stdinOK {
		v = pathOrStdin
	}
	if err := cmd.Flags().SetAnnotation(name, annotationPath, []string{v}); err != nil {
		panic(err)
	}
}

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

func refused(path, hint string) error {
	msg := fmt.Sprintf("lode %s needs the lode binary on the caller's machine", path)
	if hint != "" {
		msg += ": " + hint
	}
	return &cli.RemoteError{Kind: cli.RemoteRefused, Msg: msg}
}

func invalid(msg string) error { return &cli.RemoteError{Kind: cli.RemoteInvalid, Msg: msg} }

// remoteChecks holds, by command path, what a remote caller must pass for the
// command to run without the caller's machine. For a local command it is the
// lode.remote-when condition; for a remote one, the flags without which it
// reads the caller's checkout (WL-REQ-1863). nil means the command may run.
// TestRemoteChecksMatchAnnotations keeps it in step with the tree.
var remoteChecks = map[string]func(cmd *cobra.Command, args []string) error{
	"task claim": func(cmd *cobra.Command, _ []string) error {
		if !cmd.Flags().Changed("worktree") {
			return refused("task claim", "pass --worktree mcp:<session id> to bind the lease to this session (WL-REQ-265)")
		}
		v, _ := cmd.Flags().GetString("worktree")
		if id, ok := strings.CutPrefix(v, "mcp:"); !ok || id == "" || strings.ContainsAny(id, `/\`) {
			return invalid("--worktree takes the session key mcp:<session id> here (WL-REQ-265), not a path")
		}
		return nil
	},
	// A run spends money and its start is a person's own act (WL-REQ-1346), so
	// an agent that holds the person's token through the MCP server only gets
	// to look.
	"run start": func(cmd *cobra.Command, _ []string) error {
		if ok, _ := cmd.Flags().GetBool("preview"); !ok {
			return refused("run start", "a person starts a run at a terminal; pass --preview to see what it would do")
		}
		return nil
	},
	"doc lint": func(_ *cobra.Command, args []string) error {
		if len(args) == 1 && args[0] != "-" {
			return invalid(`lode doc lint cannot read a file on the caller's machine: pass "-" and the text as stdin`)
		}
		return nil
	},
	"doc rename":         renameRemote,
	"rule rename":        renameRemote,
	"task rename":        renameRemote,
	"milestone rename":   renameRemote,
	"deliverable rename": renameRemote,
	"review submit": func(cmd *cobra.Command, args []string) error {
		return docReviewOnly(cmd, args[0], "review submit")
	},
	"review set": func(cmd *cobra.Command, args []string) error {
		if args[0] == "guide" && len(args) == 2 {
			return docReviewOnly(cmd, args[1], "review set guide")
		}
		return nil
	},
	"review add": func(cmd *cobra.Command, args []string) error {
		if base, _ := cmd.Flags().GetString("base-ref"); taskID.MatchString(args[0]) && base == "" {
			return refused("review add", "pass --base-ref <sha> to review a task's change without its checkout")
		}
		return nil
	},
	"review comment": func(cmd *cobra.Command, _ []string) error {
		if text, _ := cmd.Flags().GetString("anchor-text"); cmd.Flags().Changed("anchor") && text == "" {
			return refused("review comment", "pass --anchor-text with the line's text to anchor without a checkout")
		}
		return nil
	},
	"event tail": func(cmd *cobra.Command, _ []string) error {
		if f, _ := cmd.Flags().GetBool("follow"); f {
			return refused("event tail --follow", "it watches through the local event bus; leave out --follow")
		}
		return nil
	},
}

func renameRemote(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	noFiles, _ := f.GetBool("no-files")
	prs, _ := f.GetBool("rewrite-prs")
	main, _ := f.GetBool("rewrite-main")
	if !noFiles || prs || main {
		return refused(commandPath(cmd), "pass --no-files, without --rewrite-prs or --rewrite-main")
	}
	return nil
}

// docReviewOnly lets a review command run remotely on a document review only:
// on a change review it reads the change's checkout.
func docReviewOnly(cmd *cobra.Command, idArg, what string) error {
	id, err := parseID(idArg, "review")
	if err != nil {
		return err
	}
	c, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	r, _, err := c.GetReview(cmd.Context(), id)
	if err != nil {
		return err
	}
	if r.IsChange() {
		return refused(what, "on a change review it reads the change's checkout")
	}
	return nil
}

func commandPath(c *cobra.Command) string {
	return strings.TrimPrefix(c.CommandPath(), "lode ")
}

// gateRemote decides whether RunRemote runs cmd. It runs as the root's
// PersistentPreRunE, after flags and arguments are parsed and before the
// command does anything.
func gateRemote(cmd *cobra.Command, args []string) error {
	path := commandPath(cmd)
	check := remoteChecks[path]
	switch {
	case isRemote(cmd):
	case isLocal(cmd) && check != nil && cmd.Annotations[annotationRemoteWhen] != "":
	case !isLocal(cmd) && cmd.HasSubCommands():
		// A command group: it only prints its help.
	default:
		return refused(path, "")
	}
	if check != nil {
		if err := check(cmd, args); err != nil {
			return err
		}
	}
	if err := checkPathFlags(cmd); err != nil {
		return err
	}
	return checkProject(cmd)
}

// checkPathFlags answers invalid for a path flag given anything but "-" (where
// "-" reads stdin) or nothing: the server cannot read the caller's files.
func checkPathFlags(cmd *cobra.Command) error {
	var err error
	cmd.Flags().Visit(func(f *pflag.Flag) {
		kind := f.Annotations[annotationPath]
		v := f.Value.String()
		if err != nil || len(kind) == 0 || v == "" || (kind[0] == pathOrStdin && v == "-") {
			return
		}
		msg := fmt.Sprintf("--%s names a file, and the server cannot read or write the caller's files", f.Name)
		if kind[0] == pathOrStdin {
			msg += `: pass "-" and the content as stdin`
		}
		err = invalid(msg)
	})
	return err
}

// checkProject answers cli.RemoteOtherProject when --project or --repo names a
// project other than the run's own, or names one when the run has none.
// --project= (every project) names none.
func checkProject(cmd *cobra.Command) error {
	in, _ := inProcessFrom(cmd)
	if f := cmd.Flags().Lookup("project"); f != nil && f.Changed && f.Value.String() != "" {
		v := f.Value.String()
		if in.project == "" || (v != in.project && !strings.EqualFold(v, in.key)) {
			return &cli.RemoteError{Kind: cli.RemoteOtherProject, Project: v,
				Msg: fmt.Sprintf("--project %s is not the project confirmed for this call", v)}
		}
	}
	if f := cmd.Flags().Lookup("repo"); f != nil && f.Changed && len(f.Annotations[annotationScope]) > 0 {
		p, err := in.client.ResolveRemote(cmd.Context(), f.Value.String())
		if err != nil {
			return fmt.Errorf("resolve --repo %s: %w", f.Value.String(), err)
		}
		if in.project == "" || p.ID != in.project {
			return &cli.RemoteError{Kind: cli.RemoteOtherProject, Project: p.Key,
				Msg: fmt.Sprintf("--repo %s names project %s, which is not the project confirmed for this call", f.Value.String(), p.Key)}
		}
	}
	return nil
}
