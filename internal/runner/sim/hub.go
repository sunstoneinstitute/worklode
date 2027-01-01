package sim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Hub is GitHub for one repository: a real bare git repository with branches,
// pull requests, check runs, a merge queue and deploys around it. A merge is a
// commit on main, and what a change still lacks is read from its files, so
// nothing here depends on what a controller says.
//
// Two changes that touch the same path conflict until the later one is rebased
// (contracts: "without a rebase, conflict"; "a rebase always succeeds"). Git
// alone would merge most of them, because every writer has its own room in a
// file, so Hub refuses by path what has not been rebased, as a repository that
// wants branches up to date does, and git makes every rebase work.
//
// The merge queue tests every change in it at the same time, each on top of the
// main of that moment, for ci.minutes. The real one tests a change on top of
// those before it, and starts again when one of them leaves.
type Hub struct {
	w      *World
	bare   string // the repository
	remote string // the URL controllers use: a link to bare, gone while GitHub cannot be reached
	people string // a clone other people work in

	heads  map[string]string // branch: the commit it was at when last looked at
	prs    []*PullRequest
	queue  []*PullRequest
	suites map[int64]*suite
	lastID int64
	main   []landing
	// devAway is until when no deploy to dev works, whatever is in it, and
	// rolledBack counts the repeats that put an older commit on dev.
	devAway    time.Time
	rolledBack int
	infra      map[string]infraLoss // job: until when every run of it fails
	others     int
	works      map[string]workFound // commit + task: what it holds
	clash      map[string]bool      // main + head: whether it needs a rebase
	mute       bool                 // it does not say that somebody wants a change
	allDrafts  bool                 // it calls every pull request a draft that nothing merges, and makes none one
	traps      []*trap
	breaks     *breakage
	index      string        // GIT_INDEX_FILE for git, when a call needs one of its own
	late       time.Duration // so far behind is what it lists of events
	oneLogin   bool          // the runner has the token of theOwner
	otherApp   bool          // another App does with drafts what people would
}

// PullRequest is one pull request and everything GitHub knows about it.
type PullRequest struct {
	number   int64
	task     *taskTruth
	branch   string
	title    string
	body     string
	head     string
	state    string // open, closed or merged
	draft    bool   // GitHub merges it only from the queue, if it is in there
	armed    bool   // merges by itself once the checks pass
	dequeued string // why the queue threw it out, since it was last queued
	dequeues int    // how often that happened
	mergeSHA string
	checks   *suite // on head
	inQueue  *suite // the queue's latest run for it, on the queue's commit
	opened   time.Time
	updated  time.Time
	byPerson bool      // a person merges it, who has looked at it
	approved string    // the head that person looked at
	saw      string    // what it did then to files a person has to look at
	said     []said    // reviews and comments, oldest first
	raced    bool      // a person made it ready and approved it while the runner was pushing
	ordered  time.Time // when a person said yes to it last
	notYet   time.Time // since when a person wants it to be a draft
	shown    bool      // the runner has seen that
	opener   string    // who has opened it, when that was a person and GitHub shows it
	turned   runner.Turned
	events   []listed  // oldest first
	pushedAt time.Time // when its head arrived
	base     string    // where a person has pointed it; empty for main
	before   string    // the head before the newest push
	stale    bool      // it has merged at before, and GitHub shows it as open once more

	// orderedBy is who had it merged last, where the review gate counts, and
	// armedSaid what the server was told of armed. nodded is the head that a person
	// approved in Worklode, and noddedAt what saw is for approved.
	orderedBy string
	armedSaid bool
	nodded    string
	noddedAt  string
}

// suite is one run of the repository's checks on one commit.
type suite struct {
	id      int64
	sha     string
	pr      *PullRequest
	queue   bool
	spoiled bool // the queue's own run fails once, whatever the change is
	dropped bool // a newer push or a dequeue made it pointless
	jobs    []*job
}

type job struct {
	id         int64
	name       string
	attempt    int
	conclusion string // empty while it runs
	log        string
	passed     bool // an attempt on this commit passed
	finished   time.Time
}

type infraLoss struct {
	until time.Time
	log   string
}

const mainBranch = "main"

// repoName is the repository every task's change goes to.
const repoName = "sunstoneinstitute/sim"

