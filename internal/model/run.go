package model

import "time"

// This file is the wire shape of an unattended run (WL-SPEC-86): one stretch
// of time, usually a night, in which Worklode's own agents work ready tasks
// inside limits a person set. The server keeps the record and enforces the
// limits. A runner outside the server starts the agents (WL-REQ-31).
//
// Money is in whole micro-units of USD, like ModelPrice.

// RunState is where a run is.
type RunState string

const (
	RunActive RunState = "active" // may start agents and merge, within its limits
	RunEnded  RunState = "ended"  // final; EndReason says why
)

// RunEndReason is why a run ended.
type RunEndReason string

const (
	RunEndStopped RunEndReason = "stopped" // a person stopped it, or its runner because agents could be billed (EndNote says so)
	RunEndBudget  RunEndReason = "budget"  // what is left of it, or of the plan, is not enough for another agent
	RunEndExpired RunEndReason = "expired" // its time is up
	RunEndIdle    RunEndReason = "idle"    // nothing is ready and nothing is under way
	// RunEndReplaced is a run that no runner had taken up when somebody started
	// the next one, see Run.GivesWay. EndNote says who.
	RunEndReplaced RunEndReason = "replaced"
)

// RunReplaceWait is how long a run that no runner has taken up is safe from
// everybody but the person who started it. A machine that looks for runs finds
// it well within that time.
const RunReplaceWait = 5 * time.Minute

// RunLimits are the bounds a person sets before a run starts (WL-REQ-1346).
// The server enforces every one of them; a runner cannot widen them.
type RunLimits struct {
	Projects []string `json:"projects"`
	// Kinds an agent may take. Empty means bug, chore and feature.
	Kinds []string `json:"kinds"`
	// Tasks narrows the run to these refs. Empty means every eligible task.
	Tasks        []string  `json:"tasks,omitempty"`
	MaxAgents    int       `json:"max_agents"`
	BudgetMicros int64     `json:"budget_micros"`
	TaskMicros   int64     `json:"task_micros"` // the most one task may cost, repairs included
	ExpiresAt    time.Time `json:"expires_at"`
	MaxRestarts  int       `json:"max_restarts"` // after a crash or a hang, per task
	MaxRepairs   int       `json:"max_repairs"`  // after real check failures, per task
	// MayMerge lets the run merge a change that needs no review (WL-REQ-1325).
	// When false, every change stops as an open pull request.
	MayMerge bool `json:"may_merge"`
	// OnPlan is how the run is paid for, which its starter says and nobody
	// changes. True draws on the starter's own Claude subscription: every amount
	// is then at list price and nobody is billed for it, and the run takes only
	// tasks that its starter filed, was assigned before it started, or named in
	// Tasks. False is billed per token. A runner drives only runs of its own kind.
	OnPlan bool `json:"on_plan,omitempty"`
}

// Run is one unattended run.
type Run struct {
	ID     int64     `json:"id"`
	State  RunState  `json:"state"`
	Limits RunLimits `json:"limits"`
	// AuthorizedBy is the person whose decision every automatic action in the
	// run rests on (WL-REQ-1343). PolicyVersion is the version of the runner's
	// rules they authorized.
	AuthorizedBy  string       `json:"authorized_by"`
	PolicyVersion string       `json:"policy_version"`
	CreatedAt     time.Time    `json:"created_at"`
	EndedAt       *time.Time   `json:"ended_at,omitempty"`
	EndReason     RunEndReason `json:"end_reason,omitempty"`
	EndNote       string       `json:"end_note,omitempty"`
	// SpentMicros is settled money. ReservedMicros is held for agents that are
	// running, at the most each may still spend. Their sum never passes
	// Limits.BudgetMicros.
	SpentMicros    int64 `json:"spent_micros"`
	ReservedMicros int64 `json:"reserved_micros"`
	// OverspentMicros is what agents reported beyond their reservations. It
	// is zero unless the runner's meter failed. It is not in SpentMicros, and
	// it counts against what is left to reserve.
	OverspentMicros int64 `json:"overspent_micros,omitempty"`
	// UnconfirmedMicros is the part of SpentMicros that nobody could confirm.
	// When an agent ends and its cost is not known, its whole reservation
	// counts as spent, and what is above RunAgent.ConfirmedMicros is here.
	UnconfirmedMicros int64 `json:"unconfirmed_micros,omitempty"`
	// Runner is the process driving the run, Epoch its fencing number: a call
	// with an older epoch is refused, so a second runner cannot act.
	Runner       string     `json:"runner,omitempty"`
	Epoch        int64      `json:"epoch"`
	RunnerSeenAt *time.Time `json:"runner_seen_at,omitempty"`
	// OpenAttempts counts the tasks the run still holds, also when it has
	// ended. A list of runs has it too, and carries no Attempts.
	OpenAttempts int          `json:"open_attempts"`
	Attempts     []RunAttempt `json:"attempts,omitempty"`

	// PullRequests are those in the run's projects that a run, this one too,
	// opened and left to a person, and that nobody has said are merged. Only the
	// answer to a RunnerInput has them, and only while the run is active. The
	// runner looks at each on GitHub. It sends the ones a person has merged as
	// RunnerInput.Merged, and of those with GoOn the ones a person sent back as
	// NextAttemptInput.SentBack. They are at most 50, the most useful first.
	PullRequests []RunPullRequest `json:"pull_requests,omitempty"`
}

