package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/rates"
	rules "github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan"
	"github.com/sunstoneinstitute/worklode/internal/runner/prompt"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
)

// The credentials of a runner. Each comes from the variable, from the file
// that the variable with _FILE after it names, or from the file of this name
// in the credentials directory, which is how systemd hands them over.
const (
	credWorklode     = "LODE_TOKEN"
	credGitHubToken  = "LODE_RUNNER_GITHUB_TOKEN"
	credGitHubAppKey = "LODE_RUNNER_GITHUB_APP_KEY"
	credProviderKey  = "LODE_RUNNER_PROVIDER_KEY"
	credClaudeToken  = "LODE_RUNNER_CLAUDE_TOKEN"
	credDirectory    = "CREDENTIALS_DIRECTORY"
)

var credentialFiles = map[string]string{
	credWorklode:     "lode-token",
	credGitHubToken:  "github-token",
	credGitHubAppKey: "github-app-key",
	credProviderKey:  "provider-key",
	credClaudeToken:  "claude-token",
}

type serveOptions struct {
	runID        int64 // 0 means one run after another
	stateDir     string
	githubRepo   string
	appID        string
	userToken    bool
	environment  string
	deployFlow   string
	sandbox      string
	image        string
	limits       sandbox.Limits
	account      accountOptions // of the agents' Docker
	model        string
	effort       string
	outputTokens int
	author       string
	providerURL  string
	credentials  string
	parallel     int
	interval     time.Duration
	plan         planOptions
	maxBudget    int64    // for this way of paying, in millionths of a USD; 0 is no limit
	starters     []string // who may start a run here; empty is everybody
	stop         stopOptions
	metricsAt    string // where the metrics are served; empty is nowhere
	metrics      runMetrics
	// night says why a run without a task yet does not fit into the night. It is
	// nil with a run's number.
	night func(context.Context, *cli.Client, model.Run) error

	// Only tests change these.
	gitURL, githubURL string
	askEvery          time.Duration // how long it rests between two looks for a run
}

// stopOptions says how the runner goes when it is asked to by a service
// manager.
type stopOptions struct {
	within      time.Duration // from the signal to the end of the process
	leaveAgents bool
}