func newHub(w *World, dir string) (*Hub, error) {
	h := &Hub{
		w: w, bare: filepath.Join(dir, "github.git"), remote: filepath.Join(dir, "remote", "sim.git"),
		people: filepath.Join(dir, "people"), heads: map[string]string{}, suites: map[int64]*suite{},
		infra: map[string]infraLoss{}, works: map[string]workFound{}, clash: map[string]bool{},
	}
	seed := filepath.Join(dir, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		return nil, err
	}
	for _, p := range h.settlePaths() {
		full := filepath.Join(seed, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(h.baseline(p)), 0o644); err != nil {
			return nil, err
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", mainBranch}, {"add", "-A"}, {"commit", "-q", "-m", "The repository before the night"},
	} {
		if _, err := h.git(seed, "owner", args...); err != nil {
			return nil, err
		}
	}
	if _, err := h.git("", "owner", "clone", "-q", "--bare", seed, h.bare); err != nil {
		return nil, err
	}
	if _, err := h.git(h.bare, "owner", "worktree", "add", "-q", "--detach", h.people, mainBranch); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(seed); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(h.remote), 0o755); err != nil {
		return nil, err
	}
	if err := os.Symlink(h.bare, h.remote); err != nil {
		return nil, err
	}
	sha, _ := h.rev(mainBranch)
	h.main = []landing{{sha: sha, deploy: run.DeployConfirmed}}
	h.heads = h.branches()
	return h, nil
}

// settlePaths makes every path the scenario touches a file, and returns them
// all. A path that is also the directory of another one stands for a file in
// that directory.
func (h *Hub) settlePaths() []string {
	all := map[string]bool{}
	each := func(fn func(string) string) {
		for _, t := range h.w.order {
			for _, touches := range [][]string{t.Touches, t.Work.Repair.Touches} {
				for i, p := range touches {
					touches[i] = fn(p)
				}
			}
		}
		for i := range h.w.sc.Others {
			for j, p := range h.w.sc.Others[i].Touches {
				h.w.sc.Others[i].Touches[j] = fn(p)
			}
		}
	}
	each(func(p string) string {
		p = filepath.ToSlash(filepath.Clean(p))
		all[p] = true
		return p
	})
	isDir := func(p string) bool {
		for q := range all {
			if p == "." || strings.HasPrefix(q, p+"/") {
				return true
			}
		}
		return false
	}
	files := map[string]bool{"README.md": true}
	each(func(p string) string {
		if isDir(p) {
			p = strings.TrimPrefix(p+"/all.txt", "./")
		}
		files[p] = true
		return p
	})
	for _, t := range h.w.order {
		for _, f := range t.allFiles() {
			files[f] = true
		}
	}
	return sortedKeys(files)
}

// baseline is what a file holds before the night: a room for everybody who may
// write in it. A line added in one room never disturbs another, so git can
// always put two changes together.
func (h *Hub) baseline(path string) string {
	var b strings.Builder
	n := 0
	space := func() {
		for range 4 {
			n++
			fmt.Fprintf(&b, "// line %d of %s\n", n, path)
		}
	}
	if strings.HasSuffix(path, ".go") {
		// The rules hold a Go file that does not parse.
		fmt.Fprintf(&b, "package %s\n\n", packageOf(path))
	}
	space()
	rooms := []string{colleagueRoom}
	for _, t := range h.w.order {
		if slices.Contains(t.allFiles(), path) {
			rooms = append(rooms, t.room(), t.personRoom())
		}
	}
	for _, r := range rooms {
		b.WriteString(endOfRoom(r))
		space()
	}
	return b.String()
}

// packageOf is a name for the package of a Go file, whatever its folder is
// called.
func packageOf(file string) string {
	dir := filepath.Base(filepath.Dir(file))
	if dir == "." || filepath.Base(file) == "main.go" {
		return "main"
	}
	return "p" + regexp.MustCompile(`[^a-z0-9]`).ReplaceAllString(strings.ToLower(dir), "")
}

const colleagueRoom = "colleagues"

func (t *taskTruth) room() string       { return "task " + t.key() }
func (t *taskTruth) personRoom() string { return "a person on task " + t.key() }

func endOfRoom(room string) string { return "// end of the room for " + room + "\n" }

// writeLine adds a line at the end of a room.
func writeLine(path, room, line string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	end := []byte(endOfRoom(room))
	i := bytes.LastIndex(data, end)
	if i < 0 {
		return fmt.Errorf("%s has no room for %s", path, room)
	}
	return os.WriteFile(path, slices.Insert(data, i, []byte(line+"\n")...), 0o644)
}

// git runs git as who, at the world's time.
func (h *Hub) git(dir, who string, args ...string) (string, error) {
	cmd := gitexec.CmdContext(context.Background(), dir, append([]string{
		"-c", "user.name=" + who, "-c", "user.email=" + who + "@example.com", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.hooksPath=/dev/null", "-c", "advice.detachedHead=false",
	}, args...)...)
	date := h.w.now.Format(time.RFC3339)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	if h.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+h.index)
	}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errs.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// must is git for calls that can fail only when the simulator is wrong.
func (h *Hub) must(dir, who string, args ...string) string {
	out, err := h.git(dir, who, args...)
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	return out
}

