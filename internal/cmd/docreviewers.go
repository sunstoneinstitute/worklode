package cmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// newDocReviewersCmd is `lode doc reviewers`: the read-only view of a
// document's durable reviewer set (WL-REQ-170, WL-359) — the actors `lode
// approval request` opens an awaiting lane for on the document's current
// version. The set is not versioned: it survives an accept/revise cycle,
// which is what lets a review task minted for a WL-REQ-171 in-place amendment name
// "the original approvers" without the caller re-assigning them.
//
// The set is a collection, so its writes are the `add` and `remove`
// subcommands (WL-REQ-1658).
func newDocReviewersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "reviewers <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docRefAt(0),
		Short:             "Show a document's assigned reviewer set",
		Long: "Show the durable reviewer set WL-REQ-1658 assigns to a document\n" +
			"(WL-359) — independent of any one revision, and what `lode approval\n" +
			"request` reads when it opens an awaiting lane per reviewer.\n\n" +
			"Prints the current set and who still owes a review on the document's\n" +
			"current version. `add` and `remove` change the set.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.GetDoc(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			printDocReviewers(cmd, d.Doc)
			return nil
		},
	}
	cmd.AddCommand(
		newDocReviewersEditCmd("add", "Add reviewers to a document, keeping the ones already assigned",
			func(actors []string) model.SetDocReviewersInput { return model.SetDocReviewersInput{Add: actors} }),
		newDocReviewersEditCmd("remove", "Remove reviewers from a document",
			func(actors []string) model.SetDocReviewersInput { return model.SetDocReviewersInput{Remove: actors} }),
	)
	return cmd
}

// newDocReviewersEditCmd builds `lode doc reviewers add` and `remove`.
func newDocReviewersEditCmd(verb, short string, input func([]string) model.SetDocReviewersInput) *cobra.Command {
	return &cobra.Command{
		Use:               verb + " <actor>... <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docReviewerEditArgs,
		Short:             short,
		Args:              cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[len(args)-1])
			if err != nil {
				return err
			}
			d, raw, err := c.SetDocReviewers(cmd.Context(), id, input(args[:len(args)-1]))
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.Fprintf(cmd.OutOrStdout(), "reviewers for %s: %s\n", cli.DocRef(d), reviewerList(d.Reviewers))
			return nil
		},
	}
}

// printDocReviewers renders the no-flag "show" form: the assigned set, and
// who still owes a review on the current version.
func printDocReviewers(cmd *cobra.Command, d model.Doc) {
	out := cmd.OutOrStdout()
	cli.Fprintf(out, "reviewers for %s: %s\n", cli.DocRef(d), reviewerList(d.Reviewers))
	if len(d.ReviewersAwaiting) > 0 {
		cli.Fprintf(out, "still owed on v%d: %s\n", d.Version, strings.Join(d.ReviewersAwaiting, ", "))
	}
}

// reviewerList renders an empty set distinctly from a real one, so "none
// assigned" cannot be misread as a fetch that silently returned nothing.
func reviewerList(reviewers []string) string {
	if len(reviewers) == 0 {
		return "(none assigned)"
	}
	return strings.Join(reviewers, ", ")
}

// docSetFields are the fields `lode doc set` writes — the check below and
// the unknown-field error read this list, and so does completion (WL-REQ-305 L4).
var docSetFields = []string{"owner"}

// newDocSetCmd is `lode doc set <field> <value> <ref>` (WL-REQ-306): write one
// single-valued field on a document, matching `lode task set`. The document
// ref is always the last argument.
func newDocSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "set <field> <value> <ref>",
		Annotations:       remote(),
		ValidArgsFunction: docSetArgs,
		Short:             "Set one field on a document, e.g. `lode doc set owner ada WL-SPEC-77`",
		Long: `Set one named field on a document. The document ref is always the last
argument.

  owner  one actor id (WL-REQ-1658):
           lode doc set owner ada WL-SPEC-77

To move every document one actor owns, use ` + "`lode doc transfer --from`" + `.`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			field, value, ref := args[0], args[1], args[2]
			if !slices.Contains(docSetFields, field) {
				return fmt.Errorf("unknown field %q: settable fields are %s", field, strings.Join(docSetFields, ", "))
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, ref)
			if err != nil {
				return err
			}
			d, raw, err := c.TransferDocOwner(cmd.Context(), id, value)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.Fprintf(cmd.OutOrStdout(), "owner of %s: %s\n", cli.DocRef(d), d.Owner)
			return nil
		},
	}
}
