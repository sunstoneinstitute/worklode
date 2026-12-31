package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// stateDir holds what the runner alone knows: which requests it has sent and
// not seen answered, what it saved from which sandbox, and which heads it
// pushed. Losing it costs time and money, never the run: everything the server
// knows is read from the server.
//
//	lock                      held while a runner uses the directory
//	runner                    this directory's name on the server
//	runs/<run>/state.json     the state below, replaced in one step
//	runs/<run>/work/<agent>/  a launch's workspace
//	runs/<run>/bundles/       work on its way out of a sandbox
//	runs/<run>/kept/          work that could not go to GitHub, for a person
type stateDir struct {
	root  string // Config.StateDir
	dir   string // runs/<run>
	name  string
	lock  *os.File
	mu    sync.Mutex
	state state
	// wrote runs after every write, for tests that stop the runner there.
	wrote func()
}

// state is the content of state.json.
type state struct {
	Repository string `json:"repository"` // the one the run's tasks are worked in
	// ReachedAt is when the server last answered. A runner that starts after a
	// long outage must know that another one may have taken over.
	ReachedAt time.Time `json:"reached_at"`
	// Epoch is the number under which this directory last took the run over.
	// Others is set when somebody else may have driven the run before or in
	// between: then there may be agents nobody here started.
	Epoch  int64 `json:"epoch,omitempty"`
	Others bool  `json:"others,omitempty"`
	// Next is the id of a request for a task whose answer has not been stored.
	Next     string                  `json:"next,omitempty"`
	Launches map[int64]*launch       `json:"launches,omitempty"` // by agent
	Attempts map[int64]*attemptState `json:"attempts,omitempty"`
	// Outages is what the rules remember of failures that were repeated.
	Outages map[string]run.Outage `json:"outages,omitempty"`
	// Full is when the disk of this machine had no room for a sandbox.
	Full *span `json:"full,omitempty"`
	// Stuck are copies of work that landed after its run, and that GitHub does
	// not let the runner delete.
	Stuck []string `json:"stuck,omitempty"`
	// First is what a person must read before anything else of the run.
	First []string `json:"first,omitempty"`
}

// launch is an agent the server has paid for, until its sandbox is removed.
type launch struct {
	Request  string             `json:"request"`
	First    bool               `json:"first,omitempty"` // paid for by NextAttempt
	Attempt  int64              `json:"attempt"`
	Purpose  model.AgentPurpose `json:"purpose"`
	Check    *run.Check         `json:"check,omitempty"`
	Since    time.Time          `json:"since,omitzero"` // like launchRequest.Since
	Reserved int64              `json:"reserved,omitempty"`
	Metered  bool               `json:"metered,omitempty"` // the meter may know it
	Started  bool               `json:"started,omitempty"` // its sandbox exists or did
	Failed   int                `json:"failed,omitempty"`  // how often starting it failed
	// FailedAt is when starting it failed first.
	FailedAt time.Time `json:"failed_at,omitzero"`
	// Tries is how often taking the work out of the dead sandbox was begun and
	// did not end well, TriedAt when it was begun first. LiveTries counts the
	// copies of the live one that went wrong in a row, and LiveAt is when the
	// last one was begun. They are written before each try, because the bundle
	// itself may be what stops the runner.
	Tries     int       `json:"tries,omitempty"`
	TriedAt   time.Time `json:"tried_at,omitzero"`
	LiveTries int       `json:"live_tries,omitempty"`
	LiveAt    time.Time `json:"live_at,omitzero"`
	// Final is the spend the meter gave when it was closed. Unknown is set when
	// it gave none, and Final is only what is certain.
	Final   *int64 `json:"final,omitempty"`
	Unknown bool   `json:"unknown,omitempty"`
	// SavedDead is set once the work of the dead sandbox is kept, so nothing
	// is left to take out of it.
	SavedDead bool `json:"saved_dead,omitempty"`
	// Keep is set when the work could not be taken out: the sandbox and its
	// workspace are then never removed.
	Keep bool `json:"keep,omitempty"`
}