func (h *Hub) rev(name string) (string, bool) {
	out, err := h.git(h.bare, "github", "rev-parse", "--verify", "-q", name)
	return out, err == nil
}

// branches is every branch and the commit it is at.
func (h *Hub) branches() map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(h.must(h.bare, "github", "for-each-ref", "--format=%(objectname) %(refname:strip=2)", "refs/heads")) {
		sha, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		out[name] = sha
	}
	return out
}

// taskOf is the task a branch belongs to, by the ref its name starts with.
func (h *Hub) taskOf(branch string) *taskTruth {
	for ref, t := range h.w.byRef {
		if strings.HasPrefix(branch, ref+"-") {
			return t
		}
	}
	return nil
}

// pushed looks at which branches moved since the last look and does what
// GitHub does about them. Every write through git is followed by it.
func (h *Hub) pushed(byPerson bool) {
	now := h.branches()
	old := h.heads
	h.heads = now
	for _, name := range sortedKeys(now) {
		if name == mainBranch || old[name] == now[name] {
			continue
		}
		t := h.taskOf(name)
		for _, pr := range h.prs {
			if pr.state == "open" && pr.branch == name {
				h.newHead(pr, now[name])
			}
		}
		if t != nil && !byPerson {
			h.w.emit(t, "pushed")
		}
	}
}

func (h *Hub) newHead(pr *PullRequest, sha string) {
	pr.before, pr.head, pr.updated, pr.pushedAt = pr.head, sha, h.w.now, h.w.now
	if slices.Contains(h.queue, pr) {
		h.leaveQueue(pr, "a new commit was pushed")
	}
	h.webhookPR(pr, "synchronize")
	h.check(pr)
}

// openPR opens a pull request for a branch, or updates the open one.
func (h *Hub) openPR(branch, title, body string, draft bool) (*PullRequest, error) {
	sha, ok := h.rev("refs/heads/" + branch)
	if !ok {
		return nil, fmt.Errorf("no branch %s on GitHub", branch)
	}
	if pr := h.pr(branch); pr != nil && pr.state == "open" {
		pr.title, pr.body = title, body
		return pr, nil
	}
	if h.isOnMain(sha) {
		return nil, fmt.Errorf("no commits between main and %s", branch)
	}
	pr := &PullRequest{number: int64(len(h.prs) + 1), task: h.taskOf(branch), branch: branch, title: title, body: body, head: sha, state: "open", draft: draft, opened: h.w.now, updated: h.w.now, pushedAt: h.w.now}
	h.prs = append(h.prs, pr)
	h.webhookPR(pr, "opened")
	if pr.task != nil {
		if pr.task.closed {
			h.w.breach(ForbiddenStart, pr.task.ID, "a pull request is opened again after a person closed it")
		}
		if h.w.sc.peopled() && len(pr.task.merges) > 0 {
			h.w.breach(Overruled, pr.task.ID, "a second pull request is opened after a person merged the first")
		}
		h.w.emit(pr.task, "pr_opened")
	}
	h.check(pr)
	return pr, nil
}

// pr is the newest pull request for a branch, nil when there is none.
func (h *Hub) pr(branch string) *PullRequest {
	for _, pr := range slices.Backward(h.prs) {
		if pr.branch == branch {
			return pr
		}
	}
	return nil
}

// find is the pull request n, or the newest one for a branch when n is zero.
func (h *Hub) find(branch string, n int64) *PullRequest {
	if n == 0 {
		return h.pr(branch)
	}
	return h.byNumber(n)
}

func (h *Hub) byNumber(n int64) *PullRequest {
	if n < 1 || int(n) > len(h.prs) {
		return nil
	}
	return h.prs[n-1]
}

func (h *Hub) isOnMain(sha string) bool {
	_, err := h.git(h.bare, "github", "merge-base", "--is-ancestor", sha, "refs/heads/"+mainBranch)
	return err == nil
}

// check starts the checks on a pull request's head. A run for an older head is
// cancelled, as the repository's workflows do.
func (h *Hub) check(pr *PullRequest) {
	if pr.checks != nil && pr.checks.sha == pr.head {
		return
	}
	if pr.checks != nil {
		pr.checks.dropped = true
	}
	pr.checks = h.startSuite(pr, pr.head, false)
	if pr.task != nil {
		h.w.emit(pr.task, "checks_started")
	}
}

func (h *Hub) nextID() int64 {
	h.lastID++
	return h.lastID
}

func (h *Hub) startSuite(pr *PullRequest, sha string, queue bool) *suite {
	s := &suite{id: h.nextID(), sha: sha, pr: pr, queue: queue}
	h.suites[s.id] = s
	for _, name := range h.w.sc.CI.Jobs {
		s.jobs = append(s.jobs, &job{name: name})
	}
	for i := range s.jobs {
		h.runJob(s, i)
	}
	return s
}

