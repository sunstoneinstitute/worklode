package cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// newApprovalCmd is `lode approval`: require review, ask for it, see what is
// outstanding, decide it, and take back what was required by hand.
func newApprovalCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "approval",
		Short: "Require, request, list, decide and withdraw approvals",
	}
	cmd.AddCommand(newApprovalAddCmd(), newApprovalRequestCmd(), newApprovalListCmd(),
		newApprovalDecideCmd(), newApprovalWithdrawCmd())
	return cmd
}

// newApprovalAddCmd files one ad-hoc approval requirement (WL-REQ-124). It is
// `add`, L3's create verb, and not `require`: WL-REQ-305 L3 admits a new verb
// only for an act none of the seven expresses, and filing a requirement is
// creating an approval row.
//
// It is a different act from `approval request`, which materializes a
// document's own durable reviewer set (WL-REQ-170) and takes no policy of its
// own: this one names the target, the lane and who owes the decision.
func newApprovalAddCmd() *cobra.Command {
	var role, actor, lane, revision string
	cmd := &cobra.Command{
		Use:         "add <kind> <id>",
		Annotations: remote(),
		Short:       "Require an approval on one entity",
		Long: "Require an approval on one entity (WL-REQ-124): a review lane a\n" +
			"project's flow did not demand, filed by hand.\n\n" +
			"<kind> is " + strings.Join(model.ApprovalEntityKinds, ", ") + " and <id> is that\n" +
			"entity's id — a task id, a deliverable id, a \"repo#number\" pull\n" +
			"request, or any document reference for a doc. --role demands a\n" +
			"group and --actor a named person; naming both is an error. A\n" +
			"document requirement binds to the document's current version and a\n" +
			"pull request's to its head commit, unless --revision says\n" +
			"otherwise.\n\n" +
			"Without --lane, a requirement is known by whom it asks: the same\n" +
			"group or person again is the row already there, and another one gets\n" +
			"a row and a lane of its own, like \"" + model.ApprovalLaneByHand + "/role:editors\". A lane you\n" +
			"name is asked of one group or person on each revision.\n\n" +
			"On a pull request it stands beside the review the pull request\n" +
			"brings along, and a push moves both to the new head.\n\n" +
			"On a deliverable that a review flow governs, publishing waits\n" +
			"for it like for the flow's own sign-offs, on every version. There\n" +
			"--role completes to the roles that flow uses, and the answer names\n" +
			"them. `lode approval withdraw` takes the requirement back.",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: approvalTargetArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			kind, id := args[0], args[1]
			// A document's entity_id is model.DocEntityID's "doc:<id>", so
			// the argument is any document reference and this resolves it —
			// the same courtesy every other doc-taking command does.
			if kind == "doc" && !strings.HasPrefix(id, "doc:") {
				n, err := resolveDocID(cmd.Context(), c, id)
				if err != nil {
					return err
				}
				id = model.DocEntityID(n)
			}
			a, raw, err := c.RequireApproval(cmd.Context(), model.RequireApprovalInput{
				EntityKind: kind, EntityID: id, Revision: revision,
				Lane: lane, Role: role, Actor: actor,
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ApprovalRender(cmd.OutOrStdout(), a)
			if kind == "deliverable" && actor == "" {
				// The requirement is filed; not knowing the roles is no failure.
				if g, _, err := c.PublishGate(cmd.Context(), id); err == nil {
					cli.FlowRolesRender(cmd.OutOrStdout(), a, g.FlowRoles)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "group that owes the decision")
	cmd.Flags().StringVar(&actor, "actor", "", "actor that owes the decision")
	cmd.Flags().StringVar(&lane, "lane", "", "lane the requirement occupies (default: one for each group or person asked)")
	cmd.Flags().StringVar(&revision, "revision", "", "revision the requirement binds to")
	_ = cmd.RegisterFlagCompletionFunc("role", flowRoles)
	return cmd
}

// flowRoles completes `approval add deliverable <id> --role` with the roles
// the project's review flow uses. There is no list of roles to complete the
// other kinds from.
func flowRoles(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) < 2 || args[0] != "deliverable" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel, c, _, ok := completionClient(cmd)
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	defer cancel()
	g, _, err := c.PublishGate(ctx, args[1])
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return staticCompletions(g.FlowRoles, toComplete)
}

// approvalTargetArgs completes `approval add`'s two positional arguments:
// the entity kind, then whichever ids that kind has a helper for. A
// deliverable or a pull request completes nothing — neither has one.
func approvalTargetArgs(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	switch {
	case len(args) == 0:
		return staticCompletions(model.ApprovalEntityKinds, toComplete)
	case args[0] == "task":
		return taskIDAt(1)(cmd, args, toComplete)
	case args[0] == "doc":
		return docRefAt(1)(cmd, args, toComplete)
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// newApprovalRequestCmd opens one awaiting lane per reviewer in the
// document's durable reviewer set (WL-REQ-170) on its current version. The set
// itself is assigned separately, with `lode doc reviewers add` (WL-359,
// WL-487) — this command only materializes the lanes.
func newApprovalRequestCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "request <ref>",
		Annotations: remote(),
		Short:       "Open an approval lane for each of a document's assigned reviewers",
		Long: "Open an approval lane for each of a document's assigned reviewers,\n" +
			"on its current version (WL-REQ-1658). Assign the reviewer set first with\n" +
			"`lode doc reviewers add <actor>... <ref>`; re-running this\n" +
			"after a later `lode doc reviewers add` call adds only the newly\n" +
			"assigned lanes.",
		Args: cobra.ExactArgs(1),
		// resolveDocID below takes any document reference, so the argument is
		// spelled and completed like every other one: `<ref>`, docRefAt.
		ValidArgsFunction: docRefAt(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			id, err := resolveDocID(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			d, raw, err := c.RequestDocApproval(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "requested approval on %s v%d from %s\n",
				cli.DocRef(d), d.Version, strings.Join(d.Reviewers, ", "))
			return nil
		},
	}
	return cmd
}

// newApprovalListCmd prints the awaiting queue, oldest first.
func newApprovalListCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "list",
		Annotations: remote(),
		Short:       "List every outstanding approval, oldest first",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.ListApprovals(cmd.Context(), model.ApprovalListParams{})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ApprovalTable(cmd.OutOrStdout(), resp.Approvals)
			return nil
		},
	}
}

// newApprovalDecideCmd records a verdict on one approval (WL-REQ-1608). The
// decider is the token's actor; the server applies every store check.
func newApprovalDecideCmd() *cobra.Command {
	var verdict, note, revision string
	cmd := &cobra.Command{
		Use:         "decide <id>",
		Annotations: remote(),
		Short:       "Approve, request changes on, or reject an approval",
		Long: "Approve, request changes on, or reject an approval (WL-REQ-1608).\n\n" +
			"<id> is the approval id `lode approval list` prints. --verdict is\n" +
			"approve, request_changes or reject; the last two need a --note saying\n" +
			"why. --revision is the version you read, as the list's REVISION column\n" +
			"prints it, and the decision is refused when another one is waiting. An\n" +
			"editorial or deliverable sign-off needs it.\n\n" +
			"Deciding a row that needs a group requires a login within the last\n" +
			"24 hours: run `lode login` if refused.\n\n" +
			"The last approval of a submitted draft also accepts the document, which\n" +
			"mints a plan's tasks (WL-REQ-1659). The output says so, or why the\n" +
			"document could not be accepted.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: awaitingApprovalIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("approval id %q is not a number", args[0])
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			a, raw, err := c.DecideApproval(cmd.Context(), id,
				model.DecideApprovalInput{Verdict: verdict, Note: note, Revision: revision})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ApprovalDecisionRender(cmd.OutOrStdout(), a)
			return nil
		},
	}
	cmd.Flags().StringVar(&verdict, "verdict", "", "approve, request_changes or reject")
	cmd.Flags().StringVar(&note, "note", "", "why, recorded with the decision; required to request changes or reject")
	cmd.Flags().StringVar(&revision, "revision", "", "the version you read, as the approval names it")
	_ = cmd.MarkFlagRequired("verdict")
	_ = cmd.RegisterFlagCompletionFunc("verdict", func(_ *cobra.Command, _ []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
		return staticCompletions([]string{"approve", "request_changes", "reject"}, toComplete)
	})
	return cmd
}

