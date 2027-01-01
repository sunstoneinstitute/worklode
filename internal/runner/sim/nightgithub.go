package sim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// githubPort is the world's GitHub as one runner process reaches it. It stands
// where the runner's REST client stands, so that client is not played.
type githubPort struct {
	h    *Hub
	proc *process
}

var (
	_ runner.GitHub  = githubPort{}
	_ runner.Reviews = githubPort{}
)

// ask starts a call: nil when it goes through.
func (g githubPort) ask() error {
	g.proc.check()
	if g.h.w.down("github") {
		return errNetwork
	}
	return nil
}

// told ends a write: the process may have died on its effect, or the answer
// may get lost.
func (g githubPort) told(err error) error {
	g.proc.acted = true
	g.proc.check()
	if g.h.w.losesReply("github") {
		return errNoReply
	}
	return err
}

func no(what, format string, args ...any) error {
	return &runner.RefusedError{What: what, Err: fmt.Errorf(format, args...)}
}

func (g githubPort) PullRequest(_ context.Context, branch string, number int64) (*run.PullRequest, error) {
	if err := g.ask(); err != nil {
		return nil, err
	}
	pr := g.h.find(branch, number)
	if pr == nil {
		return nil, nil //nolint:nilnil // the interface says so: no pull request is no error
	}
	return g.h.show(pr), nil
}

// show is a pull request as the runner's GitHub client describes one.
func (h *Hub) show(pr *PullRequest) *run.PullRequest {
	h.showed(pr)
	if pr.state == "open" && pr.opener != "" { // the client asks no more about it
		return &run.PullRequest{Number: pr.number, HeadSHA: pr.head, OpenedBy: pr.opener, Open: true, Draft: pr.draft, OtherBase: pr.base, UpdatedAt: pr.updated, Conflicting: h.conflicts(pr.head)}
	}
	events := h.listed(pr)
	out := &run.PullRequest{
		Number: pr.number, HeadSHA: pr.head, Open: pr.state == "open", Draft: pr.draft, Merged: pr.state == "merged", MergeSHA: pr.mergeSHA, Queue: true, OtherBase: pr.base,
		Queued: events.queued, Dequeued: events.dequeued, Dequeues: events.dequeues, UpdatedAt: pr.updated,
		ReviewOpen: pr.held() && !h.mute,
	}
	if out.Open {
		out.Conflicting = h.conflicts(pr.head)
		out.Behind = h.must(h.bare, "github", "merge-base", pr.head, h.heads[mainBranch]) != h.heads[mainBranch]
	}
	out.ChecksDone = true
	add := func(s *suite, fromQueue bool) {
		for _, j := range s.jobs {
			c := run.Check{
				Name: j.name, JobID: j.id, RunID: s.id, Attempt: j.attempt, Conclusion: j.conclusion,
				FromQueue: fromQueue, PassedBefore: j.passed && j.conclusion != "success", FinishedAt: j.finished,
			}
			if j.conclusion != "" && j.conclusion != "success" {
				c.Log = j.log
			}
			if j.conclusion == "" && !fromQueue {
				out.ChecksDone = false
			}
			out.Checks = append(out.Checks, c)
		}
	}
	if pr.checks != nil {
		add(pr.checks, false)
	}
	if pr.inQueue != nil && events.dequeued && out.Open {
		add(pr.inQueue, true)
	}
	h.w.gate.show(pr, out)
	return out
}