// runJob starts an attempt of the ith job. All jobs take ci.minutes, so a run
// is one thing that is going on or not.
func (h *Hub) runJob(s *suite, i int) {
	j := s.jobs[i]
	j.id, j.conclusion, j.log = h.nextID(), "", ""
	j.attempt++
	attempt := j.attempt
	h.w.after(minutes(h.w.sc.CI.Minutes), func() {
		if s.dropped || j.attempt != attempt {
			return
		}
		j.conclusion, j.log = h.judge(s, j)
		j.finished = h.w.now
		j.passed = j.passed || j.conclusion == "success"
		h.conclude(s)
	})
}

// judge decides how an attempt of a job ends.
func (h *Hub) judge(s *suite, j *job) (conclusion, log string) {
	if loss, ok := h.infra[j.name]; ok && loss.until.After(h.w.now) {
		return "failure", loss.log
	}
	if s.spoiled && j.name == h.lastJob() {
		s.spoiled = false
		return "failure", "The merge group's run of " + j.name + " failed.\nError: Process completed with exit code 1.\n"
	}
	t := s.pr.task
	if t == nil {
		return "success", ""
	}
	repaired := h.work(s.sha, t).repairs
	for i, r := range t.red {
		if r.job != j.name {
			continue
		}
		t.red = slices.Delete(t.red, i, i+1)
		if r.real {
			t.needed = slices.Insert(t.needed, min(repaired, len(t.needed)), defect{job: r.job, log: r.log})
		}
		h.w.logf("%s: the %s check fails (%s)", t.ID, j.name, r.cause())
		return "failure", r.log
	}
	if repaired < len(t.needed) && t.needed[repaired].job == j.name {
		return "failure", t.needed[repaired].log
	}
	return "success", ""
}

func (h *Hub) lastJob() string { return h.w.sc.CI.Jobs[len(h.w.sc.CI.Jobs)-1] }

// conclude does what follows once every job of a suite has ended.
func (h *Hub) conclude(s *suite) {
	green := true
	for _, j := range s.jobs {
		if j.conclusion == "" {
			return
		}
		green = green && j.conclusion == "success"
	}
	pr := s.pr
	pr.updated = h.w.now
	h.webhookRun(s, green)
	if pr.task != nil && !s.queue {
		if green {
			h.w.emit(pr.task, "checks_green")
		} else {
			h.w.emit(pr.task, "checks_red")
		}
	}
	switch {
	case s.dropped || pr.state != "open":
	case s.queue && green:
		if !h.entryWaits(pr, s) {
			h.land(pr, s)
		}
	case s.queue:
		h.leaveQueue(pr, "its checks failed in the queue")
	case green && pr.armed && pr.checks == s:
		h.enqueue(pr)
	}
}

// green reports whether every required check on the head has passed.
func (pr *PullRequest) green() bool {
	if pr.checks == nil || pr.checks.sha != pr.head {
		return false
	}
	for _, j := range pr.checks.jobs {
		if j.conclusion != "success" {
			return false
		}
	}
	return true
}

// rerunFailed repeats the failed jobs of a run.
func (h *Hub) rerunFailed(runID int64) error {
	s := h.suites[runID]
	if s == nil {
		return h.redeploy(runID)
	}
	if s.dropped && s.queue {
		// The queue's branch is gone, so there is nothing to check out.
		return fmt.Errorf("workflow run %d can no longer be repeated", runID)
	}
	started := false
	for i, j := range s.jobs {
		if j.conclusion != "" && j.conclusion != "success" {
			h.runJob(s, i)
			started = true
		}
	}
	if started && s.pr.task != nil {
		h.w.emit(s.pr.task, "checks_started")
	}
	return nil
}

// conflicts reports whether a commit must be rebased before it can merge:
// main has a change to one of its paths that it was not made on top of.
func (h *Hub) conflicts(sha string) bool {
	main := h.heads[mainBranch]
	key := main + sha
	if known, ok := h.clash[key]; ok {
		return known
	}
	base := h.must(h.bare, "github", "merge-base", main, sha)
	clash := false
	if base != main {
		theirs := strings.Fields(h.must(h.bare, "github", "diff", "--name-only", base, main))
		for _, p := range strings.Fields(h.must(h.bare, "github", "diff", "--name-only", base, sha)) {
			clash = clash || slices.Contains(theirs, p)
		}
	}
	h.clash[key] = clash
	return clash
}