// GivesWay reports whether the run ends when person starts another one for its
// projects at that time. One that a runner has taken up never does. One that
// still waits does so at once for the person who started it, and for others
// after RunReplaceWait: no machine may be there that would ever take it.
func (r *Run) GivesWay(person string, at time.Time) bool {
	return r.Epoch == 0 && (r.AuthorizedBy == person || !at.Before(r.CreatedAt.Add(RunReplaceWait)))
}

// RunPullRequest is a pull request that a run opened, as the run left it.
type RunPullRequest struct {
	Task   string `json:"task"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Branch string `json:"branch"`
	// HeadSHA is the commit a run last pushed. With any other head, somebody
	// else has pushed, and the pull request is theirs.
	HeadSHA string `json:"head_sha"`
	// Since is what a request for changes must be newer than: the start of the
	// last attempt that answered one with a push, or that failed at it. An
	// attempt cut short by money, a stop or an outage did neither.
	Since time.Time `json:"since"`
	// GoOn is whether this run could go on with it once a person has requested
	// changes. It never does when it is narrowed to named tasks.
	GoOn bool `json:"go_on"`
	// Gate is what the review gate says of it, or nil when its project has none.
	Gate *RunGate `json:"gate,omitempty"`
}

// RunGate is what the review gate says of a run's pull request (WL-REQ-1777),
// worked out on every read. Mode is that of the repository's project, and never
// off: without a gate there is no RunGate.
type RunGate struct {
	ReviewGate
	// HeadSHA is the commit State is for: the one Worklode knows the pull request
	// to be at. It is empty, and State is missing, when Worklode knows of no open
	// pull request. A commit that was just pushed takes a moment to arrive here.
	HeadSHA string `json:"head_sha,omitempty"`
	// Review is the open review of the change, 0 while there is none.
	Review int64 `json:"review,omitempty"`
	// Asked is who asks for the changes that State is rejected for, oldest first.
	Asked []GateRequest `json:"asked,omitempty"`
	// AnsweredAt is when the newest agent of any run on the task was started, or
	// nil when there was none. That agent got every request made up to then, so
	// only one that is later is new. A push says nothing about it: the agent that
	// pushed can have begun before the request came. An agent that was cut short
	// by money, a stop or an outage is left out: the next run answers for it.
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
}

// GateRequest says who asks for changes to a pull request, and which review has
// their words: in its open change_request threads and its rounds with the verdict
// changes_requested. Those are what somebody wrote, and nobody has checked them.
type GateRequest struct {
	By string `json:"by"` // an actor's id
	// Person is whether By is a person, and not a reviewer agent.
	Person bool `json:"person,omitempty"`
	// At is when they last cast the verdict or wrote in such a thread, in whole
	// seconds. A verdict no longer counts after a push. A thread stays open until
	// its author or a person resolves it. RunGate.AnsweredAt tells what is new.
	At     time.Time `json:"at"`
	Review int64     `json:"review"`
}

// MergedPullRequest is one of Run.PullRequests that a person has merged. The
// runner names it only when it has seen on GitHub that it merged into the
// default branch, and that MergeSHA is on that branch now: a server without
// webhooks has nobody else to ask.
type MergedPullRequest struct {
	Repo     string `json:"repo"`
	Number   int64  `json:"number"`
	MergeSHA string `json:"merge_sha"` // 40 hex digits
}

// AttemptState is where one task is in a run.
type AttemptState string

const (
	AttemptWorking AttemptState = "working" // an agent is building or repairing it, or is about to
	AttemptWaiting AttemptState = "waiting" // its pull request waits for checks
	AttemptMerging AttemptState = "merging" // it is in the merge queue, or being merged
	AttemptMerged  AttemptState = "merged"  // on the default branch; the deploy to dev is not confirmed
	AttemptLanded  AttemptState = "landed"  // final: merged, and deployed to dev where the project deploys
	AttemptParked  AttemptState = "parked"  // final for this run: a person must act; ParkReason says on what
)

// ParkReason is why the run left a task to a person.
type ParkReason string

const (
	ParkReview     ParkReason = "review"      // the change is done and needs a person's review
	ParkMergeOff   ParkReason = "merge-off"   // the change is done and the run may not merge
	ParkChecks     ParkReason = "checks"      // real check failures remain after the last repair
	ParkConflict   ParkReason = "conflict"    // it conflicts with main and could not be rebased
	ParkCrashed    ParkReason = "crashed"     // the agent died or hung too often
	ParkUnsaved    ParkReason = "unsaved"     // its agent's newest work could not be saved; Note says where it is
	ParkTaskBudget ParkReason = "task-budget" // it used all the money one task may cost
	ParkBudget     ParkReason = "budget"      // the run's money ran out before it was done
	ParkBlocked    ParkReason = "blocked"     // the agent says it cannot go on; Note says why
	ParkClosed     ParkReason = "closed"      // a person closed its pull request
	ParkTaken      ParkReason = "taken"       // a person took the task or pushed to its branch
	ParkDeploy     ParkReason = "deploy"      // it merged, and the deploy to dev failed
	ParkStopped    ParkReason = "stopped"     // the run ended while it was under way
	ParkNoChange   ParkReason = "no-change"   // the agent finished and changed nothing
	ParkOutage     ParkReason = "outage"      // a service or the checks stayed broken
	// ParkWaits is a finished change that a run could merge if MergeOrder and the
	// review gate let it: its pull request is open, its checks have passed, and the
	// run's own rules leave it to nobody. Once no other task holds it, the next run
	// that may merge takes it up unasked. A review it still waits for is in Gate.
	ParkWaits ParkReason = "waits"
)

// MergeOrder is what the deployDependsOn edges of a task say about the merge of
// its change (WL-REQ-1901, Deploy order). They hold the merge and never the
// work. An edge of a task above it, at any level, counts as its own, unless it
// points at a task that this one is part of. The commit status does not go that
// far.
type MergeOrder struct {
	// After are the tasks whose work goes before this one, by number, whether or
	// not they still hold the merge: those at the other end of the edges and all
	// below them. A completed or abandoned task is not among them, nor is what is
	// below it, since it satisfies an edge.
	After []string `json:"after"`
	// WaitsFor are those that hold it now. It goes by the rule of the commit
	// status worklode/deploy-order, for the repository the change merges into.
	WaitsFor []MergeWait `json:"waits_for"`
}

// MergeWait is a task that holds a merge.
type MergeWait struct {
	Task  string    `json:"task"`
	Title Markdown  `json:"title"`
	State string    `json:"state"`
	Needs MergeNeed `json:"needs"`
	// Parent is the task above the change whose edge it is, and empty for an
	// edge of its own.
	Parent string `json:"parent,omitempty"`
}

// MergeNeed is what has to happen to a task before the changes that wait for it
// may merge.
type MergeNeed string

const (
	NeedsMerge  MergeNeed = "merged"   // all of it has to be on the default branch
	NeedsDeploy MergeNeed = "deployed" // it is in another repository, and has to be deployed there too
	// NeedsLook is a task that has merged in a repository that deploys, and the
	// server has never heard of a deploy there. It cannot tell, so it holds the
	// merge until somebody has looked.
	NeedsLook MergeNeed = "deploy-unknown"
)

// RunAttempt is one task in one run. A run has at most one per task, and a
// task has at most one open attempt across all runs.
type RunAttempt struct {
	ID         int64        `json:"id"`
	RunID      int64        `json:"run_id"`
	Task       string       `json:"task"`
	TaskTitle  Markdown     `json:"task_title"`
	State      AttemptState `json:"state"`
	ParkReason ParkReason   `json:"park_reason,omitempty"`
	Note       string       `json:"note,omitempty"`
	Repo       string       `json:"repo"`
	Branch     string       `json:"branch"`
	// Worktree is the holder name of the run's lease. It is a name, not a
	// place: the agent works in a directory of its sandbox.
	Worktree string `json:"worktree"`
	// LeaseLost is set on an open attempt whose lease somebody ended: a person
	// took the task, so the runner saves the work and parks it as taken.
	LeaseLost bool `json:"lease_lost,omitempty"`
	// HeadSHA is the commit the runner last pushed. A different head on
	// GitHub means somebody else pushed.
	HeadSHA  string `json:"head_sha,omitempty"`
	PRNumber int64  `json:"pr_number,omitempty"`
	MergeSHA string `json:"merge_sha,omitempty"`
	// MergeOrder is worked out on every read, also after the attempt has ended.
	// The server refuses state merging while anything is in its WaitsFor, which
	// is empty once the attempt has merged. Nil is no answer, not "nothing": a
	// runner then merges nothing.
	MergeOrder *MergeOrder `json:"merge_order,omitempty"`
	// NeedsPerson is why the runner's rules leave HeadSHA to a person, empty when
	// they let it merge, and nil while the runner has not said. The review gate
	// asks for a person in the first case and in the last.
	NeedsPerson *[]string `json:"needs_person,omitempty"`
	// Gate is what the review gate says of the pull request now, or nil when the
	// project of Repo has none. Where its Mode is enforce, the server refuses state
	// merging unless it is approved for HeadSHA.
	Gate *RunGate `json:"gate,omitempty"`
	// SavedAt names where unmerged work is kept, for the report.
	SavedAt string `json:"saved_at,omitempty"`
	// Earlier is what the attempts before this one left of the task, or nil.
	// This attempt's own HeadSHA, PRNumber and SavedAt say nothing about them,
	// unless it goes on with a pull request that a person sent back. Its HeadSHA
	// and PRNumber then start as the last attempt left them.
	Earlier     *EarlierWork `json:"earlier,omitempty"`
	Restarts    int          `json:"restarts"`
	Repairs     int          `json:"repairs"`
	Reruns      int          `json:"reruns"` // check runs repeated for flaky or infrastructure failures
	SpentMicros int64        `json:"spent_micros"`
	// UnconfirmedMicros is this attempt's part of Run.UnconfirmedMicros.
	UnconfirmedMicros int64 `json:"unconfirmed_micros,omitempty"`
	// UnspentMicros is the part of UnconfirmedMicros that no agent can have
	// spent, going by the last AgentSpend.CeilingMicros. The run has paid it
	// all the same, but it does not count against RunLimits.TaskMicros.
	UnspentMicros int64      `json:"unspent_micros,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`

	Agents []RunAgent `json:"agents,omitempty"`
}