func newRunServeCmd() *cobra.Command {
	o := serveOptions{askEvery: time.Minute}
	var maxBudget, maxPlanBudget string
	cmd := &cobra.Command{
		Use:         "serve [run]",
		Annotations: local(),
		Short:       "Drive one run, or each in turn, from this machine: start the agents, push their work, merge what passes",
		Long: `Drive one run, or each in turn, from this machine: start the agents, push their work, merge what passes.

Without a number it stays up and drives whichever run is meant for its
repository, one after another, so that a person can start a run from anywhere
with lode run start. It takes the oldest one whose projects work in
--github-repo and that no other runner drives, and first the one it drove
itself before a restart. With nothing to do it asks the server once a minute.
A run it has to refuse is named once and skipped. It reads its credentials
again for each run.

Whoever may start runs on the server decides what such a runner spends. So it
needs --max-budget, the most that the runs of one night may cost together, and
takes the runs of everybody unless --allow-starter names who may start them
here. A run by somebody else is skipped. So is one whose budget, on top of what
the last runs have spent, is more than --max-budget. The runner says once when
it can be taken.

A run that is over counts until 20 hours after its first task, and at least
until 8 hours after its end. It does not matter when a person started it. A run
that is not over counts with its whole budget, however long ago it began. Of two
that have no task yet, the one with the larger number waits. Every run in the
projects that work in --github-repo counts, whichever machine drove it, by the
server's records and clock. Without them no run gets its first task. One that
has a task goes on.

With a number both flags are optional. --max-budget is then the most that this
one run may cost, whatever others have spent that night. What it spends still
counts for the night of a runner that has no number.

The runner holds the credentials that no agent may see. Each one comes from
one of three places: a variable, a file that the same variable with _FILE after
it names, or a file in $CREDENTIALS_DIRECTORY, where systemd's LoadCredential
puts it.

  LODE_TOKEN                  lode-token       the Worklode token of this machine's own account
  LODE_RUNNER_PROVIDER_KEY    provider-key     the model provider's key
  LODE_RUNNER_CLAUDE_TOKEN    claude-token     with --on-plan, in place of that key: what claude setup-token printed
  LODE_RUNNER_GITHUB_APP_KEY  github-app-key   the private key of the GitHub App named by --github-app
  LODE_RUNNER_GITHUB_TOKEN    github-token     an App's own token (ghs_...) instead of its key

A person's login works too in place of the machine's own account, but only for
the runs that this person started.

It takes them out of its environment, so no program that it starts has them.
Files are safer: every program of the same user can read the environment that a
process was started with.

With --on-plan the agents draw on a person's own Claude subscription, and nobody
pays per token. Claude Code then runs on this machine, signed in as that person,
and talks to Anthropic itself. It has no tools but those that work in the task's
sandbox, and no sandbox sees the login. The person makes a token for it with
claude setup-token, or signs in to a directory of the runner's own with
CLAUDE_CONFIG_DIR=<directory> claude auth login and names that with --claude-dir.
The token is the better way. With a directory Claude Code tells the agents the
e-mail address of the account. The runner then takes that address out of its
logs and reports, and does not push a commit that holds it, unless --author
names it. That goes for a commit too which the owner made with that address on a
task's branch. The conversation of an agent stays in the directory until its
sandbox is removed.

Before each start of an agent the runner asks Claude Code which login it uses,
and takes no other than this one. An API key or a second login that Claude Code
finds on this machine stops the run. So do settings for Claude Code that an
administrator made (/etc/claude-code), and a login directory that does not
belong to a personal subscription (Pro, Max or Ultra). Of a token Claude Code
does not say what kind of subscription it belongs to.

Such a runner needs exactly one --allow-starter: the owner of the login. It
drives only the runs that this person started with lode run start --on-plan, and
they take only tasks which that person filed, named, or was assigned before the
run started. Nothing can check that the login belongs to that person: that is
your word.

Extra usage must be switched off for that account, at claude.ai under Settings,
Usage. The runner asks with one small request before the first task. When the
answer does not say clearly that it is off, the run ends there, and its report
says so first. It also ends at the first sign that answers are billed beyond the
plan, or could be. When an agent's answer does not say that it is off, all agents
stop until a new small request says that. This then holds for 70 minutes, and the
report has a sentence about it.

Some accounts get no word about extra usage at all. If you have seen on claude.ai
that it is off, --allow-unknown-extra-usage lets the runner go on without that
word. If you are wrong, the agents cost real money, up to --max-plan-budget in a
night. When the answer is that it is on, no flag helps.

Budgets still count on a plan, at list price, though nobody pays it. The runner
adds up what Claude Code says it used, so an agent may go over its limit by one
answer. That costs no money. --max-plan-budget takes the place of --max-budget,
so that one machine can have a value for each. Each counts only the runs that are
paid its way. The person who starts a run says which way that is, and a runner of
the other kind leaves it alone. An answer that is cut off counts by its length,
and rather too much. The small requests of the runner count for no task.

When a limit of the plan is reached, the agents keep their work and wait. They go
on when the limit resets, if that is before the run's time is up. Otherwise the
run ends, and its report names the time of the reset.

What every agent does can be read in live.log in the state directory, for
example with tail -F, and for one agent in runs/<run>/live. Nothing depends on
anybody reading along.

A service manager that stops such a runner must signal the runner alone, which
ends Claude Code itself: KillMode=mixed in systemd. By default systemd signals
every process of the unit, and the agents would be cut off at once.

An agent that finds a way out of its container is the account that Docker runs as.
If that is the runner's own, it can read everything above. So let a rootless
Docker of another account hold the containers, point DOCKER_HOST at its socket,
and name the account with --agents-account. That account must be allowed to do
nothing else on this machine. The runner has to be in its group, to reach the
socket, and it must not be in the runner's. The runner then refuses any other
Docker, its own account's above all. The two share no files: the work goes into a
container and out of it through Docker. Only the sockets on which the runner
listens for its agents are in a directory that both can get to:

  install -d -o <runner> -g <agents' group> -m 0710 <--sockets-dir>

Without the flag it says at the start whose Docker it uses, and goes on.

The GitHub App needs these permissions on the repository:

  Contents (read and write)         fetch it, and push the agents' branches
  Pull requests (read and write)    open and update theirs, make them ready or a draft, and merge them
  Actions (read and write)          read failed logs, repeat failed jobs and deploys
  Checks (read)                     see what passed
  Commit statuses (read)            the same, for older kinds of checks
  Deployments (read)                see whether a merge arrived (--environment)

Without Deployments, --deploy-workflow names the workflow that deploys a push to
the default branch. When it succeeds on the merge, or on a later commit, that
counts as the deploy. The runner takes the workflow's word for it: nobody has
seen the service run, and a task that waits for this one on dev does not hear of
it. A workflow that may skip its jobs and still succeed does not fit.

The runner asks for one of each before the first task. When GitHub refuses, it
says which permission is missing and starts nothing. It never needs Workflows:
a change to .github/workflows is left to a person.

Not confirmed: whether these are enough for a merge queue. The runner puts pull
requests in the queue and takes them out. When GitHub refuses that, or does not
make a pull request ready or a draft, the change is left to a person, and its
note has GitHub's answer.

An agent reaches the model and the Worklode server through the runner, and
nothing else. Its packages come from the runner too: those that the lock files
on the project's default branch name with their hashes (go.sum, go.work.sum,
pnpm-lock.yaml, uv.lock and pip's requirements files, wherever they are). The
runner keeps what it fetched in packages/ in its state directory, which can be
deleted while no run is on. A project names more hosts in .worklode/egress.txt
on its default branch, one on each line; package registries stay closed. A task
that needs a new dependency is left to a person. The runner refuses
a server that answers without a token: an agent could drop its own there and
do more than its task allows.

Unfinished work is kept on GitHub, in branches below worklode/saved/. In a
repository with a workflow that runs on every push, let it leave them out:
branches-ignore: ['worklode/saved/**']. Such a copy is deleted once its task has
landed, if every version of every file in it is part of what landed. Any other
copy stays, and the run's report names it. Every commit that the runner pushes
ends with the line Worklode-Run and the run's number, and so does every pull
request it opens.

A review that requests changes sends a pull request that a run opened back: the
next run gives its task to an agent again. The agent is told what people have
written there since the last push of a run, by whom and when, if they may write
to the repository. When GitHub does not tell the runner who may, nobody counts.

A repository that names no required checks gets the careful reading: a change
merges once every check of its newest commit has passed and none has started
for a minute. When no check appears within ten minutes, it is left to a person.

A pull request of a run is a draft for as long as the run may still push to it,
because GitHub merges no draft. The run makes it ready once its checks have
passed. One that a person gets as a draft is not finished, and its note says why.
So the checks have to run on drafts too. When none does, the change is left to a
person after ten minutes, or after half an hour when the repository requires one.
A repository that cannot have drafts gets no run.

A person who makes such a draft ready, or tells GitHub to merge it, does not stop
the run: before its next push it takes the pull request out of the merge queue,
takes the order back and makes it a draft again. The note says whose order that
was, for which commit, and whether the change is still the same. A pull request
that the run cannot make a draft gets no push. The work is then kept in a copy.
If somebody orders the merge in the seconds of a push, and GitHub merges before
the run can take that back, the report begins with that.

A draft that a person made is theirs until somebody makes it ready again. No
run pushes to it or merges it, also when its task is named with --task or a
review requests changes on it. So is a pull request that a person has opened for
the branch of a task. GitHub says who did either. Another App counts as a person,
so a run under a new App leaves alone what the old one opened. With
--allow-user-token a person and the run have the same login. The next run then
also leaves alone what an earlier one made a draft again and did not finish.

Without a merge queue, nothing tests a change together with what landed after
its checks. The runner then rebases it and waits for its checks again, unless
one of the two changed documents only.

With --metrics-listen it serves Prometheus metrics at /metrics: how its agents,
its tasks and its calls to the model came out, what they cost, and whether a
service it needs has stopped answering. Nobody has to log in there, so the
address must be of this machine alone or of its tailnet.

One runner drives a run. It keeps a small state directory, and a runner that is
started again on the same directory goes on where the last one stopped. The end
of each agent's log stays there, in runs/<run>/logs.

This machine needs git 2.38 or newer. With an older one the run cannot tell what
is new in a change after a rebase, so it leaves more to a person. Update the
Worklode server before the runner: an older server does not know all that a newer
runner tells it.

An interrupt starts nothing new and leaves once the running agents are done. A
second one saves their work and kills them. SIGTERM is the first and then, in
time for --stop-timeout, the second. With --leave-agents it leaves the agents
running instead, for a restart: they wait for the next runner whenever they
need the model. On a plan Claude Code ends with the runner in any case, and the
next runner goes on with the same conversation.`,
		Example: `  lode run serve 12 --github-repo acme/shop --github-app 123456 --model <model> \
    --image <worker image> --author "Acme agents <agents@acme.example>"
  lode run serve --github-repo acme/shop --github-app 123456 --model <model> \
    --image <worker image> --author "Acme agents <agents@acme.example>" \
    --max-budget 50 --allow-starter alice --allow-starter bob
  lode run serve --github-repo acme/shop --github-app 123456 --model <model> \
    --image <worker image> --author "Acme agents <agents@acme.example>" \
    --on-plan --max-plan-budget 400 --allow-starter alice`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var err error
			caps := map[bool]int64{}
			for name, text := range map[string]string{"max-budget": maxBudget, "max-plan-budget": maxPlanBudget} {
				if text == "" {
					continue
				}
				if caps[name == "max-plan-budget"], err = parseUSD(name, text); err != nil {
					return err
				}
			}
			o.maxBudget = caps[o.plan.on]
			if err := o.checkPlan(); err != nil {
				return err
			}
			if len(args) == 0 {
				if o.maxBudget == 0 {
					return fmt.Errorf("without a number it drives runs that others start: say with %s what those of one night may cost together, in USD", capFlag(o.plan.on))
				}
				return runServe(cmd, o)
			}
			if o.runID, err = strconv.ParseInt(args[0], 10, 64); err != nil || o.runID <= 0 {
				return fmt.Errorf("a run is named by its number, not %q; see `lode run list`", args[0])
			}
			return runServe(cmd, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.stateDir, "state-dir", "", "the runner's own directory (default $STATE_DIRECTORY, or ~/.local/state/worklode/runner)")
	f.StringVar(&o.githubRepo, "github-repo", "", "the repository it works in, as owner/name (required)")
	f.StringVar(&o.appID, "github-app", "", "the id of the GitHub App it acts as")
	f.BoolVar(&o.userToken, "allow-user-token", false, "accept a GitHub token that belongs to a person; CI may then treat the agents' changes as that person's, and give them what it gives that person")
	f.StringVar(&o.environment, "environment", "dev", "the GitHub environment a merge deploys to; empty when the repository does not deploy")
	f.StringVar(&o.deployFlow, "deploy-workflow", "", "instead of --environment: the file name of the workflow that deploys, like deploy.yml, whose success counts as the deploy")
	f.StringVar(&o.sandbox, "sandbox", "docker", "what an agent runs in: docker, or process, which isolates nothing, takes claude and lode from PATH, and is for tests")
	f.StringVar(&o.image, "image", "", "the worker image for --sandbox docker, as scripts/worker-image.sh prints it")
	f.StringVar(&o.account.name, "agents-account", "", "the Unix account that the agents' Docker runs as; the runner refuses any other Docker, and starts nothing under its own account")
	f.StringVar(&o.account.sockets, "sockets-dir", "", "with --agents-account: a directory that this account can pass and nobody else, for the sockets between the runner and its agents")
	f.StringVar(&o.model, "model", "", "the model the agents use (required)")
	f.StringVar(&o.effort, "effort", "", "the agents' reasoning effort (default: the model's own)")
	f.IntVar(&o.outputTokens, "max-output-tokens", 32_000, "the longest answer an agent may ask the model for; each call holds back the money for it")
	f.StringVar(&o.author, "author", "", `who the agents' commits are by, as "Name <address>" (required)`)
	f.StringVar(&maxBudget, "max-budget", "", "the most that the runs of one night may cost together, in USD, e.g. 40 (required without a number; with one, the most that run may cost)")
	f.StringArrayVar(&o.starters, "allow-starter", nil, "drive only runs that this person started, by the name lode run show prints; may be repeated, except with --on-plan")
	f.BoolVar(&o.plan.on, "on-plan", false, "let the agents draw on a person's own Claude subscription in place of a key; needs that person's login")
	f.StringVar(&maxPlanBudget, "max-plan-budget", "", "with --on-plan, in place of --max-budget: the same at list price, which nobody pays")
	f.StringVar(&o.plan.dir, "claude-dir", "", "with --on-plan, in place of a token: the CLAUDE_CONFIG_DIR in which the owner signed in to Claude Code; the agents then learn the account's e-mail address")
	f.BoolVar(&o.plan.unknown, "allow-unknown-extra-usage", false, "with --on-plan: work also when Claude does not say whether extra usage is switched off; if it is on, this costs real money")
	f.StringVar(&o.plan.program, "claude", "", "with --on-plan: the program Claude Code on this machine (default: claude in PATH)")
	f.StringVar(&o.providerURL, "provider-url", "https://api.anthropic.com", "the model provider's address")
	f.StringVar(&o.credentials, "credentials-dir", "", "directory with the credential files (default $CREDENTIALS_DIRECTORY)")
	f.IntVar(&o.parallel, "parallel", 4, "how many tasks it works on at the same time, so that a slow one holds nobody up")
	f.DurationVar(&o.interval, "interval", 15*time.Second, "how long it rests between two looks at everything")
	f.DurationVar(&o.stop.within, "stop-timeout", 10*time.Minute, "how long it may take to leave after SIGTERM; a service manager must wait longer than this")
	f.BoolVar(&o.stop.leaveAgents, "leave-agents", false, "leave the agents running after SIGTERM, for the next runner on this directory")
	f.StringVar(&o.metricsAt, "metrics-listen", "", "serve Prometheus metrics on this address of the machine itself or its tailnet, e.g. 127.0.0.1:9464 (default: nowhere)")
	limits := flag.NewFlagSet("", flag.ContinueOnError)
	o.limits.AddFlags(limits)
	f.AddGoFlagSet(limits)
	f.StringVar(&o.githubURL, "github-url", "https://api.github.com", "GitHub's API, for tests")
	f.StringVar(&o.gitURL, "git-url", "", "the repository to fetch from and push to, without a credential, for tests")
	for _, name := range []string{"github-repo", "model", "author"} {
		_ = cmd.MarkFlagRequired(name) // only fails for a flag that does not exist
	}
	cmd.MarkFlagsMutuallyExclusive("environment", "deploy-workflow")
	cmd.MarkFlagsMutuallyExclusive("on-plan", "provider-url")
	for _, name := range []string{"github-url", "git-url"} {
		_ = f.MarkHidden(name)
	}
	return cmd
}

func runServe(cmd *cobra.Command, o serveOptions) error {
	if o.stop.within <= 0 || o.interval <= 0 {
		return errors.New("--stop-timeout and --interval must be positive times, like 10m")
	}
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	say := lines(cmd.OutOrStdout())
	if o.metricsAt != "" {
		at, err := metricsAddress(o.metricsAt)
		if err != nil {
			return err
		}
		o.metrics = serveMetrics(ctx, at, 30*time.Second, say)
	}
	sigs := make(chan os.Signal, 4)
	if o.runID == 0 {
		signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(sigs)
		return serveAll(ctx, cmd, o, credentialVariables(), sigs, say)
	}
	creds, c, cfg, err := connect(cmd, o, os.Getenv)
	if err != nil {
		return err
	}
	if o.stateDir, err = stateDir(o.stateDir); err != nil {
		return err
	}
	if err := o.signedIn(ctx, creds); err != nil {
		// A run with agents still gets a runner: it ends the run and saves their
		// work.
		if left, _ := runner.Unfinished(o.stateDir, o.githubRepo); !slices.Contains(left, o.runID) {
			return err
		}
	}
	if err := o.whose(ctx, say); err != nil {
		return err
	}
	s, err := newServed(ctx, o, creds, c, cfg, say)
	if err != nil {
		return err
	}
	defer s.close()
	go s.prices.keep(ctx, time.Hour)

	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	_, err = drive(ctx, s.runner, sigs, o.stop, say)
	return err
}

// connect reads the credentials, and leaves none of them in the environment.
func connect(cmd *cobra.Command, o serveOptions, getenv func(string) string) (map[string]string, *cli.Client, cli.Config, error) {
	defer dropCredentials()
	creds, err := readCredentials(cmp.Or(o.credentials, getenv(credDirectory)), getenv)
	if err != nil {
		return nil, nil, cli.Config{}, err
	}
	c, cfg, err := newAPIClientWithConfig(cmd)
	return creds, c, cfg, err
}

// credentialVariables returns what the environment says about the credentials
// now. It is taken out of the environment when they are read first.
func credentialVariables() func(string) string {
	now := map[string]string{credDirectory: os.Getenv(credDirectory)}
	for name := range credentialFiles {
		now[name], now[name+"_FILE"] = os.Getenv(name), os.Getenv(name+"_FILE")
	}
	return func(name string) string { return now[name] }
}

// lines returns a function that prints one line for a thing that happened.
// The runner's jobs call it at the same time.
func lines(out io.Writer) func(string) {
	var mu sync.Mutex
	return func(line string) {
		mu.Lock()
		defer mu.Unlock()
		cli.Fprintln(out, cli.LocalTime(time.Now()), line)
	}
}

// readCredentials takes the credentials from dir and the environment. The
// Worklode token goes into the variable that the client's configuration reads.
func readCredentials(dir string, getenv func(string) string) (map[string]string, error) {
	got := map[string]string{}
	for name, file := range credentialFiles {
		value, from := getenv(name), ""
		if value != "" {
			from = name
		}
		read := func(path, what string) error {
			b, err := os.ReadFile(path) //nolint:gosec // the operator names it
			if err != nil {
				return fmt.Errorf("read the credential %s: %w", what, err)
			}
			if from != "" {
				return fmt.Errorf("%s and %s both give the same credential; keep one", from, what)
			}
			if value = strings.TrimSpace(string(b)); value == "" {
				return fmt.Errorf("the credential in %s is empty", path)
			}
			from = what
			return nil
		}
		if path := getenv(name + "_FILE"); path != "" {
			if err := read(path, name+"_FILE"); err != nil {
				return nil, err
			}
		}
		if dir != "" {
			path := filepath.Join(dir, file)
			if _, err := os.Stat(path); err == nil {
				if err := read(path, path); err != nil {
					return nil, err
				}
			}
		}
		got[name] = value
	}
	if got[credWorklode] != "" {
		if err := os.Setenv(credWorklode, got[credWorklode]); err != nil {
			return nil, err
		}
	}
	return got, nil
}

// dropCredentials takes everything that may hold a credential out of the
// environment that git, docker and a sandbox inherit.
func dropCredentials() {
	names := []string{credDirectory, "GITHUB_TOKEN", "GH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}
	for name := range credentialFiles {
		names = append(names, name, name+"_FILE")
	}
	for _, name := range names {
		_ = os.Unsetenv(name) // only fails for a name that is not one
	}
}

// admit says why this machine does not drive a run, by its own flags.
func (o serveOptions) admit(r model.Run) error {
	switch {
	case o.maxBudget > 0 && r.Limits.BudgetMicros > o.maxBudget:
		return fmt.Errorf("its budget is %s, and this runner takes up to %s (%s)",
			cli.USD(r.Limits.BudgetMicros), cli.USD(o.maxBudget), capFlag(o.plan.on))
	case len(o.starters) > 0 && !slices.Contains(o.starters, r.AuthorizedBy):
		return fmt.Errorf("%s started it, and this runner only takes runs of %s (--allow-starter)", r.AuthorizedBy, strings.Join(o.starters, ", "))
	}
	return nil
}

// githubAccess is what the runner acts on GitHub with. granted is set for an
// App: what it may do there, see runner.GitHubConfig.
type githubAccess struct {
	token   runner.Credential
	granted func(context.Context) (map[string]string, error)
}

func (o serveOptions) github(a githubAccess) (*runner.GitHubREST, error) {
	return runner.NewGitHub(runner.GitHubConfig{
		Repository: o.githubRepo, Token: a.token, Granted: a.granted, BaseURL: o.githubURL, Environment: o.environment, DeployWorkflow: o.deployFlow,
	})
}

// githubCredential returns what the credentials given here allow.
func githubCredential(o serveOptions, creds map[string]string) (githubAccess, error) {
	token, key := creds[credGitHubToken], creds[credGitHubAppKey]
	switch {
	case token != "" && (key != "" || o.appID != ""):
		return githubAccess{}, errors.New("give a GitHub token or a GitHub App, not both")
	case token != "" && !strings.HasPrefix(token, "ghs_") && !o.userToken:
		return githubAccess{}, fmt.Errorf("the GitHub token (%s) is not an App's, so GitHub takes the agents' changes for a person's: "+
			"use a GitHub App, or allow it with --allow-user-token", credGitHubToken)
	case token != "":
		return githubAccess{token: runner.FixedToken(token)}, nil
	case o.appID != "" && key != "":
		parsed, err := githubauth.ParseAppPrivateKey([]byte(key))
		if err != nil {
			return githubAccess{}, err
		}
		app := &githubauth.AppAuth{AppID: o.appID, Key: parsed, BaseURL: o.githubURL}
		return githubAccess{
			token:   runner.AppToken(app, o.githubRepo, time.Now),
			granted: func(ctx context.Context) (map[string]string, error) { return app.Permissions(ctx, o.githubRepo) },
		}, nil
	case o.appID != "" || key != "":
		return githubAccess{}, fmt.Errorf("a GitHub App needs both --github-app and its private key (%s)", credGitHubAppKey)
	}
	return githubAccess{}, fmt.Errorf("the runner needs a GitHub App (--github-app and %s) or a token (%s)", credGitHubAppKey, credGitHubToken)
}

// served is a runner with everything it runs on.
type served struct {
	runner *runner.Runner
	meter  *meter.Meter
	host   *plan.Host // nil with a key
	prices *priceBook
	say    func(string)
}

// check looks at everything that does not depend on a run.
func (o serveOptions) check(creds map[string]string) (author *mail.Address, github githubAccess, err error) {
	author, err = mail.ParseAddress(o.author)
	if err != nil || author.Name == "" {
		return nil, github, fmt.Errorf("--author must be like %q", "Acme agents <agents@acme.example>")
	}
	if strings.Contains(o.deployFlow, "/") {
		return nil, github, errors.New("--deploy-workflow is only the file's name, like deploy.yml")
	}
	if o.plan.on {
		if _, _, err = o.login(creds); err != nil {
			return nil, github, err
		}
	} else if creds[credProviderKey] == "" {
		return nil, github, fmt.Errorf("the runner needs the model provider's key (%s)", credProviderKey)
	}
	if github, err = githubCredential(o, creds); err != nil {
		return nil, github, err
	}
	_, err = newLauncher(o, o.stateDir, func(int64) string { return "" })
	return author, github, err
}

func newServed(ctx context.Context, o serveOptions, creds map[string]string, c *cli.Client, cfg cli.Config, say func(string)) (*served, error) {
	author, github, err := o.check(creds)
	if err != nil {
		return nil, err
	}
	if o.stateDir, err = stateDir(o.stateDir); err != nil {
		return nil, err
	}
	runDir := filepath.Join(o.stateDir, "runs", strconv.FormatInt(o.runID, 10))
	meterDir := filepath.Join(runDir, "meter")
	if err := os.MkdirAll(meterDir, 0o700); err != nil {
		return nil, fmt.Errorf("make the state directory: %w", err)
	}

	s := &served{say: say, prices: &priceBook{ask: c.ModelPrices, file: filepath.Join(o.stateDir, "prices.json"), say: say}}
	if err := s.prices.start(ctx, o.model); err != nil {
		return nil, err
	}
	gh, err := o.github(github)
	if err != nil {
		return nil, err
	}
	secrets := runner.NewSecrets(slices.Collect(maps.Values(creds))...)
	rc := repoConfig(o, github.token, author)
	rc.Secrets = secrets
	repo, err := runner.NewRepo(rc)
	if err != nil {
		return nil, err
	}
	agentServer, plain, err := agentServer(cfg.ServerURL)
	if err != nil {
		return nil, err
	}
	sockets, group, err := o.socketsDir(runDir)
	if err != nil {
		return nil, err
	}
	mc := meter.Config{
		Dir: meterDir, Sockets: sockets, SocketsGroup: group,
		ProviderURL: o.providerURL, ProviderKey: creds[credProviderKey], Prices: s.prices, Plain: plain,
		Hosts: allowedHosts(repo, cfg.ServerURL), AheadMicros: aheadMicros,
		// The runner that knows the agents is made below, and starts none before.
		Locks:    lockFiles(repo, func(agent int64) string { return s.runner.Branch(agent) }),
		Packages: filepath.Join(o.stateDir, "packages"),
		Metrics:  o.metrics.meter,
		Log:      slog.New(slog.NewTextHandler(sayWriter(say), &slog.HandlerOptions{Level: slog.LevelWarn, ReplaceAttr: noTime})),
	}
	if o.plan.on {
		mc.ProviderURL, mc.ProviderKey, mc.NoModel = "", "", true
	}
	if s.meter, err = meter.New(mc); err != nil {
		return nil, err
	}
	admit := func(r model.Run) error {
		if err := o.admit(r); err != nil || o.night == nil || len(r.Attempts) > 0 {
			return err
		}
		return o.night(ctx, c, r)
	}
	launcher, err := newLauncher(o, runDir, s.meter.SocketDir)
	if err != nil {
		s.close()
		return nil, err
	}
	spends := runner.Meter(s.meter)
	if o.plan.on {
		if s.host, err = newPlanHost(o, runDir, creds, launcher, s.meter, s.prices, secrets, author.Address, say); err != nil {
			s.close()
			return nil, err
		}
		launcher, spends = s.host, s.host
	}
	s.runner, err = runner.New(runner.Config{
		RunID: o.runID, StateDir: o.stateDir, Repository: o.githubRepo,
		Server: &closedServer{Client: c, url: cfg.ServerURL}, GitHub: gh, Repo: repo, Launcher: launcher, Meter: spends,
		Decide: rules.Decide, Remember: rules.Remember, Review: rules.ReviewReason, PRText: prText, Secrets: secrets,
		PolicyVersion: rules.PolicyVersion, Admit: admit,
		Prompt: func(p model.AgentPurpose, a model.RunAttempt, check *rules.Check, want *rules.Requests) (string, error) {
			main, err := repo.DefaultBranch(ctx)
			if err != nil {
				return "", err
			}
			return prompt.For(prompt.Input{Purpose: p, Task: a.Task, Branch: a.Branch, DefaultBranch: "origin/" + main, Check: check, Requests: want})
		},
		Env:         agentEnv(o, agentServer, author),
		WorkspaceAt: o.workspaceAt,
		Log:         say, Metrics: o.metrics.runner, Parallel: o.parallel, Interval: o.interval,
	})
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func newLauncher(o serveOptions, runDir string, sockets func(agentID int64) string) (runner.Launcher, error) {
	switch o.sandbox {
	case "docker":
		return o.docker(runDir, sockets)
	case "process":
		if _, err := o.agentsAccount(); err != nil {
			return nil, err
		}
		return sandbox.NewProcess(sandbox.ProcessConfig{Dir: filepath.Join(runDir, "sandboxes"), Sockets: sockets, Logs: logsIn(runDir), Unsandboxed: true})
	}
	return nil, fmt.Errorf("--sandbox is docker or process, not %q", o.sandbox)
}

// logsIn is where the end of every agent's log is kept. Why an agent died is
// nowhere else.
func logsIn(runDir string) string { return filepath.Join(runDir, "logs") }

func (o serveOptions) docker(runDir string, sockets func(agentID int64) string) (*sandbox.Docker, error) {
	if o.image == "" {
		return nil, errors.New("--sandbox docker needs a worker image (--image); scripts/worker-image.sh builds one and prints its name")
	}
	account, err := o.agentsAccount()
	if err != nil {
		return nil, err
	}
	return sandbox.NewDocker(sandbox.DockerConfig{Image: o.image, Sockets: sockets, Dir: runDir, Logs: logsIn(runDir), Limits: o.limits, Account: account})
}

func prText(a model.RunAttempt, r runner.Result) (title, body string) {
	return rules.PRText(rules.PRInput{Run: a.RunID, Task: a.Task, TaskTitle: string(a.TaskTitle), Title: r.Title, Body: r.Body, Note: r.Note})
}

// close lets go of everything. The agents' sandboxes, if any are left, go on.
func (s *served) close() {
	if s.runner != nil {
		s.runner.Close()
	}
	if s.host != nil {
		s.host.Shutdown() // its programs go on where they were, in the next one
	}
	if err := s.meter.Shutdown(); err != nil {
		s.say("Trouble: close the meter: " + err.Error())
	}
}

func repoConfig(o serveOptions, github runner.Credential, author *mail.Address) runner.RepoConfig {
	rc := runner.RepoConfig{
		Dir: filepath.Join(o.stateDir, "repos", strings.ReplaceAll(strings.ToLower(o.githubRepo), "/", "+")+".git"),
		URL: "https://github.com/" + o.githubRepo + ".git", Token: github,
		AuthorName: author.Name, AuthorEmail: author.Address,
	}
	if o.gitURL != "" {
		rc.URL, rc.Token = o.gitURL, nil
	}
	return rc
}

// stateDir says where the runner keeps its state.
func stateDir(flag string) (string, error) {
	dir := cmp.Or(flag, os.Getenv("STATE_DIRECTORY"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("name the state directory with --state-dir: %w", err)
		}
		dir = filepath.Join(home, ".local", "state", "worklode", "runner")
	}
	return filepath.Abs(dir)
}

// agentEnv is everything a sandbox gets. Its key for the model works at the
// meter only. On a plan the model is not asked from there at all.
func agentEnv(o serveOptions, server string, author *mail.Address) func(taskToken, meterKey string) map[string]string {
	return func(taskToken, meterKey string) map[string]string {
		if o.plan.on {
			return map[string]string{
				"LODE_SERVER": server, "LODE_TOKEN": taskToken,
				"GIT_AUTHOR_NAME": author.Name, "GIT_AUTHOR_EMAIL": author.Address,
			}
		}
		env := map[string]string{
			"LODE_SERVER": server, "LODE_TOKEN": taskToken,
			"ANTHROPIC_AUTH_TOKEN": meterKey, "ANTHROPIC_MODEL": o.model,
			"CLAUDE_CODE_MAX_OUTPUT_TOKENS": strconv.Itoa(o.outputTokens),
			"GIT_AUTHOR_NAME":               author.Name, "GIT_AUTHOR_EMAIL": author.Address,
		}
		if o.effort != "" {
			env["CLAUDE_CODE_EFFORT_LEVEL"] = o.effort
		}
		return env
	}
}

// closedServer refuses to drive a run on a server that takes requests without a
// token. It asks before the first beat, because until then nothing starts, and
// a runner must be able to look after its agents while the server is away.
type closedServer struct {
	*cli.Client
	url    string
	closed bool // it was asked, and wants a token
}

func (c *closedServer) RunnerBeat(ctx context.Context, runID int64, in model.RunnerInput) (model.Run, error) {
	if !c.closed {
		if err := wantsToken(ctx, c.url); err != nil {
			return model.Run{}, err
		}
		c.closed = true
	}
	run, err := c.Client.RunnerBeat(ctx, runID, in)
	var no *cli.ClientError
	if in.Epoch == 0 && errors.As(err, &no) && no.Status == http.StatusForbidden {
		err = fmt.Errorf("%w: %w", runner.ErrMayNotDrive, err)
	}
	return run, err
}

// wantsToken returns runner.ErrOpenServer when the server lets anybody read.
func wantsToken(ctx context.Context, server string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(server, "/")+"/api/v1/runs?limit=1", nil)
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("ask the server whether it wants a token: %w", err)
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return nil
	case resp.StatusCode < 300:
		return runner.ErrOpenServer
	}
	return fmt.Errorf("ask the server whether it wants a token: it answered %s", resp.Status)
}

// agentServer is the Worklode server's address as an agent uses it. A server
// without TLS, in development, is reached through the meter by a name, because
// programs do not send localhost or an address through a proxy.
func agentServer(server string) (string, meter.PlainServer, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", meter.PlainServer{}, fmt.Errorf("the server's address %q is not a URL", server)
	}
	if u.Scheme != "http" {
		return server, meter.PlainServer{}, nil
	}
	addr := net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "80"))
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host) != nil {
		host = "worklode.internal"
	}
	u.Host = net.JoinHostPort(host, cmp.Or(u.Port(), "80"))
	return u.String(), meter.PlainServer{Host: u.Host, Addr: addr}, nil
}

