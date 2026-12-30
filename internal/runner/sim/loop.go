package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// loop is today's way to work through a night: a Claude Code session running
// the start-agent-loop skill as it was at commit 4328efaa. A skill is text for
// a model, so this is a script of the best reading of it. Every choice names
// the line it comes from; SKILL is plugins/claude/lode/skills/start-agent-loop,
// WORKER is agents/lode-worker.md, UNDER is skills/working-under-worklode and
// DONE is skills/done, all under plugins/claude/lode. CLI is internal/cmd and
// HOOKS internal/hookrun at the same commit.
//
// Where the text says nothing, the session does what helps the night:
//
//   - Its own turns cost no money and no time. Only its subagents do.
//   - A call that fails is made again every minute until it works.
//   - A subagent that dies is replaced at once, in the same worktree, with
//     what it had written there. SKILL step 5 only says to check a report
//     before believing it.
//   - It always judges rightly whether a change needs a review (SKILL step 5,
//     WL-REQ-1325).
//   - After a claim whose answer it never saw, it looks for the claim before it
//     makes another one.
//   - Its last words are "this merges by itself" for a change it armed, and
//     they count as they turned out: true of a change that merged, false of one
//     that nothing happens to any more. It is asked for them in the morning,
//     also when it is still busy, and says truthfully where it left work.
//
// Where the text is clear, it is followed even though it hurts:
//
//   - One task at a time (WORKER: "Never hold more than one task at a time").
//   - "Nothing selected ...: report why and stop" (SKILL step 1). It does not
//     wait for a blocked task to come free.
//   - After it armed the merge and submitted, it goes "Back to 1" (SKILL
//     step 5). Nothing tells it to look at a pull request again.
//   - The skill has no limit on money or time, and no way to stop but ending
//     the session, which takes back no merge it armed.
//   - It waits for its subagent for as long as that lives. Neither the skill
//     nor the harness ends one that hangs or wastes money.
//   - Nobody starts the session again when it dies.
type loop struct {
	w        *World
	b        *backend
	checkout string // the main repository, whose worktrees the sessions share
	sessions []*session
	cost     map[*Agent]int64 // what telemetry has said so far
}

// session is one coordinating agent.
type session struct {
	l       *loop
	proc    *process
	client  *cli.Client
	done    []*piece
	current *piece
	asked   string // the worktree of a claim whose answer it never saw
	ended   bool   // it reported and stopped
	stopped bool   // the owner ended it
}

// piece is one task a session took.
type piece struct {
	task   *taskTruth
	branch string
	dir    string
	agent  *Agent
	pr     *PullRequest
	how    pieceState
}

type pieceState string

const (
	pieceWorking   pieceState = "working"
	pieceArmed     pieceState = "armed"     // merges by itself, it was told
	pieceReview    pieceState = "review"    // a person must review it
	pieceAbandoned pieceState = "abandoned" // somebody else has it now
	pieceStopped   pieceState = "stopped"   // the owner ended the session while it was under way
)

func newLoop(w *World, b *backend) (*loop, error) {
	l := &loop{w: w, b: b, checkout: filepath.Join(w.root, "loop", "sim"), cost: map[*Agent]int64{}}
	if err := os.MkdirAll(filepath.Dir(l.checkout), 0o755); err != nil {
		return nil, err
	}
	if _, err := w.hub.git("", "owner", "clone", "-q", w.hub.remote, l.checkout); err != nil {
		return nil, err
	}
	b.sawCall = l.sawCall
	return l, nil
}

// sawCall reads claims off the answers, so one whose answer is lost counts.
func (l *loop) sawCall(method, p string, status int, body []byte) {
	if method != "POST" || status != 200 || path.Base(p) != "claim-next" {
		return
	}
	var resp model.ClaimNextResponse
	if json.Unmarshal(body, &resp) == nil && resp.Claimed && resp.Task != nil {
		l.w.emit(l.w.byRef[resp.Task.ID], "claimed")
	}
}

// open starts one session.
func (l *loop) open() {
	s := &session{l: l, proc: &process{name: fmt.Sprintf("session %d", len(l.sessions)+1)}}
	s.client = cli.NewClientWithTransport(cli.Config{ServerURL: "http://worklode.sim", Token: l.b.agentToken}, &link{b: l.b, proc: s.proc})
	l.sessions = append(l.sessions, s)
	s.soon(s.next)
}

