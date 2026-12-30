package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Manage projects and their repos",
	}
	cmd.AddCommand(newProjectAddCmd(), newProjectListCmd(), newProjectRepoCmd(),
		newProjectFocusCmd(), newProjectSetCmd(),
		newProjectResolveCmd(), newProjectShowCmd(),
		newProjectCrewCmd(),
		newProjectRallyCmd(), newProjectSetupsCmd(), newProjectCostsCmd())
	return cmd
}

func newProjectAddCmd() *cobra.Command {
	var name string
	var key string
	cmd := &cobra.Command{
		Use:         "add <id>",
		Annotations: remote(),
		Short:       "Create a project",
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			p, raw, err := c.CreateProject(cmd.Context(), model.CreateProjectInput{
				ID: args[0], Name: name, Key: key,
			})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProjectTable(cmd.OutOrStdout(), []model.Project{p})
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project display name (required)")
	cmd.Flags().StringVar(&key, "key", "", "project key: unique uppercase code, immutable (e.g. WL)")
	cmd.MarkFlagRequired("name")
	cmd.MarkFlagRequired("key")
	return cmd
}

func newProjectListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "list",
		Annotations: remote(),
		Short:       "List projects",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.ListProjects(cmd.Context())
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProjectTable(cmd.OutOrStdout(), resp.Projects)
			return nil
		},
	}
	return cmd
}

// doneStateFlagUsage documents --done-state on the repo subcommands.
const doneStateFlagUsage = "terminal delivery state for the repo: merged, deployed_prod, or released"

// newProjectRepoCmd groups the repo-mapping subcommands (WL-REQ-306, WL-490):
// a project's repos are a sub-collection of the project, nested the same way
// `project crew add`/`remove` are. `remove` unmaps a repo and nothing else —
// it is not `delete`, which tombstones an entity (WL-REQ-117).
func newProjectRepoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "repo",
		Short: "Map, edit, and unmap a project's GitHub repos",
	}
	cmd.AddCommand(newProjectRepoAddCmd(), newProjectRepoEditCmd(), newProjectRepoRemoveCmd())
	return cmd
}

func newProjectRepoAddCmd() *cobra.Command {
	var doneState string
	cmd := &cobra.Command{
		Use:               "add <project> <owner/name>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Map a GitHub repo to a project",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			res, raw, err := c.AddRepo(cmd.Context(), args[0], args[1], doneState)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "added %s to project %s\n", args[1], args[0])
			for _, warning := range res.Warnings {
				fmt.Fprintf(out, "warning: %s\n", warning)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&doneState, "done-state", "", doneStateFlagUsage+" (default: server default)")
	return cmd
}

// newProjectCrewCmd groups the Crew subcommands: who is on a project and
// what they do on it (WL-REQ-123). `lode project crew <project>` on its
// own lists the roster; `add`/`remove` mutate it. Cobra dispatches to a
// subcommand whenever the first argument names one, so this RunE only runs
// for the listing form — a plain ExactArgs(1) parent RunE alongside
// AddCommand is correct cobra, nothing more is needed to keep the two from
// colliding.
func newProjectCrewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "crew <project>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "List, or manage, a project's Crew",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.ProjectCrew(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.CrewRender(cmd.OutOrStdout(), resp)
			return nil
		},
	}
	cmd.AddCommand(newProjectCrewAddCmd(), newProjectCrewRemoveCmd(), newProjectCrewTransferCmd(),
		newProjectCrewLinkCmd(), newProjectCrewWithdrawCmd())
	return cmd
}

// newProjectCrewLinkCmd puts an invited person on the Crew once they have an
// identity here (WL-REQ-1605). `crew add --invite` makes the invitation.
func newProjectCrewLinkCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "link <project> <invitation-id> <actor>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Link an invitation to the actor who was invited",
		Long: "Link an invitation to the actor who was invited, now that they can sign in.\n" +
			"The actor joins the project's Crew with the invitation's role; the\n" +
			"invitation stays as history. `lode project crew <project>` lists the\n" +
			"open invitations with their ids.",
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			member, raw, err := c.LinkCrewInvitation(cmd.Context(), args[0], args[1], args[2])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "added %s to project %s as %s\n",
				member.Actor, args[0], strings.Join(member.Roles, ", "))
			return nil
		},
	}
}

