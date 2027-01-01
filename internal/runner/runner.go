// Package runner drives an unattended run (WL-SPEC-86) from outside the
// server (WL-REQ-31). Each pass gathers the facts, asks internal/run what to
// do, and carries it out. The server owns the record and enforces the limits;
// the runner holds the credentials an agent must never see, and is the only
// thing that pushes, opens pull requests or merges.
//
// Everything outside the process sits behind an interface in this file, and
// time comes from Config.Now, so a whole night can be simulated.
package runner

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Server is the part of the Worklode API the runner uses. *cli.Client is one.
type Server interface {
	Run(ctx context.Context, id int64) (model.Run, error)
	RunnerBeat(ctx context.Context, runID int64, in model.RunnerInput) (model.Run, error)
	NextAttempt(ctx context.Context, runID int64, in model.NextAttemptInput) (model.NextAttemptResponse, error)
	StartAgent(ctx context.Context, runID, attemptID int64, in model.StartAgentInput) (model.StartAgentResponse, error)
	ReportAgent(ctx context.Context, runID, agentID int64, in model.ReportAgentInput) (model.RunAgent, error)
	UpdateAttempt(ctx context.Context, runID, attemptID int64, in model.UpdateAttemptInput) (model.RunAttempt, error)
	EndRun(ctx context.Context, runID int64, in model.EndRunInput) (model.Run, error)
	// GetReview returns a review with its threads and rounds, and as it came.
	GetReview(ctx context.Context, id int64) (model.Review, []byte, error)
}

// GitHub is what the runner asks of GitHub's REST API for one repository.
// Every write is safe to repeat: it checks what is already true first.
type GitHub interface {
	// PullRequest returns the pull request number, or when that is zero the
	// newest one of branch, or nil.
	// Its checks are the required ones, or all there are when the repository
	// requires none, and beside a failed one the failed jobs of its workflow
	// run. Logs are filled for the failed ones only. Where none is required,
	// ChecksDone means that every check there is has ended, a moment ago at
	// least. It is also set when there is none at all: that is no pass.
	PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error)
	// OpenPullRequest opens one for branch, as a draft, or updates the title and
	// body of the open one. When own has had one that is not open any more, or a
	// person has opened the one there is, it changes nothing and returns that.
	OpenPullRequest(ctx context.Context, branch, title, body string, own Own) (*run.PullRequest, error)
	// Yes says how pull request number stands for a merge, or when that is zero
	// the newest one of branch, read now. Without one it is empty.
	Yes(ctx context.Context, branch string, number int64) (Yes, error)
	// SetDraft makes a pull request a draft, or ready, and fails when it is not
	// open. A draft merges only from a merge queue that it is in already. Making
	// it one takes back an order to merge it once its checks pass, also when it
	// was one before.
	SetDraft(ctx context.Context, number int64, draft bool) error
	// Turned says who made a pull request a draft, or ready, the last time.
	Turned(ctx context.Context, number int64) (Turned, error)
	// RerunFailed repeats the failed jobs of a workflow run. It returns
	// ErrRunBusy while others of its jobs are still under way.
	RerunFailed(ctx context.Context, runID int64) error
	// Merge queues or merges the pull request if its head is still headSHA.
	// It returns ErrHeadMoved when it is not. From until on it begins nothing
	// and returns ErrTooLate; a zero until is no limit.
	Merge(ctx context.Context, number int64, headSHA string, until time.Time) error
	// Unqueue takes it out of the merge queue; not queued is no error.
	Unqueue(ctx context.Context, number int64) error
	// Deploy says how the deploy to dev of a commit on the default branch does.
	Deploy(ctx context.Context, sha string) (Deploy, error)
	// Landed returns when a pull request merged, and the files it changed: only
	// their names and what happened to them.
	Landed(ctx context.Context, number int64) (at time.Time, files []run.DiffFile, err error)
	// DefaultBranchHead returns the newest commit on the default branch.
	DefaultBranchHead(ctx context.Context) (string, error)
}