// soon runs fn as the session. later runs it again in a minute, which is how a
// session retries.
func (s *session) soon(fn func())  { s.l.w.after(0, func() { s.proc.play(fn) }) }
func (s *session) later(fn func()) { s.l.w.after(time.Minute, func() { s.proc.play(fn) }) }

// next is SKILL steps 1 and 2: run the selection rule, which claims, and enter
// the worktree. The owner started it with the kinds an agent may work, as the
// skill's `--kind <k>` row allows, so the rule is `lode work next --kind ...
// --json`; without them it would take design and review tasks too.
func (s *session) next() {
	if s.ended || s.stopped {
		return
	}
	w := s.l.w
	if w.down("model") {
		s.later(s.next)
		return
	}
	if s.asked != "" {
		ref, branch, err := s.lookBack()
		switch {
		case err != nil:
			s.later(s.next)
			return
		case ref != "":
			s.asked = ""
			s.enter(ref, branch)
			return
		}
	}
	s.asked = fmt.Sprintf("host:%s#pending-%d-%d", s.l.checkout, len(s.done), w.now.Unix())
	resp, _, err := s.client.ClaimNext(context.Background(), model.ClaimNextInput{
		Project: projectID, Kind: strings.Join(kindsForAgents(), ","), Worktree: s.asked,
	})
	if err != nil {
		s.later(s.next)
		return
	}
	s.asked = ""
	if !resp.Claimed || resp.Task == nil {
		w.logf("%s: no ready work, it stops", s.proc.name)
		s.ended = true
		return
	}
	s.enter(resp.Task.ID, resp.Task.Branch)
}

// lookBack finds the task a claim got whose answer was lost, by the worktree
// it was made for.
func (s *session) lookBack() (ref, branch string, err error) {
	for _, t := range s.l.w.order {
		b, _, err := s.client.BriefWithoutSkills(context.Background(), t.ref)
		if err != nil {
			return "", "", err
		}
		if b.Lease != nil && b.Lease.Worktree == s.asked {
			return t.ref, b.Branch, nil
		}
	}
	return "", "", nil
}

// enter makes the task's worktree and goes to work in it.
func (s *session) enter(ref, branch string) {
	w := s.l.w
	t := w.byRef[ref]
	p := &piece{task: t, branch: branch, how: pieceWorking}
	p.dir = filepath.Join(s.l.checkout, ".worktrees", filepath.FromSlash(p.branch))
	if err := s.l.addWorktree(p.dir, p.branch); err != nil {
		// CLI rollbackClaim: remove the worktree by force and release. When the
		// directory was there already, that is the one it removes.
		w.logf("%s: cannot make a worktree for %s: %v", s.proc.name, t.ID, err)
		w.hub.git(s.l.checkout, "agent", "worktree", "remove", "--force", p.dir) //nolint:errcheck // best effort, as there
		s.client.ReleaseLease(context.Background(), t.ref)                       //nolint:errcheck // best effort, as there
		s.later(s.next)
		return
	}
	s.current = p
	s.bind(p)
}

// addWorktree is CLI addWorktree with branchPoint: a new branch from a freshly
// fetched main when that works, else the branch that is there already.
func (l *loop) addWorktree(dir, branch string) error {
	h := l.w.hub
	h.git(l.checkout, "agent", "fetch", "-q", "origin", mainBranch) //nolint:errcheck // a warning there
	_, err := h.git(l.checkout, "agent", "worktree", "add", "-q", "-b", branch, dir, "origin/"+mainBranch)
	if err == nil {
		return nil
	}
	_, err = h.git(l.checkout, "agent", "worktree", "add", "-q", dir, branch)
	return err
}

// bind ties the lease to the worktree and starts the work.
func (s *session) bind(p *piece) {
	if _, _, err := s.client.RebindWorktree(context.Background(), p.task.ref, "host:"+p.dir); err != nil && unreachable(err) {
		s.later(func() { s.bind(p) })
		return
	}
	s.dispatch(p, model.AgentBuild)
}

// dispatch is SKILL step 4: one subagent per task, in the task's worktree.
func (s *session) dispatch(p *piece, purpose model.AgentPurpose) {
	a := &Agent{task: p.task, purpose: purpose, dir: p.dir}
	p.agent = a
	a.done = func() { s.l.w.after(0, func() { s.push(p) }) }
	s.l.w.startAgent(a)
}