// egressFile lists the hosts a project lets its agents reach (WL-REQ-29).
const egressFile = ".worklode/egress.txt"

// lockFiles reads the files that say which packages an agent may fetch: those of
// the commit its task's branch started from, and the newest ones. Both are the
// default branch's, so no agent can name a package.
func lockFiles(repo *runner.GitRepo, branch func(agent int64) string) func(int64) ([]meter.LockFile, error) {
	return func(agent int64) ([]meter.LockFile, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		files, err := repo.Files(ctx, branch(agent), meter.IsLockFile)
		locks := make([]meter.LockFile, len(files))
		for i, f := range files {
			locks[i] = meter.LockFile(f)
		}
		return locks, err
	}
}

// aheadMicros is what an agent may spend before the server knows of it, $2. Of
// a machine that never comes back, that much more than is known counts against
// the task. It is room for the calls between two reports, 15 seconds to a
// minute apart: one can hold about $0.80 while it runs.
const aheadMicros = 2_000_000

// allowedHosts is what an agent may reach besides the model and its packages:
// the hosts of these addresses, and what the project's default branch says.
func allowedHosts(repo *runner.GitRepo, urls ...string) func(int64) ([]string, error) {
	var own []string
	for _, raw := range urls {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "https" {
			own = append(own, u.Hostname())
		}
	}
	return func(int64) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		text, ok, err := repo.File(ctx, egressFile)
		if err != nil || !ok {
			return own, err
		}
		more, err := meter.ParseEgress(text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", egressFile, err)
		}
		return append(own[:len(own):len(own)], more...), nil
	}
}