// gaveUp reports whether the launch has failed to start for good, and counts
// as crashed.
func (l launch) gaveUp(now time.Time) bool {
	return l.Failed >= startTries && now.Sub(l.FailedAt) >= startPatience
}

// attemptState is what the runner knows about one attempt.
type attemptState struct {
	Task    string         `json:"task"`
	Branch  string         `json:"branch"`
	Request *launchRequest `json:"request,omitempty"`
	Save    *save          `json:"save,omitempty"`
	Result  *result        `json:"result,omitempty"`
	// Heads are the commits the runner pushed, oldest first. The last one may
	// not have arrived: it is written before the push.
	Heads    []string  `json:"heads,omitempty"`
	PushedAt time.Time `json:"pushed_at"`
	// Conflict is the commit that did not rebase without help.
	Conflict string `json:"conflict,omitempty"`
	// QueuedHead is the commit the runner last asked GitHub to merge.
	// LeftQueueAt is when the pull request had left the merge queue before that.
	QueuedHead  string    `json:"queued_head,omitempty"`
	LeftQueueAt time.Time `json:"left_queue_at,omitzero"`
	Rerun       *rerun    `json:"rerun,omitempty"`
	// Review is why ReviewedSHA needs a person's review.
	Review      string `json:"review,omitempty"`
	ReviewedSHA string `json:"reviewed_sha,omitempty"`
	// Reasons are the same, one by one. Told is what the review gate was told, and
	// Asked the newest request there that an agent began on (reviewgate.go).
	// Rejected is the commit that a reviewer wants changed, and Overruled is set
	// once it has merged like that.
	Reasons   []string `json:"reasons,omitempty"`
	Told      *told    `json:"told,omitempty"`
	Asked     *asked   `json:"asked,omitempty"`
	Rejected  string   `json:"rejected,omitempty"`
	Overruled bool     `json:"overruled,omitempty"`
	// Stopped is what the meter said when it cut off the last agent.
	Stopped *stopped `json:"stopped,omitempty"`
	// Place is where work that is not on the pull request is kept, and PlaceOf
	// names the save it holds. Held are files on this machine with work that
	// could not be taken in.
	Place   string   `json:"place,omitempty"`
	PlaceOf string   `json:"place_of,omitempty"`
	Held    []string `json:"held,omitempty"`
	// Secret is the credential that the files at Place hold, if any.
	Secret string `json:"secret,omitempty"`
	// Requests are what people want of the change, on the pull request that the
	// attempt goes on with. It is nil until somebody has looked.
	// EarlierDoubt is what the agent of an earlier run was not sure of: the next
	// text of the pull request replaces the one it is in.
	// Answered is set once an agent has changed something since.
	Requests     *run.Requests `json:"requests,omitempty"`
	Answered     bool          `json:"answered,omitempty"`
	EarlierDoubt string        `json:"earlier_doubt,omitempty"`
	// TakenUp is set once the runner's repository has the finished change that
	// the attempt began with.
	TakenUp bool `json:"taken_up,omitempty"`
	// Shown is what the pull request showed before a push that nobody has
	// looked behind yet (Runner.lookBehind). It is written before the push.
	Shown string `json:"shown,omitempty"`
	// Agreed is the last yes of a person that the run took back, or has pushed
	// something newer after. Ordered is the commit that the run last asked GitHub
	// to merge, written before that, until it has left the queue or GitHub has
	// refused: any other order is a person's.
	Agreed  *agreed `json:"agreed,omitempty"`
	Ordered string  `json:"ordered,omitempty"`
	// DraftBy is the person who has made the pull request a draft (Runner.theirs).
	// Turned is when the run itself last made it one, as GitHub lists it, and
	// Turning is "draft" or "ready" when the run has made it that since. A list of
	// events with nothing newer is behind then.
	DraftBy string    `json:"draft_by,omitempty"`
	Turned  time.Time `json:"turned,omitzero"`
	Turning string    `json:"turning,omitempty"`
	// Moved is whether another machine had the attempt before this one.
	Moved bool `json:"moved,omitempty"`
	// Behind is whether an agent had finished on another machine when this runner
	// took over, and what the server says of the attempt does not tell whether
	// its work was published.
	Behind bool `json:"behind,omitempty"`
	// Unseen says that it merged with a push that a person may not have seen, or
	// without work that this runner cannot find.
	Unseen string `json:"unseen,omitempty"`
	// Dropped is set when Place is needed no more, and the server may not have
	// been told yet.
	Dropped bool `json:"dropped,omitempty"`
	// HiddenNote is what the server was told of GitHub not showing the pull
	// request, while that lasts.
	HiddenNote string `json:"hidden_note,omitempty"`
	// Before names the workspaces of the agents that another runner lost. What
	// they did last is in no copy.
	Before []string `json:"before,omitempty"`
	// Was is what the server named before this runner told it of a workspace.
	Was *string `json:"was,omitempty"`
	// NoRoom is set while an agent on it waits for room on the disk.
	NoRoom bool `json:"no_room,omitempty"`
	// Lost is set while the newest work of the last agent is only in one of
	// those files: what was saved before is then a part of the change.
	Lost *lost `json:"lost,omitempty"`
	// Left is what the last agent's save left behind. The change is whole
	// without it, as far as anybody knows.
	Left *lost `json:"left,omitempty"`
}