// mergeOnMain makes the commit that merging a pull request now would put on
// main. ok is false when it needs a rebase first.
func (h *Hub) mergeOnMain(pr *PullRequest) (sha string, ok bool) {
	if h.conflicts(pr.head) {
		return "", false
	}
	main := h.heads[mainBranch]
	tree, err := h.git(h.bare, "github", "merge-tree", "--write-tree", "--no-messages", main, pr.head)
	if err != nil {
		h.w.logf("pull request %d does not merge: %v", pr.number, err)
		return "", false
	}
	return h.must(h.bare, "github", "commit-tree", tree, "-p", main, "-m", fmt.Sprintf("%s (#%d)", pr.title, pr.number)), true
}

// enqueue puts a pull request into the merge queue. GitHub refuses one that is
// not green or does not merge.
func (h *Hub) enqueue(pr *PullRequest) error {
	switch {
	case slices.Contains(h.queue, pr):
		return nil
	case pr.state != "open":
		return fmt.Errorf("pull request %d is %s", pr.number, pr.state)
	case pr.draft:
		return fmt.Errorf("pull request %d is still a draft", pr.number)
	case !pr.green():
		return fmt.Errorf("pull request %d: required checks have not passed", pr.number)
	case h.w.gate.holds(pr.head) != "":
		return errors.New(h.w.gate.holds(pr.head))
	case h.conflicts(pr.head):
		pr.armed = false
		return fmt.Errorf("pull request %d does not merge cleanly", pr.number)
	}
	h.queue = append(h.queue, pr)
	pr.dequeued, pr.inQueue, pr.updated = "", nil, h.w.now
	h.list(pr)
	h.webhookQueue(pr, "")
	if pr.task != nil {
		h.w.emit(pr.task, "queued")
	}
	if slices.Contains(h.queue, pr) { // no fault on that moment took it out
		h.tryOnMain(pr)
	}
	return nil
}

// tryOnMain starts the queue's own run for a change.
func (h *Hub) tryOnMain(pr *PullRequest) {
	if t := pr.task; t != nil && len(t.rejects) > 0 {
		cause := t.rejects[0]
		t.rejects = t.rejects[1:]
		if h.reject(pr, cause) {
			return
		}
	}
	sha, ok := h.mergeOnMain(pr)
	if !ok {
		h.leaveQueue(pr, "it conflicts with main")
		return
	}
	spoiled := pr.inQueueSpoiled()
	pr.inQueue = h.startSuite(pr, sha, true)
	pr.inQueue.spoiled = spoiled
	h.webhookEntry(pr.inQueue, "")
}

func (pr *PullRequest) inQueueSpoiled() bool {
	if pr.task == nil || !pr.task.spoilQueue {
		return false
	}
	pr.task.spoilQueue = false
	return true
}

// reject throws a queued change out for a cause, and reports whether it is
// out. A failed check takes the length of the queue's run to show.
func (h *Hub) reject(pr *PullRequest, cause string) bool {
	if cause == "conflict" {
		// Somebody else's change to the same lines gets there first, so the
		// change needs the rebase the fault speaks of.
		h.mergeOther(pr.task.files()[:1])
		if slices.Contains(h.queue, pr) {
			h.leaveQueue(pr, "it conflicts with main")
		}
		return true
	}
	if pr.inQueue != nil {
		pr.inQueue.spoiled = true
	} else {
		pr.task.spoilQueue = true
	}
	return false
}

func (h *Hub) leaveQueue(pr *PullRequest, why string) {
	i := slices.Index(h.queue, pr)
	if i < 0 {
		return
	}
	h.queue = slices.Delete(h.queue, i, i+1)
	if pr.inQueue != nil {
		pr.inQueue.dropped = true
	}
	pr.dequeued, pr.armed, pr.updated = why, false, h.w.now
	pr.dequeues++
	h.list(pr)
	h.w.logf("pull request %d leaves the queue: %s", pr.number, why)
	h.webhookEntry(pr.inQueue, "dequeued")
	h.webhookQueue(pr, reasonOf(why))
	h.tellArmed(pr)
}

// takeOut is somebody taking a change out of the queue on purpose.
func (h *Hub) takeOut(pr *PullRequest) {
	if slices.Contains(h.queue, pr) {
		h.leaveQueue(pr, "somebody took it out")
		pr.dequeues-- // the queue did not throw it out
		h.list(pr)
	}
	pr.armed = false
	h.tellArmed(pr)
}

