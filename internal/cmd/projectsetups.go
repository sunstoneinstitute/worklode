package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// newProjectSetupsCmd is `lode project setups`: which agent, model and effort
// to use per task kind.
func newProjectSetupsCmd() *cobra.Command {
	var scope scopeFlags
	cmd := &cobra.Command{
		Use:         "setups",
		Annotations: remote(),
		Short:       "Which agent, model and effort to use for each task kind",
		Long: `Print the recommended setup for each task kind: the cheapest agent, model and
effort that trials show passes about as often as the project's baseline.

A trial replays a finished task on one setup and is scored by the tests that
shipped with it. A setup is compared with the baseline only on tasks both ran.
AT WORST is the one-sided 95% lower bound of the difference in pass rate; a
cheaper setup is recommended only when that is within LIMIT. Tasks neither
setup passed show no difference, so AT WORST leaves them out. With too few
shared tasks the baseline stays, and WHY says about how many more would settle
it. A kind with no trials gets no recommendation.

Two project settings steer this (` + "`lode project set settings <id>`" + `):
setup_baseline=<agent>/<model>/<effort>, and setup_risk_<kind>=<points>, how
many percentage points lower a cheaper setup's pass rate may be (default 10).`,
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
			recs, raw, err := c.ProjectSetups(cmd.Context(), sc.Project)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.SetupsRender(cmd.OutOrStdout(), recs)
			return nil
		},
	}
	addScopeFlags(cmd, &scope, "project id")
	return cmd
}

// newProjectSetTrialsCmd is `lode project set trials <id> --file <runs>`: send one
// batch of setup trials. It is a `set` field because it states what the batch
// holds, so sending it again changes nothing.
func newProjectSetTrialsCmd() *cobra.Command {
	var file, batch string
	cmd := &cobra.Command{
		Use:               "trials <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Record a batch of agent setup trials from a JSON or JSON lines file (admin)",
		Long: `Record trials: finished tasks replayed on one agent setup and scored by the
tests that shipped. ` + "`lode project setups`" + ` recommends from them.

The file is {"batch":"...","runs":[...]}, an array of runs, or one run per
line; - reads stdin. A run is
  {"task":"WL-1","kind":"bug","model":"...","effort":"high","outcome":"pass","cost_usd":"1.23"}
with optional agent (default claude-code), ran_at and run. outcome is pass,
different (right behaviour under other names, counted as passed), wrong or
capped (stopped at the trial's limit). Other fields are ignored.

Record only tasks that had no part in picking the setups. A setup picked because
it did well on some tasks looks better on those tasks than it is on others.

A run is keyed by batch, task, setup and run number, so sending a file again
changes nothing and sending corrected outcomes corrects them.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := resolveBody("", file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			in, err := parseTrials(text)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			if batch != "" {
				in.Batch = batch
			}
			if in.Batch == "" {
				return errors.New("the file names no batch: pass --batch <name>")
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			res, raw, err := c.RecordSetupTrials(cmd.Context(), args[0], in)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.SetupTrialsRender(cmd.OutOrStdout(), res)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "JSON or JSON lines file of trials, or - for standard input (required)")
	pathFlag(cmd, "file", true)
	cmd.MarkFlagRequired("file")
	cmd.Flags().StringVar(&batch, "batch", "", "name of the replay these trials came from (default: the batch the input names)")
	return cmd
}

// parseTrials reads every JSON value in text: a batch object, an array of
// runs, or single runs one after another.
func parseTrials(text string) (model.SetupTrialsInput, error) {
	var in model.SetupTrialsInput
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return in, fmt.Errorf("not JSON or JSON lines: %w", err)
		}
		var doc model.SetupTrialsInput
		if raw[0] == '[' {
			err = json.Unmarshal(raw, &doc.Runs)
		} else if err = json.Unmarshal(raw, &doc); err == nil && doc.Runs == nil {
			doc.Runs = make([]model.SetupTrial, 1)
			err = json.Unmarshal(raw, &doc.Runs[0])
		}
		if err != nil {
			return in, fmt.Errorf("after run %d: %w", len(in.Runs), err)
		}
		if doc.Batch != "" && in.Batch != "" && doc.Batch != in.Batch {
			return in, fmt.Errorf("holds batches %q and %q: send one at a time", in.Batch, doc.Batch)
		}
		if doc.Batch != "" {
			in.Batch = doc.Batch
		}
		in.Runs = append(in.Runs, doc.Runs...)
	}
	if len(in.Runs) == 0 {
		return in, errors.New("holds no runs")
	}
	return in, nil
}

// setupFlag is the value of --setup, nil until it is given.
type setupFlag struct{ setup *model.Setup }

func (f *setupFlag) String() string {
	if f.setup == nil {
		return ""
	}
	return f.setup.String()
}

func (f *setupFlag) Set(s string) error {
	setup, err := model.ParseSetup(s)
	if err != nil {
		return err
	}
	f.setup = &setup
	return nil
}

func (f *setupFlag) Type() string { return "agent/model/effort" }

func addSetupFlag(cmd *cobra.Command, f *setupFlag) {
	cmd.Flags().Var(f, "setup", "the setup you mean to use, when it is not the recommended one")
}