// newProjectCrewWithdrawCmd takes back an invitation nobody has used.
func newProjectCrewWithdrawCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "withdraw <project> <invitation-id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Withdraw an invitation nobody has used yet",
		Args:              cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			raw, err := c.WithdrawCrewInvitation(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "withdrew invitation %s on project %s\n", args[1], args[0])
			return nil
		},
	}
}

// newProjectCrewTransferCmd requests or cancels a lead handoff (WL-REQ-1605).
// Accepting and authorizing take a signed-in browser session, so they have no
// CLI command.
func newProjectCrewTransferCmd() *cobra.Command {
	var cancel bool
	cmd := &cobra.Command{
		Use:               "transfer <project> [<to-actor>]",
		Annotations:       remote(),
		ValidArgsFunction: projectThenActor,
		Short:             "Request, or cancel, a handoff of a project's lead",
		Long: "Request a handoff of the project's lead to another human Crew member,\n" +
			"or cancel the pending one with --cancel.\n\n" +
			"The lead does not move yet. The outgoing and incoming leads accept on the\n" +
			"project's Crew page in the web app (an editor and a science lead may jointly\n" +
			"stand in for an unavailable outgoing lead); the lead moves once the ceremony\n" +
			"is complete.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cancel == (len(args) == 2) {
				return fmt.Errorf("give either a <to-actor> or --cancel")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			if cancel {
				raw, err := c.CancelLeadHandoff(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if jsonOut(cmd) {
					printRaw(cmd, raw)
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "cancelled the pending lead handoff on project %s\n", args[0])
				return nil
			}
			h, raw, err := c.RequestLeadHandoff(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.LeadHandoffRequested(cmd.OutOrStdout(), h)
			return nil
		},
	}
	cmd.Flags().BoolVar(&cancel, "cancel", false, "cancel the project's pending lead handoff")
	return cmd
}

// newProjectCrewAddCmd adds a member, or with --invite names somebody who
// cannot sign in yet: the closed verb vocabulary has no word for inviting.
func newProjectCrewAddCmd() *cobra.Command {
	var role, invite, email string
	var lead, deputy bool
	cmd := &cobra.Command{
		Use:               "add <project> [<actor>]",
		Annotations:       remote(),
		ValidArgsFunction: projectThenActor,
		Short:             "Add an actor to a project's Crew, or invite somebody without one",
		Long: "Add an actor to a project's Crew with a role label.\n\n" +
			"The role is one of the fixed project-role vocabulary (member, editor,\n" +
			"science-lead, reporter, domain-expert, data-scientist, engineer);\n" +
			"one actor may hold several. A project has at most one lead.\n\n" +
			"--deputy marks the member as the project's one deputy: full lead\n" +
			"authority when the lead does not act, without becoming lead. It is\n" +
			"mutually exclusive with --lead, and shows on the roster as a\n" +
			"read-only \"acting-lead\" role.\n\n" +
			"--invite names a person who cannot sign in here yet, such as an outside\n" +
			"expert. They show on the roster as invited and own no work until\n" +
			"`lode project crew link` ties the invitation to their actor.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if (invite != "") == (len(args) == 2) {
				return fmt.Errorf("give either an <actor> or --invite <name>")
			}
			if email != "" && invite == "" {
				return fmt.Errorf("--email goes with --invite")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			if invite != "" {
				inv, raw, err := c.InviteToCrew(cmd.Context(), args[0],
					model.InviteCrewInput{DisplayName: invite, Email: email, Role: role})
				if err != nil {
					return err
				}
				if jsonOut(cmd) {
					printRaw(cmd, raw)
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "invited %s to project %s as %s (invitation %d)\n",
					inv.DisplayName, args[0], inv.Role, inv.ID)
				return nil
			}
			member, raw, err := c.AddCrewMember(cmd.Context(), args[0], args[1], role, lead, deputy)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "added %s to project %s as %s\n",
				member.Actor, args[0], strings.Join(member.Roles, ", "))
			if member.Lead {
				fmt.Fprintf(out, "%s is the project lead\n", member.Actor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "role for this member: member, editor, science-lead, reporter, domain-expert, data-scientist, or engineer (default: member)")
	cmd.Flags().BoolVar(&lead, "lead", false, "make this member the project lead")
	cmd.Flags().BoolVar(&deputy, "deputy", false, "make this member the project deputy (acts with lead authority when the lead does not)")
	cmd.Flags().StringVar(&invite, "invite", "", "name of a person who cannot sign in yet, instead of an <actor>")
	cmd.Flags().StringVar(&email, "email", "", "e-mail address of the invited person")
	cmd.MarkFlagsMutuallyExclusive("lead", "deputy", "invite")
	return cmd
}

// newProjectCrewRemoveCmd removes a member outright: every role they hold on
// the project, in one act. Dropping one label of several is remove then
// re-add, which is why there is no --role flag here.
func newProjectCrewRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "remove <project> <actor>",
		Annotations:       remote(),
		ValidArgsFunction: projectThenActor,
		Short:             "Remove an actor from a project's Crew",
		Long: "Remove an actor from a project's Crew, dropping every role they hold\n" +
			"on the project at once.\n\n" +
			"A member who still owns open work on the project cannot be removed: the\n" +
			"refusal names each item, which has to be reassigned or closed first. The\n" +
			"project lead cannot be removed until the lead is handed off to another member.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			// The server's message carries the responsibility list verbatim;
			// returning it unwrapped is what puts that list in front of the
			// person who has to act on it.
			raw, err := c.RemoveCrewMember(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed %s from project %s\n", args[1], args[0])
			return nil
		},
	}
}

