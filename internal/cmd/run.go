package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	runrules "github.com/sunstoneinstitute/worklode/internal/run"
)

// newRunCmd is `lode run`: unattended runs (WL-SPEC-86).
func newRunCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Unattended runs: agents working ready tasks inside limits you set, usually overnight",
	}
	cmd.AddCommand(newRunStartCmd(), newRunStopCmd(), newRunShowCmd(), newRunListCmd(), newRunReportCmd(), newRunServeCmd(), newRunExecCmd())
	return cmd
}

func newRunStartCmd() *cobra.Command {
	var (
		l                  model.RunLimits
		budget, taskBudget string
		length             time.Duration
		yes, preview       bool
	)
	cmd := &cobra.Command{
		Use:         "start",
		Annotations: remote(), // only with --preview: remoteChecks
		Short:       "Start an unattended run, after showing what it may do and asking you",
		Long: `Start an unattended run, after showing what it may do and asking you.

A run takes ready tasks, one after the other, until its time is up, its money
is gone or nothing is left to do. --budget and --for are required: they are the
most it can cost you. You answer for what it does, so an agent cannot start
one.

A run is billed per token. With --on-plan it draws on your own Claude
subscription: the budget is then counted at list price, and nobody is billed for
it. Such a run takes only tasks that you filed, that were assigned to you before
it started, or that you name with --task. An agent reads each one as it is then,
and anybody in Worklode may have changed its text.

Nothing happens until a night machine of the same kind (lode run serve, with or
without --on-plan) takes the run up. A run that none has taken up ends when you
start the next one in the project. Somebody else can do that only when your run
has waited for five minutes.`,
		Example: `  lode run start --budget 40 --for 8h --preview
  lode run start --budget 40 --for 8h --agents 3 --merge
  lode run start --budget 200 --for 8h --on-plan
  lode run start --budget 5 --for 2h --task WL-7 --task WL-12`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var err error
			if l.BudgetMicros, err = parseUSD("budget", budget); err != nil {
				return err
			}
			l.TaskMicros = min(defaultTaskMicros, l.BudgetMicros)
			if taskBudget != "" {
				if l.TaskMicros, err = parseUSD("task-budget", taskBudget); err != nil {
					return err
				}
			}
			if length <= 0 {
				return errors.New("--for must be a positive time, like 8h")
			}
			warnDeprecatedTaskKinds(cmd, l.Kinds)
			l.ExpiresAt = time.Now().Add(length).Truncate(time.Second)

			ctx := cmd.Context()
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			if len(l.Projects) == 0 {
				sc := currentScope(ctx, c, cfg)
				if sc.Project == "" {
					return errNoProject
				}
				l.Projects = []string{sc.Project}
			}
			for i, t := range l.Tasks {
				if l.Tasks[i], err = resolveTaskID(ctx, t, c, cfg); err != nil {
					return err
				}
			}
			plan, raw, err := c.PreviewRun(ctx, model.RunPreviewParams{Projects: l.Projects, Kinds: l.Kinds, Tasks: l.Tasks, OnPlan: l.OnPlan})
			if err != nil {
				return err
			}
			if preview && jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			me, _, err := c.WhoAmI(ctx)
			if err != nil {
				return err
			}
			waiting, err := waitingRuns(ctx, c, l.Projects)
			if err != nil {
				return err
			}
			// With --json, standard output is for the run alone.
			out := cmd.OutOrStdout()
			if jsonOut(cmd) {
				out = cmd.ErrOrStderr()
			}
			cli.RunPlanRender(out, l, plan, me.ID, waiting)
			if preview {
				return nil
			}
			if !yes {
				if err := confirmRun(cmd, l); err != nil {
					return err
				}
			}
			started, raw, err := c.StartRun(ctx, model.StartRunInput{Limits: l, PolicyVersion: runrules.PolicyVersion})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			machine := "a night machine that pays per token (lode run serve)"
			if started.Limits.OnPlan {
				machine = "a night machine that is signed in to your Claude plan (lode run serve --on-plan)"
			}
			cli.Fprintf(out, "\nrun %d started, %s. It does nothing until %s takes it up; lode run show %d says whether one has. Stop it with: lode run stop %d\n",
				started.ID, cli.RunPayment(started.Limits), machine, started.ID, started.ID)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&budget, "budget", "", "the most the run may cost, in USD, e.g. 40 or 12.50 (required)")
	f.DurationVar(&length, "for", 0, "how long it may run, e.g. 8h; at most 24h (required)")
	f.StringVar(&taskBudget, "task-budget", "", "the most one task may cost, in USD (default 10, or the budget if that is less)")
	f.StringSliceVar(&l.Projects, "project", nil, "project to work on (default: the current repo's project); a run works in one repository")
	f.StringSliceVar(&l.Kinds, "kind", []string{ns.TaskKindBug, ns.TaskKindChore, ns.TaskKindFeature}, "task kind it may take: bug, chore, feature, spike (repeatable)")
	f.StringSliceVar(&l.Tasks, "task", nil, "only this task (repeatable); also lets it retry a task an earlier run left to you")
	f.IntVar(&l.MaxAgents, "agents", 3, "how many agents may work at the same time, 1 to 20")
	f.IntVar(&l.MaxRestarts, "restarts", 2, "restarts of a task's agent after it crashed or hung")
	f.IntVar(&l.MaxRepairs, "repairs", 2, "repairs of a task whose checks failed")
	f.BoolVar(&l.MayMerge, "merge", false, "let it merge a change that passes its checks and needs no review")
	f.BoolVar(&l.OnPlan, "on-plan", false, "draw on your own Claude subscription, at list price and not billed; without it the run is billed per token")
	f.BoolVar(&yes, "yes", false, "start without asking")
	f.BoolVar(&preview, "preview", false, "show the limits and the tasks, and start nothing")
	cmd.MarkFlagsMutuallyExclusive("yes", "preview")
	for _, name := range []string{"budget", "for"} {
		_ = cmd.MarkFlagRequired(name)
	}
	completeProjectFlag(cmd, "project")
	return cmd
}