// secretNote says what a person does about a credential in the files that hold
// the work, unless the note does.
func (s attemptState) secretNote(note string) string {
	if s.Secret == "" || strings.Contains(note, s.Secret) {
		return ""
	}
	first := "Take it"
	if how := revoke(s.Secret); how != "" {
		first = how + ", and take it"
	}
	return s.Secret + ", so no machine may push it. " + first + " out of every commit before you push."
}

// lost says why the work of an agent was given up, and where it is.
type lost struct {
	Agent int64  `json:"agent"`
	Why   string `json:"why"`
	Place string `json:"place"`
}

func (l *lost) say() string {
	if l == nil {
		return ""
	}
	return fmt.Sprintf("The last work of its agent could not be taken over. It is in %s: %s.", l.Place, l.Why)
}

// maxDoubt is how much a note repeats of what the agents say about the change.
// All of it is in the text of the pull request.
const maxDoubt = 300

// doubt says what the agents were not sure of, for the note a person reads.
func (st attemptState) doubt() string {
	if st.Result == nil || len(st.Result.Doubts) == 0 {
		return ""
	}
	say := []rune(strings.Join(st.Result.Doubts, " "))
	if len(say) > maxDoubt {
		say = append(say[:maxDoubt], '…')
	}
	return "The agent says: " + string(say)
}

// mergedNote is what a person must know of a pull request that merged with the
// commit head. The server keeps it until the change has landed: this machine may be
// lost before that.
func (st attemptState) mergedNote(number int64, head string) string {
	out := st.Unseen
	if s := st.Save; s != nil && s.Agent != 0 && (s.Changed && s.SHA != head && !slices.Contains(s.Was, head) || s.Snapshot != "" || s.Other > 0) {
		out = sentence(out, fmt.Sprintf("#%d has merged, and not all that the last agent did is in it: the rest is on the machine that ran it, %s.", number, hostname()))
	}
	return out
}

// leftNote says what is not in the change, for the note a person reads. merged
// is whether the change is on the default branch now.
func (st attemptState) leftNote(merged bool) string {
	where, held := "in the change", slices.Clone(st.Held)
	if merged {
		where = "in what landed"
	}
	var out string
	if l := st.Left; l != nil {
		held = slices.DeleteFunc(held, func(place string) bool { return place == l.Place })
		out = fmt.Sprintf("Not %s, but in %s: %s.", where, l.Place, l.Why)
	}
	if merged && len(held) > 0 {
		out = sentence(out, "Work of an earlier agent did not land and is in "+strings.Join(held, " and ")+".")
	}
	return out
}

// span is the first and the last time something was seen.
type span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// launchRequest is a call to StartAgent whose answer has not been stored.
type launchRequest struct {
	ID      string             `json:"id"`
	Purpose model.AgentPurpose `json:"purpose"`
	Check   *run.Check         `json:"check,omitempty"`
	// Since is when the agent before it began. An agent for what somebody asks for
	// in Worklode is for what came after that.
	Since time.Time `json:"since,omitzero"`
}

