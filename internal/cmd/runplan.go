package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan"
)

// planOptions are those of a runner whose agents draw on a person's own Claude
// subscription in place of a key.
type planOptions struct {
	on      bool
	dir     string   // where that person signed in; empty is the token of claude setup-token
	program string   // Claude Code; empty is the one in PATH
	unknown bool     // go on when nobody says whether extra usage is off
	self    []string // only tests change it: what serves an agent's tools
}

// managedSettings is where the runner looks for settings of this machine's
// administrator, which stop it. Empty is where Claude Code finds them. Only
// tests set another place, so that they do not depend on the machine: those of
// this package here, and those of e2e when they link the program. It is no flag
// and no variable of the environment, because nobody may switch the check off.
var managedSettings string

// capFlag is the flag that says what a night may cost, by the way of paying.
func capFlag(onPlan bool) string {
	if onPlan {
		return "--max-plan-budget"
	}
	return "--max-budget"
}

// checkPlan looks at the flags that only one way of paying has.
func (o serveOptions) checkPlan() error {
	switch {
	case !o.plan.on && o.plan.dir != "":
		return errors.New("--claude-dir is for a runner with --on-plan")
	case !o.plan.on && o.plan.unknown:
		return errors.New("--allow-unknown-extra-usage is for a runner with --on-plan")
	case !o.plan.on:
		return nil
	case len(o.starters) != 1:
		return errors.New("--on-plan draws on one person's subscription, and only that person may use it: give exactly one --allow-starter, the owner of the login")
	}
	return nil
}

// login is how Claude Code is signed in, and program where it is.
func (o serveOptions) login(creds map[string]string) (l plan.Login, program string, err error) {
	l = plan.Login{Token: creds[credClaudeToken]}
	if o.plan.dir != "" {
		if l.Token != "" {
			return l, "", fmt.Errorf("--claude-dir and the token (%s) are two logins; keep one", credClaudeToken)
		}
		if l.Dir, err = filepath.Abs(o.plan.dir); err != nil {
			return l, "", err
		}
	} else if l.Token == "" {
		return l, "", fmt.Errorf("--on-plan needs the owner's login: the token of claude setup-token (%s), or --claude-dir", credClaudeToken)
	}
	if program, err = exec.LookPath(cmp.Or(o.plan.program, "claude")); err != nil {
		return l, "", fmt.Errorf("--on-plan needs Claude Code on this machine (--claude): %w", err)
	}
	program, err = filepath.Abs(program)
	return l, program, err
}

// signedIn says why Claude Code would not use the owner's login here. It asks
// the program and not the model, so it costs nothing of the plan.
func (o serveOptions) signedIn(ctx context.Context, creds map[string]string) error {
	if !o.plan.on {
		return nil
	}
	l, program, err := o.login(creds)
	if err != nil {
		return err
	}
	return plan.SignedIn(ctx, plan.Config{Program: program, Login: l, Managed: managedSettings, Dir: filepath.Join(o.stateDir, "login")})
}

// newPlanHost puts Claude Code on this machine between the runner and the
// sandboxes. proxy is all that a sandbox reaches.
func newPlanHost(o serveOptions, runDir string, creds map[string]string, boxes runner.Launcher, proxy runner.Meter, prices *priceBook, secrets *runner.Secrets, author string, say func(string)) (*plan.Host, error) {
	box, ok := boxes.(plan.Box)
	if !ok {
		return nil, fmt.Errorf("--sandbox %s does not go with --on-plan", o.sandbox)
	}
	l, program, err := o.login(creds)
	if err != nil {
		return nil, err
	}
	serve := o.plan.self
	if len(serve) == 0 {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		serve = []string{self, "run", "exec", "--"}
	}
	return plan.New(plan.Config{
		Dir: filepath.Join(runDir, "claude"), Logs: filepath.Join(runDir, "live"), Live: filepath.Join(o.stateDir, "live.log"),
		Program: program, Login: l, Managed: managedSettings, Model: o.model, Effort: o.effort, OutputTokens: o.outputTokens, Serve: serve,
		AllowUnknown: o.plan.unknown, Box: box, Proxy: proxy, Prices: prices, Log: say, Metrics: o.metrics.plan, Blank: secrets.Blank,
		Hide: func(email string) {
			if !strings.EqualFold(email, author) { // the operator has made that one public
				secrets.Hide(email, "the e-mail address of the Claude account")
			}
		},
	})
}

// newRunExecCmd serves the tools of one agent that runs on this machine, with
// --on-plan. The runner has Claude Code start it, and nobody else has a use
// for it.
func newRunExecCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "exec -- <command>...",
		Short:       "Serve an agent's tools over MCP, with a command that reaches its sandbox",
		Annotations: local(),
		Hidden:      true,
		Args:        cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dropCredentials() // whatever Claude Code passes on
			return plan.Serve(cmd.Context(), args, os.Environ(), os.Stdin, os.Stdout)
		},
	}
}