func newProjectRepoEditCmd() *cobra.Command {
	var doneState string
	cmd := &cobra.Command{
		Use:         "edit <owner/name>",
		Annotations: remote(),
		Short:       "Update settings on an already-mapped repo",
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			raw, err := c.SetRepoDoneState(cmd.Context(), args[0], doneState)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s done-state: %s\n", args[0], doneState)
			return nil
		},
	}
	cmd.Flags().StringVar(&doneState, "done-state", "", doneStateFlagUsage)
	cmd.MarkFlagRequired("done-state")
	return cmd
}

// newProjectRepoRemoveCmd unmaps a repo from its project. A repo maps to at
// most one project, so the repo names the mapping on its own.
func newProjectRepoRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "remove <owner/name>",
		Annotations: remote(),
		Short:       "Unmap a repo from its project",
		Long: "Unmap a repo from its project.\n\n" +
			"Only the mapping goes. Tasks, documents and ingestion history filed\n" +
			"while the repo was mapped keep their project and stay addressable;\n" +
			"future webhook traffic for the repo stops resolving to a project.\n" +
			"This is not a delete: nothing is tombstoned.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			raw, err := c.RemoveRepo(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "unmapped %s\n", args[0])
			return nil
		},
	}
}

// newProjectFocusCmd is `lode project focus <id>`: the read-only view of a
// project's ranking focus (ordered list of concerns) (WL-REQ-306, WL-489). A
// view never writes (L6); the paired write is `lode project set focus`.
func newProjectFocusCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "focus <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Show a project's ranking focus (ordered list of concerns)",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			p, err := c.GetProject(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				return printJSON(cmd, map[string]any{"id": p.ID, "focus": p.Focus})
			}
			cli.FocusLine(cmd.OutOrStdout(), p.Focus)
			return nil
		},
	}
}

// newProjectRallyCmd is `lode project rally <id>`: the read-only view of a
// project's active rally (WL-667) — the task naming what to finish now, and
// the transitive tree of open tasks it is waiting on. A rally is a task
// kind, not an entity, so this is a named view (L6), not a top-level
// `lode rally`; creation and assembly are `lode task add --kind rally` and
// `lode task block <rally> --by <task>`, which already exist.
func newProjectRallyCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rally <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Show a project's active rally and its transitive open blockers",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			rally, raw, err := c.ProjectRally(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RallyRender(cmd.OutOrStdout(), rally)
			return nil
		},
	}
}