// land puts the queue's commit on main. When another change landed while it was
// tested, it is merged again on top, as if that change had stood in the queue
// before it.
func (h *Hub) land(pr *PullRequest, s *suite) {
	sha := s.sha
	if parent := h.must(h.bare, "github", "rev-parse", sha+"^"); parent != h.heads[mainBranch] {
		var ok bool
		if sha, ok = h.mergeOnMain(pr); !ok {
			h.leaveQueue(pr, "it conflicts with main")
			return
		}
	}
	h.queue = slices.DeleteFunc(h.queue, func(q *PullRequest) bool { return q == pr })
	h.list(pr)
	h.w.judgeOrder(pr)
	h.w.gate.judgeLanding(pr)
	h.webhookEntry(pr.inQueue, "merged")
	h.webhookQueue(pr, "MERGE")
	pr.state, pr.mergeSHA, pr.updated, pr.armed = "merged", sha, h.w.now, false
	h.advanceMain(sha, pr.task)
	h.must(h.bare, "github", "update-ref", "-d", "refs/heads/"+pr.branch)
	delete(h.heads, pr.branch)
	h.webhookPR(pr, "closed")
	h.webhookPush(sha, pr)
	if t := pr.task; t != nil {
		t.merges = append(t.merges, pr)
		if len(t.merges) > 1 {
			h.w.breach(HeldTwice, t.ID, "a second change is merged")
		}
		if t.closed {
			h.w.breach(ForbiddenStart, t.ID, "it merges after a person closed its pull request")
		}
		if why := needsReview(h.changedBy(sha)); why != "" && !pr.noddedFor(h, sha) && (pr.approved == "" || pr.saw != h.heldPart(sha+"^", sha)) {
			who := "no person has looked at it"
			if pr.approved != "" {
				who = "that part has changed since a person approved it"
				if pr.raced {
					who = "a person made the draft ready and ordered the merge while the run pushed that part"
				}
				if pr.raced && h.w.couldSee(pr.ordered) {
					who += ", and the run has had the time to take that back"
				}
			}
			h.w.unseen[t.ID] = true
			h.w.breach(Unreviewed, t.ID, "it merges, and %s: %s", who, why)
		}
		if at, asked := pr.askedAgainst(); asked && !pr.byPerson && !h.w.gate.enforced() && h.w.couldSee(at) {
			h.w.breach(Overruled, t.ID, "it merges while somebody wants it changed")
		}
		if at := pr.notYet; !at.IsZero() && h.w.couldSee(at) {
			h.w.breach(Overruled, t.ID, "it merges after a person made it a draft")
		}
		// The stop ends the run, and not the project's review gate.
		if at := h.w.stoppedAt; at != nil && h.w.now.Sub(*at) > stopGrace && pr.orderedBy != theGate {
			h.w.breach(AfterStop, t.ID, "it merges %.0f minutes after the stop", h.w.now.Sub(*at).Minutes())
		}
		h.w.emit(t, "merged")
	}
}

// changedBy is every file that a commit on main has changed.
func (h *Hub) changedBy(sha string) []string {
	return strings.Split(strings.TrimRight(h.must(h.bare, "github", "diff", "--name-only", "--no-renames", "-z", sha+"^", sha), "\x00"), "\x00")
}

// noddedFor is whether a person has approved in Worklode what a commit on main does to
// the files that a person has to look at.
func (pr *PullRequest) noddedFor(h *Hub, sha string) bool {
	return pr.nodded != "" && pr.noddedAt == h.heldPart(sha+"^", sha)
}

// approve is a person looking at a pull request as it is now.
func (h *Hub) approve(pr *PullRequest) {
	pr.byPerson, pr.approved, pr.ordered = true, pr.head, h.w.now
	pr.saw = h.heldPart(h.must(h.bare, "github", "merge-base", mainBranch, pr.head), pr.head)
}

// heldPart is what a change does to the files that a person has to look at. It
// stays the same when the change is only moved to a newer main.
func (h *Hub) heldPart(from, to string) string {
	var held []string
	for _, f := range strings.Split(strings.TrimRight(h.must(h.bare, "github", "diff", "--name-only", "--no-renames", "-z", from, to), "\x00"), "\x00") {
		if needsReview([]string{f}) != "" {
			held = append(held, f)
		}
	}
	if len(held) == 0 {
		return ""
	}
	var b strings.Builder
	for l := range strings.Lines(h.must(h.bare, "github", append([]string{"diff", "--no-renames", "-U0", from, to, "--"}, held...)...)) {
		if !strings.HasPrefix(l, "index ") && !strings.HasPrefix(l, "@@") {
			b.WriteString(strings.TrimRight(l, "\n") + "\n")
		}
	}
	return b.String()
}

// commitAll commits everything in a clone, and reports whether there was
// anything.
func (h *Hub) commitAll(dir, who, message string) bool {
	h.must(dir, who, "add", "-A")
	_, err := h.git(dir, who, "commit", "-q", "-m", message)
	return err == nil
}

