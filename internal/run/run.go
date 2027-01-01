// Package run holds the rules of an unattended run (WL-SPEC-86): given what
// is known about a run and its tasks, Decide returns what to do next, and
// Classify says whether a failed check is the change's fault. It does no I/O,
// so every rule is testable as a table. internal/runner gathers the facts and
// carries the actions out, the split internal/watcher and
// internal/api/docwatch.go already use.
package run

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// PolicyVersion names this set of rules. It is recorded on every run
// (WL-REQ-1343); change it whenever Decide, Classify or ReviewReason changes
// behaviour.
const PolicyVersion = "14"

// policyDigest stands for what may merge without a person: the lists of
// DefaultPolicy and the patterns beside them. It starts with the PolicyVersion
// it was made for. TestPolicyDigest fails when they change and the version does
// not, and says what to write here.
const policyDigest = "14 53754bdfc3f5"

// Facts is everything Decide may consult. A field the runner cannot fill stays
// at its zero value, which is always the careful reading.
type Facts struct {
	Now time.Time
	// Run is the server's record. Its Attempts are all of the run's, the final
	// ones too: a parked attempt whose deploy failed holds later merges.
	Run      model.Run
	Attempts []Attempt
	// RunAt is when the server was asked for Run, by the clock of Now. What it
	// says of the order of merges counts only while it is new.
	RunAt time.Time
	// Down lists the services the runner cannot reach now.
	Down map[Service]bool
	// ModelGone says why no agent can work any more in the time the run has
	// left, as a sentence for its report. Empty means nobody knows of that: a
	// model that is only down may come back.
	ModelGone string
	// BackAt is when a service last came back after it was down, and never
	// earlier than the start of the runner process. Time before it does not
	// count against an attempt.
	BackAt map[Service]time.Time
	// MainChecks are the failed checks on the newest commit of each
	// repository's default branch, by repository.
	MainChecks map[string][]Check
	// DeployFixed lists the repositories whose default branch deploys to dev
	// again after a failed deploy. Until then nothing more merges there.
	DeployFixed map[string]bool
	// Outages are the check failures that were repeated, by signature, shared
	// across tasks. The runner carries them between passes with Remember.
	Outages map[string]Outage
	// LastNext is the server's last answer when no task was handed out, and
	// when; empty after a success.
	LastNext   model.NoAttemptReason
	LastNextAt time.Time
}

// Service is something the runner depends on.
type Service string

const (
	ServiceGitHub   Service = "github"
	ServiceWorklode Service = "worklode"
	ServiceModel    Service = "model"
	// ServiceDev is the cluster that changes are deployed to. A runner that
	// cannot tell leaves it out.
	ServiceDev Service = "dev"
)

// Outage is one check failure and the tasks whose checks were repeated for it.
type Outage struct {
	Since     time.Time // the first repeat, or the first rebase of a row
	LastRetry time.Time
	// Asked is when the repeat that GitHub does not show yet was first asked
	// for.
	Asked time.Time
	Tasks []string
}

// Attempt is one open attempt with what the outside world says about it.
type Attempt struct {
	model.RunAttempt
	Sandbox Sandbox
	Change  Change
	PR      *PullRequest
	Deploy  DeployState
	// DeployHiddenWhy is what GitHub says when Deploy is hidden.
	DeployHiddenWhy string
	// DeployRun is the first failed job in the newest try of the workflow run
	// that deploys the merge of this attempt. It is nil when no job failed, or
	// no run is known. It stays when a later deploy has carried the change to
	// dev, so that Deploy is confirmed. DeployNewer says that a deploy of a
	// later commit of the default branch has started since: a repeat of this one
	// would put the older commit back.
	DeployRun   *Check
	DeployNewer bool
	// DeployWorkflow is the workflow whose success counts as the deploy, or
	// empty when GitHub records deployments. The notes say so.
	DeployWorkflow string
	// Taken is whether somebody else holds the task now, or its lease ended.
	Taken bool
	// Moved is whether another machine had the attempt first. A commit that this
	// one does not know can be the last push of that one.
	Moved bool
}

// Sandbox is the state of the attempt's open agent launch.
type Sandbox struct {
	// Agent is the open launch, nil when none is open.
	Agent *model.RunAgent
	// Alive is whether anything of the sandbox still runs.
	Alive bool
	// Result is what the agent said when it finished; empty when it died.
	Result model.AgentOutcome
	Note   string // the agent's own words, for blocked
	// ProgressAt is the last time the agent called the model or its work
	// changed.
	ProgressAt time.Time
	// OutOfMoney is set when the meter refused a call for lack of money.
	OutOfMoney bool
	// Preparing is whether the launch is paid for and its container was never
	// started: the runner still gets its workspace ready. It cannot hang.
	Preparing bool
}