// newProjectSetCmd is `lode project set <field>` (WL-REQ-306, WL-489): write
// one named field on a project's cockpit cards. Each field takes its own
// flags rather than a uniform value list (unlike `task set`/`doc set`), so
// the field is a subcommand rather than a leading argument — nested the same
// way `project crew add`/`remove` group under `crew`.
func newProjectSetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Set one field on a project: decision, flow, focus, focus-note, settings, or trials",
	}
	cmd.AddCommand(newProjectSetFocusCmd(), newProjectSetFocusNoteCmd(),
		newProjectSetDecisionCmd(), newProjectSetFlowCmd(), newProjectSetSettingsCmd(),
		newProjectSetTrialsCmd())
	return cmd
}

// newProjectSetSettingsCmd is `lode project set settings <id> <key=value>…`:
// merge a partial update into a project's settings (increment 3 R9), e.g.
// plan_tokens_soft and plan_tokens_hard. The server's allowlist
// (internal/store/projectsettings.go) refuses an unknown key or a
// wrong-shaped value; key= (an empty value) removes that key.
func newProjectSetSettingsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:               "settings <id> <key=value>...",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Set or clear project settings (e.g. plan_tokens_soft, plan_tokens_hard)",
		Args:              cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			patch, err := parseSettingsArgs(args[1:])
			if err != nil {
				return err
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			p, raw, err := c.SetProjectSettings(cmd.Context(), args[0], patch)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProjectTable(cmd.OutOrStdout(), []model.Project{p})
			return nil
		},
	}
	return cmd
}

// parseSettingsArgs turns key=value pairs (lode project set settings) into a
// settings patch. A value that itself parses as JSON (32000, true, "x") is
// sent as that JSON value; anything else is sent as a plain string. key=
// (an empty value) sends null, which the server reads as "remove this key".
func parseSettingsArgs(pairs []string) (map[string]any, error) {
	patch := make(map[string]any, len(pairs))
	for _, p := range pairs {
		key, value, ok := strings.Cut(p, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("settings must be key=value, got %q", p)
		}
		if value == "" {
			patch[key] = nil
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(value), &v); err == nil {
			patch[key] = v
		} else {
			patch[key] = value
		}
	}
	return patch, nil
}

// newProjectSetFlowCmd is `lode project set flow <id> --name <flow>`: stamp
// the named approval flow on a project and materialize the requirements it
// demands of the deliverables the project already holds (WL-REQ-124). It is a
// `set` field and not its own verb because the flow is a project field (WL-REQ-305
// L3). The vocabulary of flow names is instance configuration, so an
// unknown name is the server's 404 rather than a client-side check.
func newProjectSetFlowCmd() *cobra.Command {
	var name string
	var reviewerArgs []string
	cmd := &cobra.Command{
		Use:               "flow <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Apply an approval flow to a project, backfilling what it demands",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			reviewers, err := parseReviewers(reviewerArgs)
			if err != nil {
				return err
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.ApplyApprovalFlow(cmd.Context(), args[0], name, reviewers)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ApprovalFlowRender(cmd.OutOrStdout(), resp)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the approval flow to apply (required)")
	cmd.Flags().StringArrayVar(&reviewerArgs, "reviewer", nil,
		"name the actor who owes one lane: lane=actor (repeatable)")
	cmd.MarkFlagRequired("name")
	return cmd
}

// parseReviewers turns repeated --reviewer lane=actor flags into the reviewer
// template the apply sends. A malformed entry is a usage error rather than a
// silently dropped lane: the lane it named would otherwise stay on its role
// and nobody would see that it was meant to have a named reviewer.
func parseReviewers(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		lane, actor, ok := strings.Cut(p, "=")
		if !ok || lane == "" || actor == "" {
			return nil, fmt.Errorf("--reviewer must be lane=actor, got %q", p)
		}
		out[lane] = actor
	}
	return out, nil
}

// newProjectSetFocusCmd is `lode project set focus <concern…> <id>`: set or
// clear a project's ranking focus. The id is last, matching `task set
// skills`, because the concern list is variadic. --clear (or naming no
// concerns) empties it.
func newProjectSetFocusCmd() *cobra.Command {
	var clear bool
	cmd := &cobra.Command{
		Use:               "focus <concern…> <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectSetFocusArgs,
		Short:             "Set or clear a project's ranking focus (ordered list of concerns)",
		Args:              cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[len(args)-1]
			concerns := args[:len(args)-1]
			if clear && len(concerns) > 0 {
				return fmt.Errorf("--clear takes no concerns")
			}
			if !clear && len(concerns) == 0 {
				return fmt.Errorf("provide one or more concerns, or --clear to clear the focus")
			}

			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			p, raw, err := c.SetProjectFocus(cmd.Context(), id, concerns)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.FocusLine(cmd.OutOrStdout(), p.Focus)
			return nil
		},
	}
	cmd.Flags().BoolVar(&clear, "clear", false, "clear the project's focus")
	return cmd
}