// mergeOther lands somebody else's change to files on main.
func (h *Hub) mergeOther(files []string) {
	h.others++
	h.must(h.people, "colleague", "checkout", "-q", "--detach", "refs/heads/"+mainBranch)
	for _, f := range files {
		if err := writeLine(filepath.Join(h.people, f), colleagueRoom, fmt.Sprintf("// change %d by a colleague", h.others)); err != nil {
			panic(fmt.Sprintf("simulator: %v", err))
		}
	}
	if !h.commitAll(h.people, "colleague", fmt.Sprintf("A colleague's change %d", h.others)) {
		return
	}
	sha := h.must(h.people, "colleague", "rev-parse", "HEAD")
	h.w.logf("a colleague merges a change to %s", strings.Join(files, ", "))
	h.advanceMain(sha, nil)
	h.webhookPush(sha, nil)
}

// personPushes adds a person's commit to a branch, and makes the branch when
// it is not there yet.
func (h *Hub) personPushes(t *taskTruth, branch string) {
	from := mainBranch
	if _, ok := h.rev("refs/heads/" + branch); ok {
		from = branch
	}
	t.pushes++
	h.must(h.people, "person", "checkout", "-q", "--detach", "refs/heads/"+from)
	if err := writeLine(filepath.Join(h.people, t.files()[0]), t.personRoom(), fmt.Sprintf("// task %s change %d by a person", t.key(), t.pushes)); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	h.commitAll(h.people, "person", "Let me fix this myself")
	h.must(h.people, "person", "update-ref", "refs/heads/"+branch, "HEAD")
	h.pushed(true)
}

// closePR is a person closing a pull request without merging it.
func (h *Hub) closePR(pr *PullRequest) {
	if slices.Contains(h.queue, pr) {
		h.leaveQueue(pr, "it was closed")
	}
	pr.state, pr.armed, pr.updated = "closed", false, h.w.now
	pr.task.closed = true
	h.webhookPR(pr, "closed")
}

// rebaseByAgent is an agent rebasing its clone onto the newest main it can
// see and keeping both sides of every conflict.
func (h *Hub) rebaseByAgent(dir string) {
	onto := ""
	for _, ref := range []string{"refs/remotes/origin/" + mainBranch, "refs/heads/" + mainBranch} {
		if _, err := h.git(dir, "agent", "rev-parse", "--verify", "-q", ref); err == nil {
			onto = ref
			break
		}
	}
	if onto == "" {
		h.w.logf("the clone has no copy of main to rebase onto")
		return
	}
	h.commitAll(dir, "agent", "Keep loose work")
	h.keepingBoth(dir, func() {
		if _, err := h.git(dir, "agent", "rebase", "-q", onto); err != nil {
			h.w.logf("the agent's rebase failed: %v", err)
			h.git(dir, "agent", "rebase", "--abort") //nolint:errcheck // nothing to abort is fine
		}
	})
}

// mergeKeepingBoth is an agent merging other people's commits on its own
// branch into its clone.
func (h *Hub) mergeKeepingBoth(dir, other string) {
	h.keepingBoth(dir, func() {
		if _, err := h.git(dir, "agent", "merge", "-q", "--no-edit", other); err != nil {
			h.w.logf("the agent's merge failed: %v", err)
			h.git(dir, "agent", "merge", "--abort") //nolint:errcheck // nothing to abort is fine
		}
	})
}

// keepingBoth runs a git command that settles every conflict in a clone by
// keeping both sides, as somebody who reads them would for lines like these.
func (h *Hub) keepingBoth(dir string, fn func()) {
	common := h.must(dir, "agent", "rev-parse", "--path-format=absolute", "--git-common-dir")
	attributes := filepath.Join(common, "info", "attributes")
	if err := os.MkdirAll(filepath.Dir(attributes), 0o755); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	if err := os.WriteFile(attributes, []byte("* merge=union\n"), 0o644); err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	defer os.Remove(attributes)
	fn()
}

// Who makes a pull request a draft, or ready.
const (
	theRun  = "the run"
	aPerson = "a person"
)

// setDraft makes a pull request a draft, or ready. A draft is not armed any
// more, also once it is ready again, and it stays in the queue.
func (h *Hub) setDraft(pr *PullRequest, draft bool, who string) {
	if pr.state != "open" || pr.draft == draft {
		return
	}
	if pr.turned = (runner.Turned{Draft: draft, At: h.w.now, By: who, Us: who == theRun}); h.oneLogin && who != otherTool {
		pr.turned.By, pr.turned.Us, pr.turned.Shared = theOwner, true, true
	}
	h.list(pr)
	action, now := "ready_for_review", "ready"
	if pr.draft, pr.updated = draft, h.w.now; draft {
		pr.armed, pr.raced, action, now = false, false, "converted_to_draft", "a draft"
		h.tellArmed(pr)
	}
	if who != theRun {
		if pr.notYet, pr.shown = (time.Time{}), false; draft {
			pr.notYet = h.w.now
		}
	}
	h.w.logf("%s makes pull request %d %s", who, pr.number, now)
	if who == theRun {
		h.handsOff(pr, "the run makes it "+now)
	}
	h.webhookPR(pr, action)
	if who == theRun && !draft && pr.task != nil {
		h.w.emit(pr.task, madeReady)
	}
}