// Own says which pull requests of its branch are an attempt's. It has one at
// most: a person who has closed or merged that does not want another one.
type Own struct {
	Number int64     // zero while it is not known
	Since  time.Time // when the attempt began
	Heads  []string  // the commits it has pushed
}

// Is reports whether a pull request is the attempt's.
func (o Own) Is(number int64, head string, opened time.Time) bool {
	if o.Number != 0 {
		return number == o.Number
	}
	return slices.Contains(o.Heads, head) || !o.Since.IsZero() && !opened.Before(o.Since)
}

// MaxBundle is how large a bundle from a sandbox may be, in bytes. A Repo takes
// no larger one over, and a Launcher writes none.
const MaxBundle = 512 << 20

// Repo is the runner's own bare copy of a repository. An agent never touches
// it, and nothing in an agent's workspace is trusted: work comes out of a
// sandbox as a git bundle, and goes in as a fresh clone.
type Repo interface {
	// Prepare fills an empty directory with a clone on branch, starting from
	// the branch's saved work when there is any, else from the default branch.
	// The clone has no credentials and no remote that accepts a push.
	Prepare(ctx context.Context, dir, branch string) error
	// Save takes the commits and the uncommitted snapshot from a bundle an
	// exporter wrote. It never drops work: when branch has moved elsewhere,
	// both sides are kept. It returns the branch's new head.
	Save(ctx context.Context, branch, bundle string) (Saved, error)
	// Push sends branch to GitHub, only if the remote is where the runner last
	// left it. It returns ErrHeadMoved when somebody else pushed, and
	// ErrWorkflowChange or a SecretError when no machine may push it, and the
	// latter when both hold.
	Push(ctx context.Context, branch string) (sha string, err error)
	// PushSaved keeps unfinished work on GitHub under another name, and
	// returns that name for the report. A newer copy replaces the one of the
	// same attempt, and no other. Like Push, it refuses work with a change of a
	// workflow in it.
	PushSaved(ctx context.Context, branch string) (name string, err error)
	// DropSaved removes that copy, once everything in it is on the branch. It
	// returns ErrHeadMoved, and removes nothing, when GitHub does not show that.
	DropSaved(ctx context.Context, branch string) error
	// Pack writes everything kept of branch to base+".bundle", for git fetch,
	// and to base+".patch", for reading: work that must not reach GitHub, or
	// cannot. It replaces both files whole. A SecretError means that they are
	// there, and hold a credential.
	Pack(ctx context.Context, branch, base string) error
	// Rebase moves branch onto the default branch. It returns ErrConflict and
	// changes nothing when that needs a person or an agent.
	Rebase(ctx context.Context, branch string) (sha string, err error)
	// Diff is the change branch makes, for run.ReviewReason and the pull
	// request.
	Diff(ctx context.Context, branch string) (run.Diff, error)
	// Same reports whether two commits of branch make the same change, each to
	// the default branch as it was when it left that. An empty now is the work on
	// branch. When it cannot tell, or was is not here, they do not.
	Same(ctx context.Context, branch, was, now string) (bool, error)
}

// The refs a sandbox's bundle may carry beside refs/heads/<branch>. Any other
// ref in it is ignored.
const (
	// SnapshotRef is the snapshot of uncommitted and untracked files. Its
	// first parent is the commit the workspace was on. It is left out when the
	// workspace is clean.
	SnapshotRef = "refs/worklode/snapshot"
	// OtherRefs is the prefix of commits the agent made off its branch. They
	// are work too, and are kept with it.
	OtherRefs = "refs/worklode/other/"
)

// Saved is what Repo.Save found.
type Saved struct {
	SHA      string // newest commit of the agent's branch
	Snapshot string // commit holding the uncommitted files; empty when clean
	Changed  bool   // whether the branch differs from the default branch
	Other    int    // commits kept beside the branch, from OtherRefs or a rebase it was in
	Added    bool   // whether the branch moved since the workspace was prepared
	// Left says what of the bundle was not taken over, and why. The branch
	// always is, or Save fails.
	Left string
}

