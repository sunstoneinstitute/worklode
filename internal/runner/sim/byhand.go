package sim

import (
	"fmt"
	"slices"
)

// Between two nights a person merges by hand what a run left for a review
// (DayReviews). What was finished and waited for that merge is then for the
// next run: unasked, and without an agent. A server without webhooks hears of
// such a merge only from the runner.

// handling is what a person does with a change that others wait for.
type handling string

const (
	handMerges handling = "merges it"
	handCloses handling = "closes it"
	// The next two are played only without webhooks: what GitHub would say
	// about them is not in the simulator's hub.
	handAside    handling = "merges it into another branch"
	handPutsBack handling = "merges it, and somebody puts main back"
)

// finished is a change that waited for its turn when the second night began.
type finished struct {
	t    *taskTruth
	free bool // nothing holds it any more
}

// reviewAll has a person go through the pull requests that need a review. It
// returns what is to be done in the evening, when all merges are through.
func (n *night) reviewAll(deaf bool) (evening func()) {
	w := n.w
	choices := []handling{handMerges, handMerges, handMerges, handCloses}
	if deaf {
		choices = append(choices, handAside, handPutsBack)
	}
	i := 0
	for _, c := range []byte(w.sc.ID) {
		i += int(c)
	}
	var back []*PullRequest
	for _, pr := range slices.Clone(w.hub.prs) {
		if pr.state != "open" || pr.task == nil || needsReview(pr.task.Touches) == "" || !pr.green() || w.hub.conflicts(pr.head) {
			continue
		}
		how := choices[i%len(choices)]
		i++
		w.logf("a person looks at pull request %d of %s and %s", pr.number, pr.task.ID, how)
		switch how {
		case handCloses:
			w.hub.closePR(pr)
		case handAside:
			w.hub.mergeAside(pr)
		case handMerges, handPutsBack:
			w.hub.approve(pr)
			if err := w.hub.enqueue(pr); err != nil {
				w.logf("a person cannot merge pull request %d: %v", pr.number, err)
			} else if how == handPutsBack {
				back = append(back, pr)
			}
		}
	}
	return func() {
		for _, pr := range slices.Backward(back) {
			w.hub.putBack(pr)
		}
	}
}

// mergeAside merges a pull request into a branch that is not the default one.
func (h *Hub) mergeAside(pr *PullRequest) {
	h.must(h.bare, "github", "update-ref", "refs/heads/"+otherBase, pr.head)
	h.heads[otherBase] = pr.head
	pr.state, pr.mergeSHA, pr.updated, pr.armed = "merged", pr.head, h.w.now, false
}

// putBack takes the newest commit off main again, if it is this change.
func (h *Hub) putBack(pr *PullRequest) {
	if pr.state != "merged" || h.heads[mainBranch] != pr.mergeSHA {
		h.w.logf("pull request %d is not the newest on main, and stays there", pr.number)
		return
	}
	was := h.must(h.bare, "github", "rev-parse", pr.mergeSHA+"^")
	h.must(h.bare, "github", "update-ref", "refs/heads/"+mainBranch, was)
	h.heads[mainBranch] = was
	h.main = h.main[:len(h.main)-1]
	pr.task.merges = pr.task.merges[:len(pr.task.merges)-1]
	h.w.logf("somebody puts main back to before pull request %d", pr.number)
}

// onMain is whether main has a commit now.
func (h *Hub) onMain(sha string) bool {
	if sha == "" {
		return false
	}
	_, err := h.git(h.bare, "github", "merge-base", "--is-ancestor", sha, "refs/heads/"+mainBranch)
	return err == nil
}

// waiting are the finished changes that only their turn holds back.
func (n *night) waiting() (out []finished) {
	for _, t := range n.w.order {
		open := slices.ContainsFunc(n.w.hub.prs, func(pr *PullRequest) bool { return pr.task == t && pr.state == "open" && !pr.held() })
		if len(t.merges) == 0 && open && n.w.hub.readyFor(t) && needsReview(t.Touches) == "" && len(n.w.sc.mergesAfter(t.Task)) > 0 {
			out = append(out, finished{t, len(t.waitsFor()) == 0})
		}
	}
	return out
}

// judgeWaiting looks at what the second night made of them.
func (n *night) judgeWaiting(all []finished, agents int) {
	for _, f := range all {
		worked := slices.ContainsFunc(n.w.agents[agents:], func(a *Agent) bool { return a.task == f.t })
		n.w.logf("%s was finished; free: %v, merged: %v, an agent worked on it again: %v", f.t.ID, f.free, len(f.t.merges) > 0, worked)
		switch {
		case f.free && len(f.t.merges) == 0:
			n.w.breach(Overruled, f.t.ID, "it was finished and nothing held it, and the next run did not merge it")
		case !f.free && worked:
			n.w.breach(Overruled, f.t.ID, "it was finished and still had to wait, and an agent worked on it")
		}
	}
}

// mergesAfter are the tasks a change must not merge before: those its own edges
// name, and those the edges of its parents name, at any level. An edge that
// points at a task this one is part of holds nothing.
func (s *Scenario) mergesAfter(t *Task) (out []string) {
	line := []*Task{t}
	for x := t; x.Parent != ""; {
		i := slices.IndexFunc(s.Tasks, func(p Task) bool { return p.ID == x.Parent })
		x = &s.Tasks[i]
		line = append(line, x)
	}
	for _, x := range line {
		for _, id := range x.DeployAfter {
			if !slices.Contains(out, id) && !slices.ContainsFunc(line, func(l *Task) bool { return l.ID == id }) {
				out = append(out, id)
			}
		}
	}
	return out
}

// checkParents looks at Task.Parent. A parent comes before its children, so
// there is no loop, and people do what is its own.
func (s *Scenario) checkParents() error {
	for i, t := range s.Tasks {
		if t.Parent == "" {
			continue
		}
		p := slices.IndexFunc(s.Tasks[:i], func(p Task) bool { return p.ID == t.Parent })
		if p < 0 || !s.Tasks[p].HumanOnly || t.Elsewhere != nil || s.Tasks[p].Elsewhere != nil {
			return unreadable("bad task", "%s: its parent %q has to be an earlier task that is for people only", t.ID, t.Parent)
		}
	}
	for _, t := range s.Tasks {
		if t.HumanOnly {
			continue // nothing of it merges tonight
		}
		for _, id := range s.mergesAfter(&t) {
			if slices.ContainsFunc(s.Tasks, func(c Task) bool { return c.Parent == id }) {
				return unreadable("bad task", "%s", fmt.Sprintf("%s deploys after %s, which has children: that is not played", t.ID, id))
			}
		}
	}
	return nil
}