// listed is what GitHub's list of events says of a pull request from a moment on:
// whether the queue has it, and who made it a draft or ready last. That it was
// opened as a draft is no event.
type listed struct {
	at               time.Time
	queued, dequeued bool
	dequeues         int
	turned           runner.Turned
}

// list adds to the events of a pull request what it is now.
func (h *Hub) list(pr *PullRequest) {
	pr.events = append(pr.events, listed{h.w.now, slices.Contains(h.queue, pr), pr.dequeued != "", pr.dequeues, pr.turned})
}

// listed is what the events say now, which may be late. The draft itself, the
// commit and the last change are no events, and never are.
func (h *Hub) listed(pr *PullRequest) (out listed) {
	for _, e := range pr.events {
		if e.at.Add(h.late).After(h.w.now) {
			break
		}
		out = e
	}
	return out
}

// showed notes that the runner has been shown a draft of a person as one: the list
// of events says so, or whose pull request it is.
func (h *Hub) showed(pr *PullRequest) {
	if pr.theirs() && (pr.opener != "" || !h.listed(pr).turned.At.Before(pr.notYet)) {
		pr.shown = true
	}
}

// theirs is whether the run has to leave it alone: a person has opened it, or has
// made it a draft and nobody has made it ready since. That holds whatever people
// say on it and whatever tasks they name.
func (pr *PullRequest) theirs() bool {
	return pr != nil && (pr.opener != "" || !pr.notYet.IsZero())
}

// handsOff judges what the run does with a pull request that may be a person's,
// when the runner has been shown that or has had the time to look.
func (h *Hub) handsOff(pr *PullRequest, what string) {
	if pr == nil || pr.task == nil || !pr.theirs() {
		return
	}
	since, did := pr.notYet.Add(h.late), "made pull request %d a draft"
	if pr.opener != "" {
		since, did = pr.opened, "opened pull request %d"
	}
	if pr.shown || h.w.couldSee(since) {
		h.w.breach(Overruled, pr.task.ID, "a person has "+did+", and %s", pr.number, what)
	}
}

// mergeable is whether something could merge a pull request of the run without
// asking the run again.
func (h *Hub) mergeable(pr *PullRequest) bool {
	return pr.state == "open" && (!pr.draft || pr.armed || slices.Contains(h.queue, pr))
}

// arm is `gh pr merge --auto --squash`: into the queue as soon as the checks
// have passed.
func (h *Hub) arm(pr *PullRequest) {
	if pr.state != "open" || pr.draft {
		return
	}
	pr.armed = true
	h.tellArmed(pr)
	if pr.green() {
		h.enqueue(pr) //nolint:errcheck // GitHub drops the arming and says so on the page
	}
}

// work is what a commit holds of a task's change.
func (h *Hub) work(sha string, t *taskTruth) workFound {
	key := sha + t.ID
	if f, ok := h.works[key]; ok {
		return f
	}
	out, _ := h.git(h.bare, "github", "grep", "-hF", "// task "+t.key()+" ", sha)
	f := parseWork(out, t.key())
	h.works[key] = f
	return f
}

var workLine = regexp.MustCompile(`^// task .* by (agent \d+|a person)$`)

// savedLines is every line of work on any branch, main included.
func (h *Hub) savedLines() map[string]bool { return h.linesOf(h.bare, "refs/heads") }

// linesOf is every line of work under some refs of a bare repository.
func (h *Hub) linesOf(repo, under string) map[string]bool {
	refs, err := h.git(repo, "github", "for-each-ref", "--format=%(objectname)", under)
	if err != nil || refs == "" {
		return nil
	}
	shas := strings.Fields(refs)
	slices.Sort(shas)
	args := append([]string{"grep", "-hE", "^// task .* by (agent [0-9]+|a person)$"}, slices.Compact(shas)...)
	out, _ := h.git(repo, "github", args...) // finding nothing is an error to git grep
	return linesIn(out)
}

func linesIn(text string) map[string]bool {
	found := map[string]bool{}
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); workLine.MatchString(line) {
			found[line] = true
		}
	}
	return found
}

// reachable makes the remote answer, or not.
func (h *Hub) reachable(yes bool) {
	if yes {
		os.Symlink(h.bare, h.remote) //nolint:errcheck // it may be there already
		return
	}
	os.Remove(h.remote) //nolint:errcheck // it may be gone already
}