// defaultTaskMicros is what one task may cost when the person does not say.
const defaultTaskMicros = 10_000_000

// parseUSD reads an amount like 40, 12.50 or $12.50 as whole micro-units.
func parseUSD(flag, s string) (int64, error) {
	bad := fmt.Errorf("--%s must be a positive amount in USD, like 40 or 12.50, not %q", flag, s)
	digits := strings.TrimPrefix(strings.TrimSpace(s), "$")
	if digits == "" || strings.Trim(digits, "0123456789.") != "" {
		return 0, bad
	}
	r, ok := new(big.Rat).SetString(digits)
	if !ok {
		return 0, bad
	}
	r.Mul(r, big.NewRat(1_000_000, 1))
	if !r.IsInt() || !r.Num().IsInt64() || r.Sign() <= 0 {
		return 0, bad
	}
	return r.Num().Int64(), nil
}

// confirmRun asks the person to agree to what was just printed (WL-REQ-1346).
// Without a terminal nobody can answer, so it refuses: a run costs money, and
// unlike other prompts of this CLI no answer is not a yes.
func confirmRun(cmd *cobra.Command, l model.RunLimits) error {
	f, isFile := cmd.InOrStdin().(*os.File)
	if notTerminal(cmd) || isFile && !term.IsTerminal(int(f.Fd())) {
		return errors.New("nobody can answer here: check the limits above and run it again with --yes")
	}
	cli.Fprintf(cmd.ErrOrStderr(), "\nStart this run, %s? [y/N] ", cli.RunPayment(l))
	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read the answer: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return errors.New("not started")
}