// newApprovalWithdrawCmd takes back a requirement somebody filed by hand
// (WL-REQ-1607), the way `doc withdraw` takes a document out of the corpus.
func newApprovalWithdrawCmd() *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:         "withdraw <id>",
		Annotations: remote(),
		Short:       "Withdraw an approval that was required by hand",
		Long: "Withdraw an approval that somebody required by hand (WL-REQ-1607), on\n" +
			"every version, so that nothing waits for it any more and the next\n" +
			"version does not ask for it again.\n\n" +
			"Whoever required it, the project's lead or deputy, and an\n" +
			"administrator may do this, and --reason says why. An approval the\n" +
			"review flow asks for stays, and so do an impact review and one that\n" +
			"was given. One that was refused stays for that version: a new version\n" +
			"asks for it again, and there it can be withdrawn.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: withdrawableApprovalIDs,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("approval id %q is not a number", args[0])
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			a, raw, err := c.WithdrawApproval(cmd.Context(), id, reason)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.WithdrawnSignOffRender(cmd.OutOrStdout(), a)
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why it is no longer needed (recorded on the approval.withdrawn event)")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

// awaitingApprovalIDs completes `approval decide`'s id from the awaiting
// queue.
func awaitingApprovalIDs(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	return approvalIDs(cmd, args, toComplete, "awaiting", func(model.AwaitingApproval) bool { return true })
}

// withdrawableApprovalIDs completes `approval withdraw`'s id from the
// approvals the caller may withdraw.
func withdrawableApprovalIDs(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	return approvalIDs(cmd, args, toComplete, model.ApprovalStateAll,
		func(a model.AwaitingApproval) bool { return a.Withdraw != nil && a.Withdraw.Allowed })
}

// approvalIDs completes an approval id from the approvals in one state that
// offer keeps, each candidate described by its entity's title.
func approvalIDs(cmd *cobra.Command, args []string, toComplete, state string, offer func(model.AwaitingApproval) bool) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel, c, _, ok := completionClient(cmd)
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	defer cancel()
	resp, _, err := c.ListApprovals(ctx, model.ApprovalListParams{State: state})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []cobra.Completion
	for _, a := range resp.Approvals {
		id := strconv.FormatInt(a.ID, 10)
		if strings.HasPrefix(id, toComplete) && offer(a) {
			out = append(out, cobra.CompletionWithDesc(id, completionDescription(a.Title)))
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
