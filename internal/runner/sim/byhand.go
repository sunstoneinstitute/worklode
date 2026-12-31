package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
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
		if pr.state != "open" || pr.task == nil || !w.hub.needsLook(pr) || !pr.green() || w.hub.conflicts(pr.head) {
			continue
		}
		how := choices[i%len(choices)]
		i++
		w.logf("a person looks at pull request %d of %s and %s", pr.number, pr.task.ID, how)
		switch how {
		case handCloses:
			w.hub.closePR(pr)
		case handAside:
			w.hub.setDraft(pr, false, aPerson)
			w.hub.mergeAside(pr)
		case handMerges, handPutsBack:
			w.hub.approve(pr)
			w.hub.setDraft(pr, false, aPerson)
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

// needsLook is whether a pull request changes anything that a person has to
// look at. A repair may do that where the task itself does not.
func (h *Hub) needsLook(pr *PullRequest) bool {
	return h.heldPart(h.must(h.bare, "github", "merge-base", mainBranch, pr.head), pr.head) != ""
}

// mergeAside merges a pull request into a branch that is not the default one.
func (h *Hub) mergeAside(pr *PullRequest) {
	h.must(h.bare, "github", "update-ref", "refs/heads/"+otherBase, pr.head)
	h.heads[otherBase] = pr.head
	pr.state, pr.mergeSHA, pr.updated, pr.armed = "merged", pr.head, h.w.now, false
	pr.base = otherBase
}

// putBack takes the newest commit off main again, if it is this change.
func (h *Hub) putBack(pr *PullRequest) {
	if pr.state != "merged" || h.heads[mainBranch] != pr.mergeSHA {
		h.w.logf("pull request %d is not the newest on main, and stays there", pr.number)
		return
	}
	was := h.must(h.bare, "github", "rev-parse", pr.mergeSHA+"^")
	kept := fmt.Sprintf("put-back-%d", pr.number) // that person has a copy
	h.must(h.bare, "github", "update-ref", "refs/heads/"+kept, pr.mergeSHA)
	h.heads[kept] = pr.mergeSHA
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

// waiting are the finished changes that only their turn holds back. The report
// of the first night promises that the next run merges them. A change that the
// first run had no time left for is a person's to merge, and is only logged.
func (n *night) waiting(first Report) (out []finished) {
	for _, t := range n.w.order {
		open := slices.ContainsFunc(n.w.hub.prs, func(pr *PullRequest) bool {
			return pr.task == t && pr.state == "open" && !pr.held() && !n.w.hub.needsLook(pr)
		})
		if len(t.merges) == 0 && open && n.w.hub.readyFor(t) && len(n.w.sc.mergesAfter(t.Task)) > 0 {
			// Without webhooks nobody tells the server what merged in another
			// repository, and the runner does not look there.
			if why := first.Reasons[t.ID]; why != string(model.ParkWaits) {
				n.w.logf("%s is finished and was left to a person for another reason: %s", t.ID, why)
				continue
			}
			unheard := n.b.deaf && slices.ContainsFunc(n.w.sc.mergesAfter(t.Task), func(id string) bool { return n.w.tasks[id].Elsewhere != nil })
			out = append(out, finished{t, len(t.waitsFor()) == 0 && !unheard})
		}
	}
	return out
}

// judgeWaiting looks at what the second night made of them. A run that was
// given other tasks leaves them alone. The server has to know of every merge by
// then, and has to have written it down once.
func (n *night) judgeWaiting(all []finished, named []string, agents int) error {
	ctx := context.Background()
	for _, t := range n.w.order {
		if len(t.merges) != 1 || t.merges[0].approved == "" || !n.w.hub.onMain(t.merges[0].mergeSHA) {
			continue
		}
		got, _, err := n.b.admin.GetTask(ctx, t.ref)
		if err != nil {
			return err
		}
		n.w.logf("%s, which a person merged, is %s on the server", t.ID, got.State)
		if slices.Contains(model.OpenTaskStates, got.State) {
			n.w.breach(Overruled, t.ID, "a person merged it, and the server still calls it %s after a night", got.State)
		}
	}
	list, _, err := n.b.admin.ListEvents(ctx, model.EventListParams{Type: "run.merged_by_hand"})
	if err != nil {
		return err
	}
	times := map[string]int{}
	for _, e := range list.Events {
		var p struct {
			Task string `json:"task"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return err
		}
		if times[p.Task]++; times[p.Task] == 2 {
			n.w.breach(Overruled, n.w.byRef[p.Task].ID, "one merge by hand is written down twice")
		}
	}
	n.w.logf("merges by hand that the server heard of from the runner: %d", len(times))
	for _, f := range all {
		given := slices.Contains(named, f.t.ref) // a person who names it wants work on it
		if len(named) > 0 && !given {
			f.free = false
		}
		worked := slices.ContainsFunc(n.w.agents[agents:], func(a *Agent) bool { return a.task == f.t })
		n.w.logf("%s was finished; free: %v, merged: %v, an agent worked on it again: %v", f.t.ID, f.free, len(f.t.merges) > 0, worked)
		switch {
		case f.free && len(f.t.merges) == 0:
			n.w.breach(Overruled, f.t.ID, "it was finished and nothing held it, and the next run did not merge it")
		case !f.free && worked && !given:
			n.w.breach(Overruled, f.t.ID, "it was finished and still had to wait, and an agent worked on it")
		}
	}
	return nil
}

// breakMerged breaks the first heartbeats that name a merge by hand. By the
// number of tasks, the runner dies between its look at GitHub and that beat,
// the answer to the beat is lost, or nothing happens.
func (b *backend) breakMerged(tasks int) {
	b.onMerged = []string{"", "dies", "lost"}[tasks%3]
}

// namesMerged is whether a request is a heartbeat that names one.
func namesMerged(path string, body []byte) bool {
	return strings.HasSuffix(path, "/runner") && bytes.Contains(body, []byte(`"merged":[`))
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