// waitingRuns returns the runs of the projects that nobody has taken up. They
// can give way to another one.
func waitingRuns(ctx context.Context, c *cli.Client, projects []string) (out []model.Run, err error) {
	for _, p := range projects {
		live, _, err := c.ListRuns(ctx, model.RunListParams{Project: p, Live: true})
		if err != nil {
			return nil, err
		}
		for _, r := range live.Runs {
			if r.Epoch == 0 && !slices.ContainsFunc(out, func(o model.Run) bool { return o.ID == r.ID }) {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// runArg is the run a command is about: the one named, or else the current
// project's newest one. With stop it is the live one, or else the newest as
// long as it holds a task: a person may stop that too.
func runArg(ctx context.Context, c *cli.Client, cfg cli.Config, args []string, stop bool) (int64, error) {
	if len(args) == 1 {
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 {
			return 0, fmt.Errorf("a run is named by its number, not %q; see `lode run list`", args[0])
		}
		return id, nil
	}
	sc := currentScope(ctx, c, cfg)
	if sc.Project == "" {
		return 0, errors.New("name the run: no project could be worked out from here")
	}
	if stop {
		resp, _, err := c.ListRuns(ctx, model.RunListParams{Project: sc.Project, Live: true, Limit: 1})
		if err != nil {
			return 0, err
		}
		if len(resp.Runs) > 0 {
			return resp.Runs[0].ID, nil
		}
	}
	resp, _, err := c.ListRuns(ctx, model.RunListParams{Project: sc.Project, Limit: 1})
	if err != nil {
		return 0, err
	}
	if len(resp.Runs) == 0 {
		return 0, fmt.Errorf("project %s has had no run", sc.Project)
	}
	id := resp.Runs[0].ID
	if stop {
		r, _, err := c.GetRun(ctx, id)
		if err != nil {
			return 0, err
		}
		if cli.RunOpenTasks(r) == 0 {
			return 0, fmt.Errorf("no run is under way for project %s; its last one, run %d, has ended and holds no task", sc.Project, id)
		}
	}
	return id, nil
}

func newRunStopCmd() *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:         "stop [run]",
		Annotations: remote(),
		Short:       "Stop a run now: no agent starts and nothing merges after it (default: the current project's live run)",
		Long: `Stop a run now. No agent starts and nothing merges after it. The run's runner
ends the agents, takes queued pull requests out of the merge queue and saves
the work of every open task.

A run that ended by itself, because its time was up or its money was gone, may
still hold tasks. A stop counts then too. When the run holds no task any more,
the stop changes nothing and says so.

Without an argument it is the current project's live run, or else its newest
run while that still holds a task.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			id, err := runArg(cmd.Context(), c, cfg, args, true)
			if err != nil {
				return err
			}
			// Only the message needs what the run was like before, so failing
			// to read it must not get in the way of the stop.
			before, _, readErr := c.GetRun(cmd.Context(), id)
			r, raw, err := c.StopRun(cmd.Context(), id, model.EndRunInput{Note: note})
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			same := readErr == nil && before.EndedAt != nil && r.EndedAt != nil && before.EndedAt.Equal(*r.EndedAt)
			cli.RunStoppedRender(cmd.OutOrStdout(), r, !same)
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "why, for the report")
	return cmd
}

func newRunShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "show [run]",
		Annotations: remote(),
		Short:       "Show a run's limits, money and tasks (default: the current project's newest run)",
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			id, err := runArg(cmd.Context(), c, cfg, args, false)
			if err != nil {
				return err
			}
			r, raw, err := c.GetRun(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RunRender(cmd.OutOrStdout(), r)
			return nil
		},
	}
}

func newRunReportCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "report [run]",
		Annotations: remote(),
		Short:       "What a run did: what needs you first, then what landed (default: the current project's newest run)",
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			id, err := runArg(cmd.Context(), c, cfg, args, false)
			if err != nil {
				return err
			}
			rep, raw, err := c.RunReport(cmd.Context(), id)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RunReportRender(cmd.OutOrStdout(), rep)
			return nil
		},
	}
}

func newRunListCmd() *cobra.Command {
	var scope scopeFlags
	var p model.RunListParams
	cmd := &cobra.Command{
		Use:         "list",
		Annotations: remote(),
		Short:       "List runs, newest first",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			sc, err := resolveScope(cmd.Context(), cmd, c, cfg, &scope)
			if err != nil {
				return err
			}
			p.Project = sc.Project
			resp, raw, err := c.ListRuns(cmd.Context(), p)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.RunTable(cmd.OutOrStdout(), resp.Runs)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	cmd.Flags().BoolVar(&p.Live, "live", false, "only runs that have not ended")
	cmd.Flags().IntVar(&p.Limit, "limit", 0, "how many to list (default 20)")
	return cmd
}