// EarlierWork is what the attempts of other runs left of a task since work on it
// last merged. A runner that holds none of it can tell by HeadSHA whether a
// person threw it away: the commit was on GitHub, and the branch is gone.
type EarlierWork struct {
	// Branch is the new attempt's too.
	Branch string `json:"branch"`
	// HeadSHA and PRNumber are the newest known on the branch. An attempt that
	// only saved a copy pushed no commit, so they can be older than SavedAt.
	HeadSHA  string `json:"head_sha,omitempty"`
	PRNumber int64  `json:"pr_number,omitempty"`
	// SavedAt is that of the last attempt that left anything. It is empty when
	// all of that attempt's work was on the branch.
	SavedAt string `json:"saved_at,omitempty"`
	// AnsweredAt is the start of the attempt that pushed HeadSHA. What people
	// wrote on the pull request after it, no push has answered yet. It is nil
	// when nothing was pushed.
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	// Review is set when an attempt left the same pull request for a person's
	// review, and says why. Such a pull request is never a run's to merge: a
	// doubt an agent stated cannot be read off the change again.
	Review string `json:"review,omitempty"`
	// Finished is set when the last attempt was parked as ParkWaits, and this one
	// goes on with it unasked. It began in state waiting, with no agent.
	Finished bool `json:"finished,omitempty"`
}