// Change is the work the runner has saved from the attempt's sandbox.
type Change struct {
	SHA      string // newest finished commit saved; empty when there is none
	Unsaved  bool   // the sandbox may hold work newer than the last save
	Lost     string // why the last agent's newest work was given up, so that SHA is only part of it; empty otherwise
	Kept     string // where the last agent's work is that is not in SHA, in plain words; empty when there is none, or nobody knows
	Pushed   bool   // SHA is what the runner last pushed
	Review   string // why the change needs a person's review (WL-REQ-1325); empty when it does not
	Conflict bool   // SHA does not rebase onto main without help; false again for a new SHA
	Diff     Diff   // the change itself, for Classify; also after the merge, until its deploy is confirmed
}

// PullRequest is the attempt's pull request on GitHub.
type PullRequest struct {
	Number  int64
	HeadSHA string
	Open    bool
	Draft   bool // GitHub merges none, but for one that is in the merge queue already
	// OpenedBy is who opened it, if it was not the run. Theirs says why it is a
	// person's, who opened it or has made it a draft.
	OpenedBy    string
	Theirs      string
	Merged      bool
	MergeSHA    string
	Queued      bool
	Dequeued    bool // it left the merge queue without merging since it was last queued
	Dequeues    int  // how often the merge queue has thrown it out, over all its heads
	TakenOut    bool // somebody other than the merge queue took it out since it was last queued
	Conflicting bool // GitHub says it does not merge cleanly
	Behind      bool // its base is older than the default branch
	// OtherBase is the branch it merges into, or has merged into, when that is
	// not the default branch; empty otherwise.
	OtherBase string
	// Queue is whether the repository merges through a merge queue, which tests
	// a change on top of the newest default branch.
	Queue bool
	// Outdated is whether GitHub merges it only once it is on top of the newest
	// default branch, and it is not.
	Outdated bool
	// Since are all files that changed on the default branch since the change
	// left it, with the old names of renames. Nil means that nobody can say. It
	// is read without a merge queue only, and once the checks are done.
	Since []string
	// Main is the commit of the default branch that Since goes up to. The runner
	// merges only while it is the newest. The rules do not need it.
	Main   string
	Checks []Check
	// ChecksDone is whether every required check on HeadSHA has a conclusion.
	ChecksDone bool
	// DeployOrder is what the commit status worklode/deploy-order says on
	// HeadSHA: pending while another task has to be deployed first, success, or
	// empty when there is none. It is not among Checks.
	DeployOrder string
	// ReviewStatus is what the commit status worklode/review says on HeadSHA where
	// GitHub merges nothing without it: pending while there is none. It is empty
	// where nothing requires it, and is not among Checks. Who has approved the
	// change is in RunAttempt.Gate.
	ReviewStatus string
	// MergedAt is when it merged; zero before.
	MergedAt time.Time
	// ReviewOpen is whether a review holds the merge (WL-REQ-1779).
	ReviewOpen bool
	// Asked is what somebody who may write to the repository wants of a change
	// that an earlier run finished (model.EarlierWork.Finished), by a review or
	// a comment newer than its AnsweredAt. A push of this run answers nothing,
	// because its agents are not told. It points to an empty string when nobody
	// wants anything, and is nil when nobody looked. The rules read it only for
	// such a change.
	Asked     *string
	UpdatedAt time.Time
	// LeftQueueAt is when it last left the merge queue. The runner tells an old
	// removal from a new one by it. The rules do not need it.
	LeftQueueAt time.Time
}

// Check is one required check's latest run on the pull request's head, or on
// the merge queue's commit when FromQueue is set.
type Check struct {
	Name       string
	JobID      int64
	RunID      int64
	Attempt    int    // 1 for the first run of this commit
	Conclusion string // GitHub's word: success, failure, cancelled, timed_out, ...; empty while it runs
	// Log is the failed job's log, up to its last megabyte. A shorter end is
	// not enough: Go prints a failing test far above the output of the others.
	Log       string
	FromQueue bool
	// PassedBefore is whether the same check has passed on this same commit.
	PassedBefore bool
	// RunBusy is whether other jobs of its workflow run are still under way.
	// GitHub repeats nothing before they are done.
	RunBusy    bool
	FinishedAt time.Time
}

// DeployState is what is known about the deploy to dev after the merge.
type DeployState string

const (
	DeployNone      DeployState = ""          // not merged yet
	DeployPending   DeployState = "pending"   // merged, not confirmed
	DeployConfirmed DeployState = "confirmed" // running on dev, or the project does not deploy
	DeployFailed    DeployState = "failed"
	DeployHidden    DeployState = "hidden" // GitHub refuses to show it
)