// save is the last work taken out of a sandbox.
type save struct {
	Saved
	Agent int64     `json:"agent"`
	At    time.Time `json:"at"` // when the export began
	// Was are the commits that held the same work before the run rebased it.
	Was []string `json:"was,omitempty"`
}

// key names what a save holds.
func (s *save) key() string { return fmt.Sprintf("%s+%s+%d", s.SHA, s.Snapshot, s.Other) }

// published is whether the newest commit is on the pull request, as far as the
// runner knows.
func (st *attemptState) published(a *model.RunAttempt) bool {
	return st.Save != nil && st.Save.Changed && st.Save.SHA == a.HeadSHA && a.PRNumber != 0
}

// allThere is whether the pull request has everything that was saved.
func (st *attemptState) allThere(a *model.RunAttempt) bool {
	return st.Save == nil || ((!st.Save.Changed || st.published(a)) && st.Save.Snapshot == "" && st.Save.Other == 0)
}

// knows is whether this runner can say what is kept off the pull request. Until it
// kept something or told the server of a workspace, what the server names stays.
func (st *attemptState) knows() bool {
	return st.Place != "" || len(st.Held) > 0 || st.Dropped || st.Was != nil
}

// beside names what is kept off the pull request once the newest commit is on it. ok
// is false when that is more than this runner can say now.
func (st attemptState) beside() (places string, ok bool) {
	if !st.knows() || st.Save == nil || st.Save.Snapshot != "" || st.Save.Other != 0 {
		return "", false
	}
	st.Place, st.Dropped = "", st.Dropped || st.Place != ""
	return st.places(), true
}

// places names everything of the attempt that is kept off its pull request.
func (st *attemptState) places() string {
	all := st.Held
	if st.Place != "" {
		all = append([]string{st.Place}, all...)
	}
	if len(all) > 0 || st.Dropped {
		all = append(slices.Clone(all), st.Before...)
	} else if st.Was != nil {
		return *st.Was
	}
	return strings.Join(all, " and ")
}

// lostWorkspace finds what workspaceOf wrote, with the machine's name, in the
// places that the server names.
var lostWorkspace = regexp.MustCompile(`the workspace of agent \d+ \(.*?\) on [^\s,]+`)

// result is what the attempt's agents said, for the pull request.
type result struct {
	Agent   int64              `json:"agent"`
	Outcome model.AgentOutcome `json:"outcome"`
	Title   string             `json:"title"`
	Body    string             `json:"body"`
	Note    string             `json:"note"`
	// Doubts are the notes of every agent that finished. A later agent does
	// not settle an earlier one's doubt.
	Doubts []string `json:"doubts,omitempty"`
}

type stopped struct {
	Agent int64  `json:"agent"`
	Note  string `json:"note"`
}

// rerun is the last repeat of a check the runner asked for.
type rerun struct {
	RunID   int64     `json:"run_id"`
	Check   string    `json:"check,omitempty"` // the one that failed
	Attempt int       `json:"attempt"`         // the attempt that failed
	Reruns  int       `json:"reruns"`          // what the server's count must become
	At      time.Time `json:"at"`
	// Sent is set once GitHub has answered. Before that, only GitHub knows
	// whether the repeat was asked for.
	Sent bool `json:"sent,omitempty"`
}