// priceBook is the server's model prices, read again now and then. The last
// ones are kept on disk: a runner that starts while the server is away must
// still be able to look after the agents it finds.
type priceBook struct {
	ask  func(context.Context) ([]model.ModelPrice, error)
	file string
	say  func(string)

	mu   sync.Mutex
	list meter.PriceList
}

// Price is for meter.Prices.
func (b *priceBook) Price(name, speed string, day time.Time) (meter.Price, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.list.Price(name, speed, day)
}

// start reads the prices, and refuses a model that has none.
func (b *priceBook) start(ctx context.Context, name string) error {
	if err := b.read(ctx); err != nil {
		var kept []model.ModelPrice
		raw, ferr := os.ReadFile(b.file)
		if ferr == nil {
			ferr = json.Unmarshal(raw, &kept)
		}
		if ferr != nil {
			return fmt.Errorf("read the model prices: %w", err)
		}
		b.set(kept)
		b.say("Trouble: read the model prices: " + err.Error() + ". Using the last ones.")
	}
	if _, ok := b.Price(name, rates.Standard, time.Now()); !ok {
		return fmt.Errorf("the server has no price for the model %s, so nobody could tell what an agent spends", name)
	}
	return nil
}

func (b *priceBook) read(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	prices, err := b.ask(ctx)
	if err != nil {
		return err
	}
	if len(prices) == 0 {
		return errors.New("the server has none")
	}
	b.set(prices)
	raw, err := json.Marshal(prices)
	if err != nil {
		return err
	}
	if err := os.WriteFile(b.file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(b.file+".new", b.file)
}

func (b *priceBook) set(prices []model.ModelPrice) {
	var list meter.PriceList
	for _, p := range prices {
		if p.Currency != "USD" {
			continue // the budget is in USD
		}
		list = append(list, meter.Price{Model: p.Model, Speed: p.Speed, From: p.EffectiveFrom, Rates: rates.Rates{
			Input: p.InputMicros, CacheWrite5m: p.CacheWrite5mMicros, CacheWrite1h: p.CacheWrite1hMicros,
			CacheRead: p.CacheReadMicros, Output: p.OutputMicros,
		}})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list = list
}

// keep reads the prices again and again until ctx ends.
func (b *priceBook) keep(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := b.read(ctx); err != nil && ctx.Err() == nil {
				b.say("Trouble: read the model prices: " + err.Error() + ". Using the last ones.")
			}
		}
	}
}