// newProjectSetFocusNoteCmd is `lode project set focus-note <id>`: set or
// clear the cockpit's curated pinned-focus note. --clear (or an empty --note)
// clears it. "focus-note" is a field name argument here, not a verb, so L4's
// no-hyphenated-verbs rule does not apply to it.
func newProjectSetFocusNoteCmd() *cobra.Command {
	var note, by string
	var clear bool
	cmd := &cobra.Command{
		Use:               "focus-note <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Set or clear a project's pinned-focus note (cockpit card)",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if clear && (note != "" || by != "") {
				return fmt.Errorf("--clear takes no --note or --by")
			}
			if !clear && note == "" {
				return fmt.Errorf("provide --note, or --clear to remove the pinned focus")
			}

			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			// A cleared note is the empty string; PinProjectFocus reads that as
			// an explicit clear on the server.
			p, raw, err := c.PinProjectFocus(cmd.Context(), args[0], note, by)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProjectTable(cmd.OutOrStdout(), []model.Project{p})
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "the pinned-focus note")
	cmd.Flags().StringVar(&by, "by", "", "who pinned it (actor id or display name)")
	cmd.Flags().BoolVar(&clear, "clear", false, "clear the pinned focus")
	return cmd
}

// newProjectSetDecisionCmd is `lode project set decision <id>`: set or clear
// the cockpit's curated next-decision card. --clear (or an empty --title)
// clears it; --rests-on carries the readiness note.
func newProjectSetDecisionCmd() *cobra.Command {
	var title, accountable, restsOn string
	var clear bool
	cmd := &cobra.Command{
		Use:               "decision <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Set or clear a project's next-decision card (cockpit card)",
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if clear && (title != "" || accountable != "" || restsOn != "") {
				return fmt.Errorf("--clear takes no --title, --accountable, or --rests-on")
			}
			if !clear && title == "" {
				return fmt.Errorf("provide --title, or --clear to remove the next decision")
			}

			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			// A cleared title is the empty string; SetProjectNextDecision reads
			// that as an explicit clear on the server.
			p, raw, err := c.SetProjectNextDecision(cmd.Context(), args[0], title, accountable, restsOn)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.ProjectTable(cmd.OutOrStdout(), []model.Project{p})
			return nil
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "the decision title")
	cmd.Flags().StringVar(&accountable, "accountable", "", "who is accountable for the decision")
	cmd.Flags().StringVar(&restsOn, "rests-on", "", "readiness note: what the decision rests on")
	cmd.Flags().BoolVar(&clear, "clear", false, "clear the next decision")
	return cmd
}

// resolveResult is the --json form of `lode project resolve`.
type resolveResult struct {
	Project string `json:"project"`
	Key     string `json:"key,omitempty"`
	Source  string `json:"source"`
	Path    string `json:"path,omitempty"`
	Remote  string `json:"remote,omitempty"`
	Cached  bool   `json:"cached"`
}