// AgentPurpose is what one agent launch is for.
type AgentPurpose string

const (
	AgentBuild  AgentPurpose = "build"
	AgentResume AgentPurpose = "resume" // go on after a crash, from the saved work
	AgentRepair AgentPurpose = "repair" // fix a real check failure
	AgentRebase AgentPurpose = "rebase" // resolve a conflict with main
)

// AgentOutcome is how one agent launch ended.
type AgentOutcome string

const (
	AgentDone    AgentOutcome = "done"    // it says the change is finished
	AgentBlocked AgentOutcome = "blocked" // it says it cannot go on
	AgentCrashed AgentOutcome = "crashed" // its process or sandbox died
	AgentHung    AgentOutcome = "hung"    // no sign of progress; it was killed
	AgentBroke   AgentOutcome = "budget"  // its money ran out
	AgentKilled  AgentOutcome = "killed"  // the run ended or was stopped
)

// RunAgent is one launch of one agent in one sandbox. ReservedMicros is the
// most it may spend; the server took it from the run's budget before the
// launch. While EndedAt is nil the whole reservation counts against the
// budget, whatever has been reported so far.
type RunAgent struct {
	ID             int64        `json:"id"`
	AttemptID      int64        `json:"attempt_id"`
	Purpose        AgentPurpose `json:"purpose"`
	Outcome        AgentOutcome `json:"outcome,omitempty"`
	ReservedMicros int64        `json:"reserved_micros"`
	SpentMicros    int64        `json:"spent_micros"`
	// ConfirmedMicros is what the launch has spent for certain, never more
	// than SpentMicros. The two are equal once it has ended, unless its
	// runner was gone or did not know the cost.
	ConfirmedMicros int64      `json:"confirmed_micros"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

// RunListParams are the query parameters of GET /api/v1/runs, newest first.
type RunListParams struct {
	Project string `query:"project,omitempty"`
	// Live leaves out the runs that have ended.
	Live  bool `query:"live,omitempty"`
	Limit int  `query:"limit,omitempty"` // 0 means 20
}

// RunListResponse is GET /api/v1/runs. The runs carry no attempts.
type RunListResponse struct {
	Runs []Run `json:"runs"`
}

// RunPreviewParams are the query parameters of GET /api/v1/runs/preview: the
// part of RunLimits that decides which tasks a run may take. A list repeats
// its parameter.
type RunPreviewParams struct {
	Projects []string `query:"project,omitempty"`
	Kinds    []string `query:"kind,omitempty"`
	Tasks    []string `query:"task,omitempty"`
	// OnPlan previews a run on the caller's own Claude subscription.
	OnPlan bool `query:"on_plan,omitempty"`
}

// StartRunInput is the body of POST /api/v1/runs. Only a person may send it.
type StartRunInput struct {
	Limits        RunLimits `json:"limits"`
	PolicyVersion string    `json:"policy_version"`
}

// RunPreview is GET /api/v1/runs/preview: what a run with these limits would
// start with, before anyone starts it (WL-REQ-1346).
type RunPreview struct {
	Eligible []Task `json:"eligible"`
	// WaitsFor has, for each eligible task whose change could not merge now, the
	// tasks that hold it. The run builds it all the same.
	WaitsFor map[string][]MergeWait `json:"waits_for"`
	// Left says why each ready task that is not eligible was left out.
	Left []RunLeftOut `json:"left"`
}

// RunLeftOut is a ready or named task that a run may not take, or did not, and
// why.
type RunLeftOut struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
}

// EndRunInput is the body of POST /api/v1/runs/{id}/stop. A person sends it
// with no epoch and no reason; the runner sends both. A person's stop counts
// as long as work of the run is open, also when the run has ended by itself. On
// a run that has ended, the runner's adds its Note to the one there, once and
// within an hour, and changes nothing else.
type EndRunInput struct {
	Epoch  int64        `json:"epoch,omitempty"`
	Reason RunEndReason `json:"reason,omitempty"`
	Note   string       `json:"note,omitempty"`
}

// RunnerInput is the body of POST /api/v1/runs/{id}/runner. Epoch 0 asks to
// take the run over, which succeeds when no runner has been seen for a while
// or Runner is the same as before. A person may do that only with a run that
// they started, and a bot or a service account with every run. Any other epoch is a heartbeat: it renews
// the lease of every open attempt.
type RunnerInput struct {
	Runner string `json:"runner"`
	Epoch  int64  `json:"epoch"`
	// OnPlan is whether this runner's agents draw on a person's subscription.
	// Unless it is RunLimits.OnPlan, the call is refused.
	OnPlan bool `json:"on_plan,omitempty"`
	// Agents says what the open agents have spent so far. It is all anybody
	// knows of their cost when the runner never comes back.
	Agents []AgentSpend `json:"agents,omitempty"`
	// Merged goes with a heartbeat, again until the pull request is no longer
	// among Run.PullRequests. The server records each as a merge of the run. It
	// leaves out one that no run left in the run's projects, without an error.
	Merged []MergedPullRequest `json:"merged,omitempty"`
}

// AgentSpend is what one agent has spent. The server keeps the highest number
// of each kind. ConfirmedMicros is what its finished calls cost, without an
// estimate for one that still runs.
//
// CeilingMicros is the most the agent can have spent until a later report
// arrives. The runner must make that true: its meter lets nothing past the
// last ceiling that the server has answered. When the runner never comes back,
// this is what counts against the task. 0 is no ceiling, and then the whole
// reservation counts.
type AgentSpend struct {
	Agent           int64 `json:"agent"`
	ConfirmedMicros int64 `json:"confirmed_micros"`
	CeilingMicros   int64 `json:"ceiling_micros,omitempty"`
}

// NextAttemptInput is the body of POST /api/v1/runs/{id}/attempts. RequestID
// makes a retry after a lost reply return the first answer.
type NextAttemptInput struct {
	Epoch     int64  `json:"epoch"`
	RequestID string `json:"request_id"`
	// SentBack are the Run.PullRequests that a person has requested changes
	// on. The run takes their tasks up again before it begins new ones.
	SentBack []SentBack `json:"sent_back,omitempty"`
}

// SentBack is an open pull request on which somebody who may write to its
// repository has requested changes, as the runner sees it on GitHub. Anyone can
// review on a public repository, so the runner asks GitHub what By may do
// there. The server knows only what the runner tells it: a server without
// webhooks hears nothing of reviews. What was asked for in Worklode is in
// RunPullRequest.Gate, and the runner sends it the same way.
type SentBack struct {
	Repo    string    `json:"repo"`
	Number  int64     `json:"number"`
	HeadSHA string    `json:"head_sha"` // its head on GitHub now
	By      string    `json:"by"`       // the GitHub login, or the actor of a GateRequest
	At      time.Time `json:"at"`       // when the review was submitted
}

// NoAttemptReason is why no task was handed out.
type NoAttemptReason string

const (
	NoAttemptNotActive NoAttemptReason = "not-active"
	NoAttemptCapacity  NoAttemptReason = "capacity"
	NoAttemptBudget    NoAttemptReason = "budget"
	NoAttemptExpired   NoAttemptReason = "expired"
	NoAttemptNoneReady NoAttemptReason = "none-ready"
)

// NextAttemptResponse carries a claimed task with its first agent paid for,
// or the reason there is none. A task whose change is finished
// (EarlierWork.Finished) comes without an agent. TaskToken is the only Worklode
// credential the agent may be given, and it is bound to this task (WL-REQ-1559).
type NextAttemptResponse struct {
	Attempt   *RunAttempt     `json:"attempt,omitempty"`
	Agent     *RunAgent       `json:"agent,omitempty"`
	TaskToken string          `json:"task_token,omitempty"`
	Reason    NoAttemptReason `json:"reason,omitempty"`
}

// StartAgentInput is the body of POST /api/v1/runs/{id}/attempts/{attempt}/agents:
// pay for one more launch on a task the run already holds. It is refused when
// the run is not active, the money or time is gone, an agent is still open on
// the attempt, or somebody else holds the task.
type StartAgentInput struct {
	Epoch     int64        `json:"epoch"`
	RequestID string       `json:"request_id"`
	Purpose   AgentPurpose `json:"purpose"`
}

// StartAgentResponse is a paid launch, or the reason there is none.
type StartAgentResponse struct {
	Agent     *RunAgent       `json:"agent,omitempty"`
	TaskToken string          `json:"task_token,omitempty"`
	Reason    NoAttemptReason `json:"reason,omitempty"`
}

// ReportAgentInput is the body of PATCH /api/v1/runs/{id}/agents/{agent}.
// SpentMicros is the launch's running total and never goes down. Outcome ends
// the launch, settles its reservation to SpentMicros, and needs the agent to
// be dead already.
type ReportAgentInput struct {
	Epoch       int64        `json:"epoch"`
	SpentMicros int64        `json:"spent_micros"`
	Outcome     AgentOutcome `json:"outcome,omitempty"`
	// SpentUnknown goes with an Outcome when the runner does not know the
	// final cost. SpentMicros is then only what is certain, and the server
	// charges the whole reservation.
	SpentUnknown bool `json:"spent_unknown,omitempty"`
}

// UpdateAttemptInput is the body of PATCH /api/v1/runs/{id}/attempts/{attempt}.
// A nil field stays as it is. State landed or parked ends the attempt and
// closes its lease.
type UpdateAttemptInput struct {
	Epoch      int64         `json:"epoch"`
	State      *AttemptState `json:"state,omitempty"`
	ParkReason *ParkReason   `json:"park_reason,omitempty"`
	Note       *string       `json:"note,omitempty"`
	HeadSHA    *string       `json:"head_sha,omitempty"`
	PRNumber   *int64        `json:"pr_number,omitempty"`
	MergeSHA   *string       `json:"merge_sha,omitempty"`
	SavedAt    *string       `json:"saved_at,omitempty"`
	Reruns     *int          `json:"reruns,omitempty"`
	// NeedsPerson is about the commit in HeadSHA, this one's or the one the server
	// has. A new HeadSHA without it takes back what was said of the last. The
	// server keeps the first 20 reasons, one line of at most 300 bytes each.
	NeedsPerson *[]string `json:"needs_person,omitempty"`
}

// RunReport is GET /api/v1/runs/{id}/report: the morning report. It is
// computed from the run's rows and the tasks' delivery state, never stored.
type RunReport struct {
	Run Run `json:"run"` // without Attempts
	// NeedsYou comes first in every rendering (WL-REQ-1768).
	NeedsYou []RunReportItem `json:"needs_you"`
	Landed   []RunReportItem `json:"landed"`
	// Underway is empty once the run has ended and the runner has put away
	// what was still running.
	Underway []RunReportItem `json:"underway"`
	// NotTaken says for each task the person named, and the run never took, why.
	NotTaken []RunLeftOut `json:"not_taken"`
	// StillOpen is what runs before this one left to a person in its projects,
	// and nobody has seen to since, oldest first.
	StillOpen []RunLeftBefore `json:"still_open"`
	// LeftOver counts eligible tasks the run did not get to.
	LeftOver int `json:"left_over"`
}

// RunLeftBefore is a task an earlier run left to a person. That run's report
// says what to do about it.
type RunLeftBefore struct {
	Run  int64  `json:"run"`
	Task string `json:"task"`
}

// RunReportItem is one task in the report.
type RunReportItem struct {
	Task     string       `json:"task"`
	Title    Markdown     `json:"title"`
	State    AttemptState `json:"state"`
	Reason   ParkReason   `json:"reason,omitempty"`
	Note     string       `json:"note,omitempty"`
	PRNumber int64        `json:"pr_number,omitempty"`
	Repo     string       `json:"repo,omitempty"`
	Branch   string       `json:"branch,omitempty"`
	SavedAt  string       `json:"saved_at,omitempty"`
	// WaitsFor is what holds its merge now.
	WaitsFor []MergeWait `json:"waits_for"`
	// Gate is what the review gate says of its pull request now, or nil when its
	// project has none. Of one that merged although somebody asked for changes, it is
	// what the gate said of the commit that merged.
	Gate *RunGate `json:"gate,omitempty"`
	// DeployFailed names the environments, dev or prod, to which the deployment of
	// its merged change failed, with nothing newer deployed there since.
	DeployFailed []string `json:"deploy_failed,omitempty"`
	SpentMicros  int64    `json:"spent_micros"`
	// UnconfirmedMicros is this task's part of Run.UnconfirmedMicros.
	UnconfirmedMicros int64 `json:"unconfirmed_micros,omitempty"`
}