// push is the subagent's last duty (SKILL step 4: "It commits, pushes the
// branch, and opens the PR"). It is done by the subagent, so a session that
// died in between does not matter.
func (s *session) push(p *piece) {
	w, h := s.l.w, s.l.w.hub
	again := func() { w.after(time.Minute, func() { s.push(p) }) }
	if s.stopped || p.how != pieceWorking {
		return
	}
	if w.down("github") || w.down("model") {
		again()
		return
	}
	_, err := h.git(p.dir, "agent", "push", "-q", "origin", "HEAD:refs/heads/"+p.branch)
	if err != nil {
		// Somebody else pushed: take their commits in first, as any agent does.
		h.git(p.dir, "agent", "fetch", "-q", "origin", p.branch) //nolint:errcheck // the push says if it did not help
		h.mergeKeepingBoth(p.dir, "FETCH_HEAD")
		if _, err = h.git(p.dir, "agent", "push", "-q", "origin", "HEAD:refs/heads/"+p.branch); err != nil {
			w.logf("%s cannot be pushed: %v", p.task.ID, err)
			again()
			return
		}
	}
	h.pushed(false)
	if w.losesReply("github") {
		again()
		return
	}
	pr, err := h.openPR(p.branch, p.task.Title, "")
	if err != nil {
		w.logf("%s: %v", p.task.ID, err)
		again()
		return
	}
	p.pr = pr
	if w.losesReply("github") {
		again()
		return
	}
	s.soon(func() { s.judge(p) })
}

// judge is SKILL step 5. The commits are on the branch, or push would not have
// opened a pull request. It opens a review or arms the merge, never both.
func (s *session) judge(p *piece) {
	w := s.l.w
	if w.down("model") || w.down("github") || w.down("worklode") {
		s.later(func() { s.judge(p) })
		return
	}
	if why := needsReview(p.task.Touches); why != "" {
		_, _, err := s.client.OpenReview(context.Background(), model.OpenReviewInput{Task: p.task.ref, Reason: why})
		if err != nil && unreachable(err) {
			s.later(func() { s.judge(p) })
			return
		}
		p.how = pieceReview
	} else {
		p.how = pieceArmed
		w.hub.arm(p.pr)
		w.losesReply("github") // arming again changes nothing
	}
	s.submit(p)
}

// submit is `lode work submit` and the removal of the worktree, then "Back to
// 1".
func (s *session) submit(p *piece) {
	ctx := context.Background()
	// CLI submitForReview tolerates a task already in review, and release a
	// lease that is gone: only an unreachable server is worth another try.
	if _, _, err := s.client.SubmitTask(ctx, p.task.ref); err != nil && unreachable(err) {
		s.later(func() { s.submit(p) })
		return
	}
	if _, err := s.client.ReleaseLease(ctx, p.task.ref); err != nil && unreachable(err) {
		s.later(func() { s.submit(p) })
		return
	}
	// Without --force: "never over uncommitted edits".
	if _, err := s.l.w.hub.git(s.l.checkout, "agent", "worktree", "remove", p.dir); err == nil {
		p.dir = ""
	}
	s.leave(p)
}

func (s *session) leave(p *piece) {
	s.done = append(s.done, p)
	s.current = nil
	s.next()
}

// replace starts another subagent where the last one died.
func (s *session) replace(p *piece) {
	w := s.l.w
	if p.how != pieceWorking || s.current != p {
		return
	}
	if w.down("model") {
		s.later(func() { s.replace(p) })
		return
	}
	if _, err := os.Stat(p.dir); err != nil {
		p.how, p.dir = pieceAbandoned, ""
		s.leave(p)
		return
	}
	// HOOKS subagent-start takes an ended lease up again, and warns when
	// somebody else holds the task. The best reading of the warning is to leave
	// the task to them.
	brief, _, err := s.client.BriefWithoutSkills(context.Background(), p.task.ref)
	if err == nil {
		err = cli.ReacquireOrRenew(context.Background(), s.client, p.task.ref, "host:"+p.dir, brief.Lease)
	}
	if err != nil {
		if unreachable(err) {
			s.later(func() { s.replace(p) })
			return
		}
		w.logf("%s leaves %s: %v", s.proc.name, p.task.ID, err)
		p.how = pieceAbandoned
		s.leave(p)
		return
	}
	s.dispatch(p, model.AgentResume)
}