func newProjectResolveCmd() *cobra.Command {
	var refresh bool
	cmd := &cobra.Command{
		Use:         "resolve",
		Annotations: local(),
		Short:       "Show which project this directory scopes to, and why",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			wd, err := workingDir()
			if err != nil {
				return err
			}
			if refresh {
				cli.ForgetRemote(cmd.Context(), c, wd)
			}
			sc := cli.ResolveScope(cmd.Context(), c, cfg, wd)
			if sc.Project != "" && sc.Key == "" {
				sc.Key = cli.ProjectKey(cmd.Context(), c, sc.Project)
			}

			if jsonOut(cmd) {
				return printJSON(cmd, resolveResult{
					Project: sc.Project, Key: sc.Key, Source: string(sc.Source),
					Path: sc.Path, Remote: sc.Remote, Cached: sc.Cached,
				})
			}

			o := cmd.OutOrStdout()
			if sc.Project == "" {
				fmt.Fprintln(o, "no current project: commands run across every project")
				fmt.Fprintln(o, `set current_project in .worklode/config.toml, or map this repo with "lode project repo add"`)
				return nil
			}
			fmt.Fprintf(o, "%s%s — from %s\n", sc.Project, cli.KeySuffix(sc.Key), scopeOrigin(sc))
			return nil
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "re-query the server instead of using the cached answer")
	return cmd
}

// defaultCostDays is the cost window `lode project show` uses when --days is
// not given.
const defaultCostDays = 30

func newProjectShowCmd() *cobra.Command {
	var project string
	var days int
	cmd := &cobra.Command{
		Use:         "show",
		Annotations: remote(),
		Short:       "Show a project's repos, focus, and token cost",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProjectShow(cmd, project, days)
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "project id (default: the current project)")
	completeProjectFlag(cmd, "project")
	cmd.Flags().IntVar(&days, "days", defaultCostDays, "cost window in days, counting today; 0 for all history")
	return cmd
}

// runProjectShow is `project show`'s body, shared with the `lode show
// --project <id>`/`--kind project <id>` dispatcher (show.go). project is the
// project id to show, or "" to resolve the current one from scope (as `lode
// project show` with no flag does); days is the cost window, counting today
// (see costWindow).
func runProjectShow(cmd *cobra.Command, project string, days int) error {
	c, cfg, err := newAPIClientWithConfig(cmd)
	if err != nil {
		return err
	}
	id := project
	if id == "" {
		id = currentScope(cmd.Context(), c, cfg).Project
	}
	if id == "" {
		o := cmd.OutOrStdout()
		fmt.Fprintln(o, "no current project: pass --project <id> to name one")
		fmt.Fprintln(o, `set current_project in .worklode/config.toml, or map this repo with "lode project repo add"`)
		return nil
	}

	from, to := costWindow(days)
	detail, raw, err := c.ProjectDetail(cmd.Context(), id, from, to)
	if err != nil {
		return err
	}
	if jsonOut(cmd) {
		printRaw(cmd, raw)
		return nil
	}
	cli.ProjectDetailRender(cmd.OutOrStdout(), detail, costWindowLabel(days))
	return nil
}

// costWindow turns --days into the [from, to] the API takes. Both ends are
// zero for days <= 0, which asks the server for all history.
func costWindow(days int) (from, to time.Time) {
	if days <= 0 {
		return time.Time{}, time.Time{}
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	return today.AddDate(0, 0, -(days - 1)), today
}

func costWindowLabel(days int) string {
	if days <= 0 {
		return "all time"
	}
	return fmt.Sprintf("last %d days", days)
}

// scopeOrigin describes where a scope came from, for humans.
func scopeOrigin(sc cli.Scope) string {
	switch sc.Source {
	case cli.ScopeRepoConfig, cli.ScopeUserConfig:
		return fmt.Sprintf("%s %s", sc.Source, sc.Path)
	case cli.ScopeGitRemote:
		cached := ""
		if sc.Cached {
			cached = " (cached)"
		}
		return fmt.Sprintf("git remote %s%s", sc.Remote, cached)
	default:
		return string(sc.Source)
	}
}