// Yes says what the people of this night have said for a merge.
func (g githubPort) Yes(_ context.Context, branch string, number int64) (out runner.Yes, err error) {
	if err := g.ask(); err != nil {
		return out, err
	}
	pr := g.h.find(branch, number)
	if pr == nil {
		return out, nil
	}
	if g.h.breaksAt(thenLook) {
		return out, errNoReply
	}
	g.proc.check()
	g.h.spring(pr.task, duringAsk)
	g.h.showed(pr)
	out = runner.Yes{Number: pr.number, HeadSHA: pr.head, OpenedAt: pr.opened, Open: pr.state == "open", Merged: pr.state == "merged", Draft: pr.draft}
	if !out.Open {
		return out, nil
	}
	if out.OpenedBy = pr.opener; out.OpenedBy != "" { // the client asks no more about it
		return out, nil
	}
	if out.Queued = g.h.listed(pr).queued; pr.armed && pr.byPerson {
		out.Armed = "a person"
	}
	if pr.approved == pr.head {
		out.Approved = "a person"
	}
	for by, s := range pr.lastWords() {
		if mayWrite[by] && s.state == saidApproved && !s.at.Before(pr.pushedAt) {
			out.Approved = by
		}
	}
	if g.h.allDrafts {
		out.Draft, out.Queued, out.Armed = true, false, ""
	}
	return out, nil
}

// SetDraft makes a pull request a draft, or ready.
func (g githubPort) SetDraft(_ context.Context, number int64, draft bool) error {
	if err := g.ask(); err != nil {
		return err
	}
	pr := g.h.byNumber(number)
	if pr == nil || pr.state != "open" {
		return fmt.Errorf("pull request %d is not open", number)
	}
	if !draft || !g.h.allDrafts {
		g.h.setDraft(pr, draft, theRun)
	}
	return g.told(nil)
}

// Turned says who made a pull request a draft, or ready, the last time.
func (g githubPort) Turned(_ context.Context, number int64) (out runner.Turned, err error) {
	if err := g.ask(); err != nil {
		return out, err
	}
	if pr := g.h.byNumber(number); pr != nil {
		out = g.h.listed(pr).turned
	}
	if g.h.allDrafts {
		out = runner.Turned{Draft: true, At: g.h.w.now, By: theRun, Us: true}
	}
	return out, nil
}

func (g githubPort) OpenPullRequest(_ context.Context, branch, title, body string, own runner.Own) (*run.PullRequest, error) {
	if err := g.ask(); err != nil {
		return nil, err
	}
	if pr := g.h.find(branch, own.Number); pr != nil && pr.stale {
		pr.stale = false
		out := g.h.show(pr)
		out.Open, out.Merged, out.MergeSHA = true, false, ""
		return out, nil
	}
	if pr := g.h.find(branch, own.Number); pr != nil && pr.state != "open" && own.Is(pr.number, pr.head, pr.opened) {
		return g.h.show(pr), nil
	}
	switch pr := g.h.opened(branch); {
	case pr == nil:
	case pr.state != "open":
		g.h.handsOff(pr, "the run opens a second one")
	default: // the client changes nothing about it
		return g.h.show(pr), nil
	}
	if g.h.opensFirst(branch) {
		return nil, errNoReply
	}
	pr, err := g.h.openPR(branch, title, body, true)
	if err != nil {
		return nil, no("open a pull request", "%w", err)
	}
	if g.h.breaksAt(thenOpen) {
		return nil, errNoReply
	}
	if err := g.told(nil); err != nil {
		return nil, err
	}
	return g.h.show(pr), nil
}

func (g githubPort) RerunFailed(_ context.Context, id int64) error {
	if err := g.ask(); err != nil {
		return err
	}
	if err := g.h.rerunFailed(id); err != nil {
		return no("repeat the failed jobs", "%w", err)
	}
	return g.told(nil)
}