// driven is what drive does to a runner. *runner.Runner is one.
type driven interface {
	Run(context.Context) error
	WindDown()
	Halt()
	Leave()
}

// drive runs r until it is done, and turns signals into a way to leave. left is
// whether one came.
func drive(ctx context.Context, r driven, sigs <-chan os.Signal, stop stopOptions, say func(string)) (left bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	var halt, cut, gone <-chan time.Time // each set once
	asked := 0
	for {
		select {
		case err := <-done:
			if err != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
				err = errors.New("the runner was cut off; a runner started again on the same state directory goes on from here")
			}
			return left, err
		case sig := <-sigs:
			left = true
			if sig == syscall.SIGTERM {
				if cut != nil {
					continue
				}
				cut = time.After(stop.within)
				if stop.leaveAgents {
					say("Leaving. The agents go on running.")
					r.Leave()
					continue
				}
				// Saving the work of every agent takes a while.
				halt = time.After(stop.within - min(stop.within/2, 3*time.Minute))
				if asked > 0 {
					continue
				}
			}
			switch asked++; asked {
			case 1:
				say("Winding down: nothing new starts. Interrupt again to save the agents' work and kill them.")
				r.WindDown()
			case 2:
				say("Saving the agents' work and killing them.")
				r.Halt()
			default:
				say("Leaving at once.")
				cancel()
				gone = time.After(10 * time.Second)
			}
		case <-halt:
			halt = nil
			say("The time to leave is nearly up. Saving the agents' work and killing them.")
			r.Halt()
		case <-cut:
			cut = nil
			cancel()
			gone = time.After(10 * time.Second)
		case <-gone:
			return left, errors.New("the runner did not stop in time; a runner started again on the same state directory goes on from here")
		}
	}
}

// sayWriter turns a program's log into lines of the runner's own.
type sayWriter func(string)

func (w sayWriter) Write(p []byte) (int, error) {
	w(strings.TrimSpace(string(p)))
	return len(p), nil
}

// noTime leaves the time out of a log line that gets one from say.
func noTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}