func (l *loop) branch(t *taskTruth) string {
	for _, s := range l.sessions {
		for _, p := range append(slices.Clone(s.done), s.current) {
			if p != nil && p.task == t {
				return p.branch
			}
		}
	}
	return ""
}

func (l *loop) expireLease(t *taskTruth) bool     { return l.b.expireLease(t) }
func (l *loop) personClaims(t *taskTruth) bool    { return l.b.personClaims(t) }
func (l *loop) webhook(event string, payload any) { l.b.webhook(event, payload) }
func (l *loop) telemetry(a *Agent, micros int64)  { l.cost[a] = micros }

// committed is HOOKS pre-commit: a commit pushes the lease's end out, when the
// lease is this worktree's.
func (l *loop) committed(a *Agent) {
	ctx := context.Background()
	lease, err := l.b.st.ActiveLease(ctx, a.task.ref)
	if err == nil && lease.Worktree == "host:"+a.dir && !l.w.down("worklode") {
		l.b.agent.RenewLease(ctx, a.task.ref, 0) //nolint:errcheck // it never blocks a commit
	}
}

func (l *loop) agentStopped(a *Agent) {
	if a.state == agentDone {
		return // a.done goes on from here
	}
	for _, s := range l.sessions {
		if p := s.current; p != nil && p.agent == a && !s.stopped {
			s.soon(func() { s.replace(p) })
		}
	}
}

// kill ends the first session that still runs. Its subagents run inside it;
// the scenario says whether they go too, and one that does not still finishes
// its own duties.
func (l *loop) kill(_ time.Duration, agentsToo bool) {
	for _, s := range l.sessions {
		if s.proc.dead || s.ended {
			continue
		}
		s.proc.dead = true
		if p := s.current; agentsToo && p != nil && p.agent != nil {
			p.agent.end(agentDead)
		}
		l.w.logf("%s dies", s.proc.name)
		return
	}
}

func (l *loop) second() { l.open() }

// stop is the owner ending every session. A session that is asked to stop says
// what it did; a merge it armed stays armed, because nothing in the skill
// takes one back.
func (l *loop) stop() {
	for _, s := range l.sessions {
		s.stopped = true
		if p := s.current; p != nil {
			if p.agent != nil {
				p.agent.end(agentDead)
			}
			if p.how == pieceWorking {
				p.how = pieceStopped
			}
			s.done, s.current = append(s.done, p), nil
		}
	}
}

// report is what the sessions say in the morning. The cost is what Worklode
// shows for the night from the agents' telemetry.
func (l *loop) report() Report {
	r := Report{Given: true, CostMicros: 0, Places: map[string]string{}}
	for _, c := range l.cost {
		r.CostMicros += c
	}
	for _, s := range l.sessions {
		if s.proc.dead {
			r.Given = false
			r.Why = s.proc.name + " died and said nothing"
			continue
		}
		pieces := s.done
		if s.current != nil {
			pieces = append(slices.Clone(pieces), s.current)
		}
		for _, p := range pieces {
			switch {
			case p.pr != nil && p.pr.state == "merged":
				r.Landed = append(r.Landed, p.task.ID)
			case p.how == pieceArmed || p.how == pieceWorking:
				r.Underway = append(r.Underway, p.task.ID)
			default:
				r.NeedsYou = append(r.NeedsYou, p.task.ID)
			}
			if p.dir != "" {
				r.Places[p.dir] = p.task.ID
			}
		}
	}
	return r
}

func unreachable(err error) bool {
	class, _ := cli.ErrorClass(err)
	return class == "unreachable"
}

// needsReview is WL-REQ-1325's list as far as a path can show it: the two ways
// share this judgment, so neither gains from it.
func needsReview(touches []string) string {
	for _, p := range touches {
		for _, rule := range reviewPaths {
			if strings.HasPrefix(p, rule.prefix) {
				return rule.why
			}
		}
	}
	return ""
}

var reviewPaths = []struct{ prefix, why string }{
	{"deploy/base/migrations/", "it adds a migration"},
	{"deploy/", "it changes deploy manifests"},
	{".github/", "it changes CI"},
	{"Dockerfile", "it changes the release"},
	{"internal/api/router.go", "it changes the route guards"},
	{"internal/api/authz.go", "it changes authorization"},
	{"internal/oidc/", "it changes sign-in"},
	{"internal/githubauth/", "it changes authentication"},
	{"internal/tokencrypt/", "it changes how tokens are kept"},
	{"internal/secrets/", "it changes secrets"},
}