func (g githubPort) Merge(_ context.Context, number int64, head string, until time.Time) error {
	if err := g.ask(); err != nil {
		return err
	}
	pr := g.h.byNumber(number)
	if pr != nil && pr.task != nil {
		g.h.spring(pr.task, duringOrder)
	}
	switch {
	case pr == nil:
		return no("merge", "no pull request %d", number)
	case pr.base != "":
		return no(fmt.Sprintf("merge pull request #%d", number), "it goes to %s, which is not the default branch", pr.base)
	case pr.state == "merged":
		return nil
	case pr.head != head:
		return runner.ErrHeadMoved
	case !until.IsZero() && !g.h.w.now.Before(until):
		return runner.ErrTooLate
	}
	by := pr.orderedBy
	pr.orderedBy = theRun
	if err := g.h.enqueue(pr); err != nil {
		pr.orderedBy = by
		return no("merge", "%w", err)
	}
	g.h.handsOff(pr, "the run merges it")
	return g.told(nil)
}

func (g githubPort) Unqueue(_ context.Context, number int64) error {
	if err := g.ask(); err != nil {
		return err
	}
	if pr := g.h.byNumber(number); pr != nil && slices.Contains(g.h.queue, pr) {
		g.h.takeOut(pr)
	}
	return g.told(nil)
}

func (g githubPort) Deploy(_ context.Context, sha string) (runner.Deploy, error) {
	if err := g.ask(); err != nil {
		return runner.Deploy{}, err
	}
	state, err := g.h.deployOf(sha)
	if err != nil {
		return runner.Deploy{}, no("read the deploy", "%w", err)
	}
	at := slices.IndexFunc(g.h.main, func(l landing) bool { return l.sha == sha })
	own, newest := g.h.main[at], g.h.main[len(g.h.main)-1]
	out := runner.Deploy{State: state, Newer: newest.sha != sha}
	if state != run.DeployConfirmed {
		out.State = newest.deploy
	}
	if own.deploy == run.DeployFailed {
		out.Run = &run.Check{
			Name: "deploy", JobID: own.run, RunID: own.run, Attempt: own.try, Conclusion: "failure", Log: own.log, FinishedAt: own.finished,
		}
	}
	return out, nil
}

func (g githubPort) Landed(_ context.Context, number int64) (at time.Time, files []run.DiffFile, err error) {
	if err := g.ask(); err != nil {
		return at, nil, err
	}
	pr := g.h.byNumber(number)
	if pr == nil {
		return at, nil, no("read what it changed", "no pull request %d", number)
	}
	for l := range strings.Lines(g.h.must(g.h.bare, "github", "diff", "--name-only", "--no-renames", pr.mergeSHA+"^", pr.mergeSHA)) {
		files = append(files, run.DiffFile{Path: strings.TrimSpace(l), Status: "M"})
	}
	return pr.updated, files, nil
}

func (g githubPort) DefaultBranchHead(context.Context) (string, error) {
	if err := g.ask(); err != nil {
		return "", err
	}
	return g.h.heads[mainBranch], nil
}

// repoPort is the runner's real Repo on real git, with the world told of every
// push. GitHub is a directory, which is gone while the network is.
type repoPort struct {
	runner.Repo
	h    *Hub
	proc *process
}

// Whereabouts passes on where the work of a branch is.
func (p repoPort) Whereabouts(branch string) string {
	if w, ok := p.Repo.(runner.Whereabouts); ok {
		return w.Whereabouts(branch)
	}
	return branch
}

// SetTrailers passes on what the runner wants under every commit.
func (p repoPort) SetTrailers(branch string, lines []string) {
	if t, ok := p.Repo.(runner.Trailers); ok {
		t.SetTrailers(branch, lines)
	}
}

// SetCopy passes on which copy the server names.
func (p repoPort) SetCopy(branch, name, pushed string) {
	if c, ok := p.Repo.(runner.Copies); ok {
		c.SetCopy(branch, name, pushed)
	}
}

func (p repoPort) Prepare(ctx context.Context, dir, branch string) error {
	p.proc.check()
	return p.Repo.Prepare(ctx, dir, branch)
}

func (p repoPort) Save(ctx context.Context, branch, bundle string) (runner.Saved, error) {
	p.proc.check()
	return p.Repo.Save(ctx, branch, bundle)
}