// openStateDir takes the directory for runID. It fails when another process
// has it.
func openStateDir(root string, runID int64) (*stateDir, error) {
	d := &stateDir{root: root, dir: filepath.Join(root, "runs", strconv.FormatInt(runID, 10))}
	for _, sub := range []string{"work", "bundles", "kept"} {
		if err := os.MkdirAll(filepath.Join(d.dir, sub), 0o700); err != nil {
			return nil, fmt.Errorf("make the state directory: %w", err)
		}
	}
	lock, err := lockFile(filepath.Join(root, "lock"))
	if err != nil {
		return nil, err
	}
	d.lock = lock
	if err := d.load(); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

func (d *stateDir) load() error {
	namePath := filepath.Join(d.root, "runner")
	name, err := os.ReadFile(namePath) //nolint:gosec // a fixed name in the runner's own directory
	switch {
	case err == nil && len(name) > 0:
		d.name = string(name)
	case err == nil || errors.Is(err, fs.ErrNotExist):
		host, _ := os.Hostname()
		if host == "" {
			host = "runner"
		}
		d.name = host + "-" + newID()[:8]
		if err := writeFile(namePath, []byte(d.name)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("read the runner's name: %w", err)
	}

	raw, err := os.ReadFile(d.path())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the state: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(raw, &d.state); err != nil {
			// A lost state is survivable, a runner that will not start is a
			// lost night. Keep the file for whoever looks into it.
			d.state = state{}
			if err := os.Rename(d.path(), d.path()+".broken"); err != nil {
				return fmt.Errorf("put a broken state file aside: %w", err)
			}
		}
	}
	if d.state.Launches == nil {
		d.state.Launches = map[int64]*launch{}
	}
	if d.state.Attempts == nil {
		d.state.Attempts = map[int64]*attemptState{}
	}
	if d.state.Outages == nil {
		d.state.Outages = map[string]run.Outage{}
	}
	return nil
}

// Unfinished returns the runs in a repository, oldest first, that a runner on
// this state directory left with an agent, or with a request for one.
func Unfinished(root, repository string) ([]int64, error) {
	dirs, err := os.ReadDir(filepath.Join(root, "runs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the state directory: %w", err)
	}
	var out []int64
	for _, dir := range dirs {
		id, err := strconv.ParseInt(dir.Name(), 10, 64)
		if err != nil {
			continue
		}
		var s state
		raw, err := os.ReadFile(filepath.Join(root, "runs", dir.Name(), "state.json")) //nolint:gosec // in the runner's own directory
		if err != nil || json.Unmarshal(raw, &s) != nil {
			continue // whoever opens it says what is wrong
		}
		open := s.Next != ""
		for _, l := range s.Launches {
			open = open || !l.Keep
		}
		for _, a := range s.Attempts {
			open = open || a.Request != nil
		}
		if open && strings.EqualFold(s.Repository, repository) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Name is what the server knows the runner of this state directory by. It is
// empty before the directory's first run.
func Name(root string) string {
	name, _ := os.ReadFile(filepath.Join(root, "runner")) //nolint:gosec // in the runner's own directory
	return string(name)
}

// Free reports whether the server would give the run to the runner of this name:
// nobody else drives it. now is the server's time.
func Free(r model.Run, name string, now time.Time) bool {
	return r.Runner == "" || r.Runner == name || r.RunnerSeenAt == nil || now.Sub(*r.RunnerSeenAt) > takeoverAfter
}

func (d *stateDir) path() string { return filepath.Join(d.dir, "state.json") }

func (d *stateDir) workspace(agent int64) string {
	return filepath.Join(d.dir, "work", strconv.FormatInt(agent, 10))
}

func (d *stateDir) bundle(agent int64) string {
	return filepath.Join(d.dir, "bundles", strconv.FormatInt(agent, 10)+".bundle")
}

// tidy removes the files of a launch that is over. The workspace is the
// launcher's to remove; this is for one whose sandbox never started.
func (d *stateDir) tidy(agent int64) {
	_ = os.RemoveAll(d.workspace(agent))
	_ = os.RemoveAll(d.workspace(agent) + ".new")
	_ = os.Remove(d.bundle(agent))
}

// asking reports whether the open launch of an attempt may be the answer to a
// request that did not arrive here yet.
func (d *stateDir) asking(a *model.RunAttempt) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.state.Attempts[a.ID]
	return st != nil && st.Request != nil || st == nil && d.state.Next != "" && len(a.Agents) == 1
}

// update changes the state and returns once the change is on disk. Nothing
// may be done on the strength of a change that did not get there.
func (d *stateDir) update(fn func(*state)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	fn(&d.state)
	raw, err := json.MarshalIndent(&d.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the state: %w", err)
	}
	if err := writeFile(d.path(), raw); err != nil {
		return err
	}
	if d.wrote != nil {
		d.wrote()
	}
	return nil
}

// updateAttempt changes one attempt's state, creating it when there is none.
func (d *stateDir) updateAttempt(a *model.RunAttempt, fn func(*attemptState)) error {
	return d.update(func(s *state) { fn(s.forAttempt(a)) })
}

// remember writes an attempt down that has no record here yet.
func (d *stateDir) remember(a *model.RunAttempt) error {
	d.mu.Lock()
	known := d.state.Attempts[a.ID] != nil
	d.mu.Unlock()
	if known {
		return nil
	}
	return d.updateAttempt(a, func(*attemptState) {})
}

func (d *stateDir) updateLaunch(agent int64, fn func(*launch)) error {
	return d.update(func(s *state) {
		if l := s.Launches[agent]; l != nil {
			fn(l)
		}
	})
}

func (s *state) forAttempt(a *model.RunAttempt) *attemptState {
	st := s.Attempts[a.ID]
	if st == nil {
		st = &attemptState{Task: a.Task, Branch: a.Branch, Moved: true}
		// The directory is new and the attempt is not: another runner drove it
		// before. What that one pushed is all there is to go on.
		if a.HeadSHA != "" {
			st.Heads = []string{a.HeadSHA}
			st.Save = &save{Saved: Saved{SHA: a.HeadSHA, Changed: true}}
			if n := len(a.Agents); n > 0 && a.State == model.AttemptWorking {
				last := a.Agents[n-1]
				st.Behind = last.Outcome == model.AgentDone && last.SpentMicros > 0 // else it never began (nothingToDo)
			}
			switch {
			case a.State == model.AttemptMerging, a.Earlier != nil && a.Earlier.HeadSHA == a.HeadSHA && !mayHavePushed(a):
				// That runner has looked, or never pushed.
			case a.State != model.AttemptMerged:
				st.Shown = shownUnknown
			case a.Note != "": // its mergedNote
				st.Unseen = a.Note
				s.First = append(s.First, a.Task+": "+a.Note)
			}
		}
		st.Before = lostWorkspace.FindAllString(a.SavedAt, -1)
		if a.State == model.AttemptMerging {
			st.QueuedHead, st.Ordered = a.HeadSHA, a.HeadSHA
		}
		s.Attempts[a.ID] = st
	}
	return st
}

// begin makes the state of an attempt that this runner has just been given.
// Nobody has pushed for it since a person looked at its pull request, if any.
func (s *state) begin(a *model.RunAttempt) {
	st := s.forAttempt(a)
	st.Shown, st.Moved = "", false
}

// mayHavePushed is whether an attempt that goes on with a pull request had
// something to push already: its agent's work, or the finished change on top of
// the newest default branch.
func mayHavePushed(a *model.RunAttempt) bool {
	return finished(a) || slices.ContainsFunc(a.Agents, func(g model.RunAgent) bool { return g.Outcome == model.AgentDone })
}

// attempt returns a copy of one attempt's state. What its pointers lead to is
// never changed in place: a change replaces it.
func (d *stateDir) attempt(a *model.RunAttempt) attemptState {
	d.mu.Lock()
	defer d.mu.Unlock()
	if st := d.state.Attempts[a.ID]; st != nil {
		return *st
	}
	fresh := state{Attempts: map[int64]*attemptState{}}
	return *fresh.forAttempt(a)
}

func (d *stateDir) launch(agent int64) (launch, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l := d.state.Launches[agent]; l != nil {
		return *l, true
	}
	return launch{}, false
}

// read runs fn on the state, which must not change it.
func (d *stateDir) read(fn func(*state)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fn(&d.state)
}

func (d *stateDir) close() {
	if d.lock != nil {
		_ = d.lock.Close() // the lock goes with the file
		d.lock = nil
	}
}

// fsync is a variable for tests that write the state thousands of times.
var fsync = (*os.File).Sync

// writeFile replaces path in one step: whoever reads it, after a crash too,
// finds the old content or the new.
func writeFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // gone already after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = fsync(tmp)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if d, err := os.Open(dir); err == nil { //nolint:gosec // the runner's own directory
		_ = fsync(d) // makes the rename itself last; best effort on odd filesystems
		_ = d.Close()
	}
	return nil
}