// Beginner is implemented by a Repo that may still hold work of an earlier
// attempt at a task. The runner calls it before it prepares the first workspace
// of a new one. The Repo then puts its own work on the task aside when the
// branch on GitHub is gone, or is not where the runner left it. An earlier
// attempt's copy on GitHub stays as it is until the task has landed; see
// LandedCopies.
type Beginner interface {
	Begin(ctx context.Context, branch string) error
}

// TakerUp is implemented by a Repo that can go on with a finished change of an
// earlier run without a workspace. TakeUp makes sha the work on branch here, and
// puts what else there is of it aside. It returns ErrHeadMoved when branch is
// not at sha on GitHub.
type TakerUp interface {
	TakeUp(ctx context.Context, branch, sha string) error
}

// Trailers is implemented by a Repo that ends every commit an agent made with
// lines the agent need not know about. The runner sets them before it saves.
type Trailers interface {
	SetTrailers(branch string, lines []string)
}

// Copies is implemented by a Repo that can go on from a copy that a lost machine
// left on GitHub. Before it prepares a workspace the runner says which one the
// server names, if any, and the commit that earlier attempts pushed last to the
// branch itself. When there is one and the branch is gone, a person has thrown
// that work away: then only the named copy counts, and only without that commit.
type Copies interface {
	SetCopy(branch, name, pushed string)
}

// MainChecks is implemented by a GitHub that can say which checks fail on the
// newest commit of the default branch.
type MainChecks interface {
	DefaultBranchFailures(ctx context.Context) ([]run.Check, error)
}

// ErrNoRoom is why a Launcher does not start a sandbox while the disk of its
// host is too full. It is not the launch's fault, and may pass.
var ErrNoRoom = errors.New("not enough disk is free")

// Launcher starts sandboxes. A sandbox outlives the runner process, and is
// found again by its agent id.
type Launcher interface {
	// Start launches spec.Agent's sandbox. When one with that id exists
	// already, it does nothing.
	Start(ctx context.Context, spec Spec) error
	// List returns every sandbox of a run, dead ones included until Remove.
	List(ctx context.Context, runID int64) ([]Status, error)
	// Kill ends the sandbox and returns once nothing of it still runs.
	Kill(ctx context.Context, agentID int64) error
	// Export writes a git bundle of everything in the workspace to w: the
	// task branch, and a snapshot commit of uncommitted and untracked files.
	// It runs inside a sandbox of its own, so the workspace's git config and
	// hooks never run outside one. It works on a live or a dead sandbox.
	Export(ctx context.Context, agentID int64, w io.Writer) error
	// Remove deletes a dead sandbox and its workspace.
	Remove(ctx context.Context, agentID int64) error
}

// Spec is one agent launch.
type Spec struct {
	RunID     int64
	AttemptID int64
	Agent     model.RunAgent
	Task      string
	Branch    string
	Workspace string // host directory with the clone
	Prompt    string
	// Env is everything the sandbox is given: its task token, where the
	// server is, its key for the meter, and nothing else that is secret. A
	// launcher refuses a name it does not know.
	Env map[string]string
	// OnlyTools is set when the agent's program runs outside of the sandbox. The
	// sandbox then enters the task, and offers its tools until the agent's result
	// is there.
	OnlyTools bool
}

// Status is what a launcher knows about one sandbox.
type Status struct {
	AgentID   int64
	Alive     bool
	StartedAt time.Time
	EndedAt   time.Time
	ExitCode  int
	// Result is the file the agent's wrapper writes last; nil when it died
	// before that.
	Result *Result
	// ActiveAt is when the workspace or the agent's log last changed.
	ActiveAt time.Time
}

// Result is what an agent launch says about itself, as JSON in
// .worklode-result in the workspace's git directory.
type Result struct {
	Outcome model.AgentOutcome `json:"outcome"` // done or blocked
	Title   string             `json:"title"`   // the pull request's title
	Body    string             `json:"body"`    // the pull request's body
	Note    string             `json:"note"`    // what a person needs to know
}