func (p repoPort) Rebase(ctx context.Context, branch string) (string, error) {
	p.proc.check()
	p.proc.acted = true
	return p.Repo.Rebase(ctx, branch)
}

func (p repoPort) Diff(ctx context.Context, branch string) (run.Diff, error) {
	p.proc.check()
	return p.Repo.Diff(ctx, branch)
}

func (p repoPort) Push(ctx context.Context, branch string) (string, error) {
	p.proc.check()
	pr := p.h.pr(branch)
	if pr == nil || pr.task == nil {
		return p.push(ctx, branch, p.Repo.Push)
	}
	was, open, theirs := pr.head, p.h.mergeable(pr), pr.theirs()
	p.h.spring(pr.task, duringPush)
	out, err := p.push(ctx, branch, p.Repo.Push)
	if pr.head != was {
		if open {
			p.h.w.breach(PushedOpen, pr.task.ID, "the run pushes to pull request %d, which is no draft or in the merge queue", pr.number)
		}
		if theirs {
			p.h.handsOff(pr, "the run pushes to it")
		}
		p.h.spring(pr.task, duringOpen)
	}
	if p.h.breaksAt(thenPush) && err == nil {
		err = errNoReply
	}
	p.proc.check()
	return out, err
}

func (p repoPort) PushSaved(ctx context.Context, branch string) (string, error) {
	return p.push(ctx, branch, p.Repo.PushSaved)
}

func (p repoPort) DropSaved(ctx context.Context, branch string) error {
	p.proc.check()
	p.proc.acted = true
	return p.Repo.DropSaved(ctx, branch)
}

// Begin passes on that a new attempt at a task starts.
func (p repoPort) Begin(ctx context.Context, branch string) error {
	p.proc.check()
	if b, ok := p.Repo.(runner.Beginner); ok {
		return b.Begin(ctx, branch)
	}
	return nil
}

// TakeUp passes on that a finished change is taken up again.
func (p repoPort) TakeUp(ctx context.Context, branch, sha string) error {
	p.proc.check()
	if t, ok := p.Repo.(runner.TakerUp); ok {
		return t.TakeUp(ctx, branch, sha)
	}
	return nil
}

// Same passes on the question whether a change is still the same.
func (p repoPort) Same(ctx context.Context, branch, was, now string) (bool, error) {
	p.proc.check()
	return p.Repo.Same(ctx, branch, was, now)
}

// SavedCopies passes on the question.
func (p repoPort) SavedCopies(ctx context.Context) ([]string, error) {
	p.proc.check()
	if l, ok := p.Repo.(runner.LandedCopies); ok {
		return l.SavedCopies(ctx)
	}
	return nil, nil
}

// DropLanded passes on that copies go once their task has landed.
func (p repoPort) DropLanded(ctx context.Context, branch, head, merge string) (runner.Dropped, error) {
	p.proc.check()
	if l, ok := p.Repo.(runner.LandedCopies); ok {
		p.proc.acted = true
		return l.DropLanded(ctx, branch, head, merge)
	}
	return runner.Dropped{}, nil
}

// push pushes, and loses the answer when a lost reply is due: the hook ends
// GitHub's side of the connection once the branch has moved.
func (p repoPort) push(ctx context.Context, branch string, do func(context.Context, string) (string, error)) (string, error) {
	p.proc.check()
	p.proc.acted = true
	lost := !p.h.w.down("github") && p.h.w.losesReply("github")
	hook := filepath.Join(p.h.bare, "hooks", "post-receive")
	if lost {
		if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(hook, []byte("#!/bin/sh\nkill -9 $PPID\n"), 0o755); err != nil {
			return "", err
		}
	}
	out, err := do(ctx, branch)
	if lost {
		if rerr := os.Remove(hook); rerr != nil {
			return "", errors.Join(err, rerr)
		}
	}
	p.h.pushed(false)
	p.proc.check()
	return out, err
}