// ActionKind is one thing the runner can do.
type ActionKind string

const (
	// ActNext asks the server for another task and starts its agent.
	ActNext ActionKind = "next"
	// ActLaunch pays for and starts another agent on the attempt.
	ActLaunch ActionKind = "launch"
	// ActKill kills the attempt's sandbox. The runner then saves the work and
	// settles the launch with Outcome.
	ActKill ActionKind = "kill"
	// ActSettle records that a dead sandbox's launch is over, after saving its
	// work, with Outcome.
	ActSettle ActionKind = "settle"
	// ActPublish pushes the saved change and opens its pull request, or
	// updates the one there is.
	ActPublish ActionKind = "publish"
	// ActRebase moves the change onto the default branch and pushes it. When
	// it conflicts, the next facts say so in Change.Conflict.
	ActRebase ActionKind = "rebase"
	// ActRerun repeats the failed jobs of Check on the same commit.
	ActRerun ActionKind = "rerun"
	// ActRedeploy repeats the failed jobs of Check, the workflow run that
	// deployed the attempt's merge.
	ActRedeploy ActionKind = "redeploy"
	// ActReady makes the pull request, a draft until then, ready to merge.
	ActReady ActionKind = "ready"
	// ActMerge queues the pull request, or merges it where there is no queue,
	// only if its head is still HeadSHA.
	ActMerge ActionKind = "merge"
	// ActUnqueue takes the pull request out of the merge queue.
	ActUnqueue ActionKind = "unqueue"
	// ActState moves the attempt to State.
	ActState ActionKind = "state"
	// ActPark ends the attempt for this run and leaves it to a person.
	ActPark ActionKind = "park"
	// ActEnd ends the run. It comes last, when nothing is left open.
	ActEnd ActionKind = "end"
)

// Action is one consequence for the runner to carry out. Every action is safe
// to repeat: the runner checks what is already true before it acts.
type Action struct {
	Kind      ActionKind
	AttemptID int64              // 0 for next and end
	Purpose   model.AgentPurpose // launch
	Outcome   model.AgentOutcome // kill, settle
	State     model.AttemptState // state
	Park      model.ParkReason   // park
	Hold      string             // park: what held it that nobody looks at after the run, so that no agent's approval may land it
	End       model.RunEndReason // end
	Check     *Check             // rerun, redeploy, and launch for a repair
	HeadSHA   string             // merge
	Outage    string             // rerun, redeploy, rebase, merge: the failure this repeats, or what was asked for, as Outages names it
	Note      string             // plain sentences for the event log and the report; the first says what happened, in at most noteLead characters
}

// Diff is a change against the default branch.
type Diff struct {
	Files []DiffFile
}

// DiffFile is one file of a Diff.
type DiffFile struct {
	Path    string
	OldPath string // when renamed
	Status  string // git's letter: A, M, D, R
	// Binary is whether git shows no lines for it, so nothing here was read.
	Binary bool
	// Mode is the file's new git mode when the change sets or changes it to
	// anything but a plain file: 100755, 120000 (a link), 160000 (a submodule).
	Mode    string
	Added   []string
	Removed []string
	// Old and New are the file's whole text before and after the change. A new
	// file has no Old, and a deleted one no New. Whole says that they were
	// read: it is false for a file that is not text, is over 4 MiB, or is a
	// link or a submodule. Files git shows no lines for have them too.
	Old, New string
	Whole    bool
}

var reSpace = regexp.MustCompile(`\s+`)

// oneLine makes text safe to show on one line.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	return cut(strings.TrimSpace(reSpace.ReplaceAllString(s, " ")), 300)
}

// noteLead is how much of a sentence of a note the report prints.
const noteLead = 160

// because says in one sentence what happened and why. What does not fit into
// the report is cut off the end.
func because(what, why string) string {
	if why = strings.TrimRight(oneLine(why), " .:;,"); why == "" {
		return what
	}
	s := []rune(what + ": " + why)
	if len(s) < noteLead { // one is left for the full stop
		return string(s)
	}
	return strings.TrimRight(string(s[:noteLead-3]), " .") + "..."
}

// sentences puts one sentence after the other.
func sentences(parts ...string) string {
	parts = slices.DeleteFunc(parts, func(s string) bool { return s == "" })
	for i, s := range parts {
		if i > 0 && s[0] >= 'a' && s[0] <= 'z' {
			s = strings.ToUpper(s[:1]) + s[1:]
		}
		if len(parts) > 1 && !strings.ContainsAny(s[len(s)-1:], ".!?") {
			s += "."
		}
		parts[i] = s
	}
	return strings.Join(parts, " ")
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n = max(n, 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