// Meter stands between the agents and the model provider. It holds the
// provider's credential; an agent gets a key that works for its own launch
// only. It refuses a call whose worst case does not fit in what is left of
// the launch's reservation, so the reservation is never passed.
type Meter interface {
	// Open allows agentID to spend up to reserved, and returns its key. Asked
	// again for the same agent, it returns the same key and forgets nothing.
	Open(agentID int64, reservedMicros int64) (key string, err error)
	// Usage returns what the launch has spent, with every unfinished call
	// counted at its worst case.
	Usage(agentID int64) Usage
	// Allow lets the launch spend up to ceiling in all, and never less than
	// before. The runner calls it with a Usage.CeilingMicros once the server
	// has it, so the server always knows the most a launch can have spent.
	Allow(agentID int64, ceilingMicros int64)
	// Close stops the key and returns the final spend. Nothing can be spent
	// on it afterwards.
	Close(agentID int64) (Usage, error)
	// Pause makes every key refuse calls until Resume. The runner pauses it
	// when it has not reached the server for so long that another runner may
	// have taken over.
	Pause()
	Resume()
}

// Usage is one launch's money.
type Usage struct {
	SpentMicros int64
	// ConfirmedMicros is the part of it that the provider has reported, without
	// any worst case. It is never above what was really spent.
	ConfirmedMicros int64
	// CeilingMicros is what the launch needs to be allowed next, see
	// Meter.Allow. 0 is a meter that only knows the reservation.
	CeilingMicros int64
	LastCallAt    time.Time
	OutOfMoney    bool // a call was refused because it did not fit
	Down          bool // the provider has not answered lately
	// Stopped says why the meter refuses every further call of this launch: it
	// saw a cost that it could not count. Empty as long as all is well.
	Stopped string
}

// Plan is implemented by a Meter whose agents draw on a person's subscription.
// Such a plan has limits that reset at certain times, and nobody may pay for
// more than the plan.
type Plan interface {
	// Plan says how the subscription stands. The runner asks on every pass.
	Plan() PlanState
}

// PlanState is how a subscription stands.
type PlanState struct {
	// Away is whether no agent may use the model now: a limit is reached, or it
	// is not known yet that the model answers.
	Away bool
	Back time.Time // when the limit resets; zero when nobody said
	Why  string    // in plain words
	// Stop is why the run has to end now, or empty.
	Stop string
	// Words are what the run's report must say of the plan. The runner adds
	// each once.
	Words []string
}

// ErrHeadMoved means somebody else changed the branch.
var ErrHeadMoved = errorString("the branch has moved")

// ErrConflict means a rebase stopped on a conflict.
var ErrConflict = errorString("the change conflicts with the default branch")

// ErrTooLate means that no merge may begin any more: the run's time is up, or the
// last look at the run is too old.
var ErrTooLate = errorString("the run's time is up")

// ErrWorkflowChange means the branch changes something under
// .github/workflows. GitHub runs a branch's own version of its workflows, so
// a push would run an agent's code on the CI machines before anybody has read
// it. Such work goes to a person as files.
var ErrWorkflowChange = errorString("the change touches .github/workflows")

// ErrFenced means another runner drives the run. The caller has nothing left
// to do but exit.
var ErrFenced = errorString("another runner drives this run")

// ErrNotYet is for Config.Admit: it cannot say yes now, and may later. The
// runner keeps the run, and takes no task until then.
var ErrNotYet = errorString("no task is taken yet")

// ErrOpenServer means the server takes requests without a token. An agent could
// drop the token of its task there and be allowed more, so no run is driven.
var ErrOpenServer = errorString("the server answers without a token (LODE_WEB_OPEN), and an agent could then do more than its task allows")

// ErrMayNotDrive means the server does not let this machine take up the run.
var ErrMayNotDrive = errorString("the Worklode token of this machine may not take up the run")

// RefusedError is an answer that repeating the call will not change: the other
// side understood it and said no. Anything else is worth another try.
type RefusedError struct {
	What string // what was asked, in plain words
	Err  error
}

func (e *RefusedError) Error() string { return e.What + ": " + e.Err.Error() }
func (e *RefusedError) Unwrap() error { return e.Err }

func refused(err error) bool {
	var re *RefusedError
	return errors.As(err, &re)
}

type errorString string

func (e errorString) Error() string { return string(e) }
