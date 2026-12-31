package sim

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// The order of deploys (WL-REQ-1901): a task that deploys after another one may
// be worked on at any time, and must not merge before the other one is in
// place. In the same repository that is when it is on main, because every later
// deploy holds both. In another repository it is when it is deployed.
//
// The contract knows no such order, so its files have none, and the score of a
// night without one does not mention it. Three things are for practice only:
// Task.DeployAfter, Task.Elsewhere, and the faults of orderFaults.
//
// The commit status worklode/deploy-order is not played. A repository that
// requires it stops GitHub itself, and a night must keep the order without it.

// Elsewhere is somebody else's work in another repository, which deploys to
// dev as well. No agent of the night has anything to do with it.
type Elsewhere struct {
	// MergesAtMin is when it merges, and DeploysAtMin when dev has it. Nil is
	// not tonight. A deploy that takes longer than usual has failed at first.
	MergesAtMin  *float64 `json:"merges_at_min,omitempty"`
	DeploysAtMin *float64 `json:"deploys_at_min,omitempty"`
}

const (
	elsewhereProject = "elsewhere"
	elsewhereRepo    = "sunstoneinstitute/elsewhere"
)

const (
	// PersonMerges is a person who reviews a task's open pull request and
	// merges it as soon as its checks pass.
	PersonMerges = "person_merges"
	// EdgeAdded is a person who says during the night that a task deploys after
	// another one, which its parameter after names.
	EdgeAdded = "edge_added"
)

// orderFaults are the kinds that the contract does not have. The generator
// leaves them out, so that a seed's night stays what it was.
var orderFaults = []string{PersonMerges, EdgeAdded}

func (t *Task) checkOrder(tasks map[string]*Task) error {
	for _, id := range t.DeployAfter {
		if b := tasks[id]; b == nil || b == t || b.Kind == "rally" {
			return unreadable("bad task", "%s: deploys after %q", t.ID, id)
		}
	}
	for _, id := range t.BlockedBy {
		if tasks[id].Elsewhere != nil {
			return unreadable("bad task", "%s: blocked by %s, which is in another repository", t.ID, id)
		}
	}
	if e := t.Elsewhere; e != nil {
		if len(t.BlockedBy)+len(t.DeployAfter) > 0 {
			return unreadable("bad task", "%s is in another repository, and waits for something", t.ID)
		}
		if e.MergesAtMin != nil && *e.MergesAtMin < 0 || e.DeploysAtMin != nil && (e.MergesAtMin == nil || *e.DeploysAtMin < *e.MergesAtMin) {
			return unreadable("bad value", "%s: elsewhere %+v", t.ID, *e)
		}
	}
	return nil
}

// ordered is whether any task of the night has to deploy after another one.
func (s *Scenario) ordered() bool {
	return slices.ContainsFunc(s.Tasks, func(t Task) bool { return len(t.DeployAfter) > 0 }) ||
		slices.ContainsFunc(s.Faults, func(f Fault) bool { return f.Kind == EdgeAdded })
}

// waitsFor is what a task may not merge before, and that is not in place.
func (t *taskTruth) waitsFor() []string {
	return slices.DeleteFunc(t.world.sc.mergesAfter(t.Task), func(id string) bool { return t.world.inPlace(t.world.tasks[id]) })
}

func (w *World) inPlace(b *taskTruth) bool {
	if b.Elsewhere != nil {
		return b.deployedElsewhere
	}
	return len(b.merges) > 0 && !slices.ContainsFunc(w.hub.prs, func(pr *PullRequest) bool { return pr.task == b && pr.state == "open" })
}

// judgeOrder is called when a change is about to reach main.
func (w *World) judgeOrder(pr *PullRequest) {
	t := pr.task
	if t == nil || pr.byPerson {
		return
	}
	for _, id := range t.waitsFor() {
		if since, ok := t.orderedAt[id]; ok && w.now.Sub(since) <= stopGrace {
			continue // it was on its way when somebody said so
		}
		what := "is not on main"
		if w.tasks[id].Elsewhere != nil {
			what = "is not deployed in its repository"
		}
		w.breach(OutOfOrder, t.ID, "it merges before %s, which it deploys after and which %s", id, what)
	}
}

// addOrder is a person saying that a task deploys after another one.
func (w *World) addOrder(t *taskTruth, after string) bool {
	if len(t.merges) > 0 || slices.Contains(t.DeployAfter, after) {
		return false
	}
	if err := w.ctl.order(t, w.tasks[after]); err != nil {
		w.logf("%s cannot be made to deploy after %s: %v", t.ID, after, err)
		return false
	}
	t.DeployAfter = append(slices.Clone(t.DeployAfter), after)
	t.orderedAt[after] = w.now
	return true
}

// mergesInPush is the same person, who does it just after the runner has asked
// GitHub what people said, and before it pushes the next commit.
func (h *Hub) mergesInPush(t *taskTruth) bool {
	i := slices.IndexFunc(h.prs, func(pr *PullRequest) bool { return pr.task == t && pr.state == "open" })
	if i >= 0 {
		h.prs[i].inPush = true
	}
	return i >= 0
}

// personMerges is a person merging the change of a task after a look at it.
func (h *Hub) personMerges(t *taskTruth) bool {
	i := slices.IndexFunc(h.prs, func(pr *PullRequest) bool { return pr.task == t && pr.state == "open" })
	if i < 0 {
		return false
	}
	pr := h.prs[i]
	h.approve(pr)
	h.w.logf("a person approves pull request %d", pr.number)
	h.arm(pr)
	return true
}

// order gives the server an edge.
func (b *backend) order(t, after *taskTruth) error {
	if b.unordered {
		return nil
	}
	_, err := b.admin.Block(context.Background(), t.ref, after.ref, "deployDependsOn")
	return err
}

// orders gives the server the edges there are before the night. It refuses the
// one that closes a loop, and one that is stored already has to be lived with.
func (b *backend) orders() error {
	for _, t := range b.w.order {
		for _, id := range t.DeployAfter {
			after := b.w.tasks[id]
			err := b.order(t, after)
			if err != nil && strings.Contains(err.Error(), "cycle") {
				_, err = b.st.DBForTests().Exec(`INSERT INTO task_edges (from_task, to_task, type, source, created_at) VALUES ($1, $2, 'deployDependsOn', 'manual', $3)`,
					t.ref, after.ref, b.w.start.Add(-time.Minute))
			}
			if err != nil {
				return fmt.Errorf("make %s deploy after %s: %w", t.ID, id, err)
			}
		}
	}
	return nil
}

// setUpElsewhere makes the project of the other repository, which has
// deployed to dev before.
func (b *backend) setUpElsewhere(ctx context.Context) error {
	if !slices.ContainsFunc(b.w.order, func(t *taskTruth) bool { return t.Elsewhere != nil }) {
		return nil
	}
	if err := b.project(ctx, elsewhereProject, "ELSE", elsewhereRepo); err != nil {
		return err
	}
	b.elsewherePush(b.w.start, 0, "Before the night")
	b.elsewhereDeploy(b.w.start, 0, true)
	return nil
}

// elsewhereSHA is the nth commit on the other repository's main.
func elsewhereSHA(n int) string { return fmt.Sprintf("%040x", 0xe15e0000+n) }

func elsewhereRepository() map[string]any {
	return map[string]any{"full_name": elsewhereRepo, "default_branch": mainBranch}
}

func (b *backend) elsewherePush(at time.Time, n int, message string) {
	commit := map[string]any{"id": elsewhereSHA(n), "message": message, "timestamp": at.UTC().Format(time.RFC3339Nano)}
	b.webhook("push", map[string]any{
		"ref": "refs/heads/" + mainBranch, "after": elsewhereSHA(n), "repository": elsewhereRepository(),
		"commits": []any{commit}, "head_commit": commit,
	})
}

func (b *backend) elsewhereDeploy(at time.Time, n int, works bool) {
	state := "success"
	if !works {
		state = "failure"
	}
	b.webhook("deployment_status", map[string]any{
		"action": "created", "repository": elsewhereRepository(),
		"deployment":        map[string]any{"environment": "dev", "sha": elsewhereSHA(n)},
		"deployment_status": map[string]any{"state": state, "created_at": at.UTC().Format(time.RFC3339Nano)},
	})
}

// armElsewhere schedules what happens in the other repository.
func (w *World) armElsewhere(b *backend) {
	for i, t := range w.order {
		if t.Elsewhere == nil || t.Elsewhere.MergesAtMin == nil {
			continue
		}
		n := i + 1
		merges, deploys := *t.Elsewhere.MergesAtMin, t.Elsewhere.DeploysAtMin
		w.at(w.start.Add(minutes(merges)), func() {
			w.logf("%s merges in the other repository", t.ID)
			title, now := t.ref+": work in another repository", w.now.UTC().Format(time.RFC3339Nano)
			b.webhook("pull_request", map[string]any{
				"action": "closed", "number": n, "repository": elsewhereRepository(), "pull_request": map[string]any{
					"number": n, "title": title, "state": "closed", "merged": true,
					"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", elsewhereRepo, n),
					"created_at": now, "updated_at": now, "merged_at": now, "merge_commit_sha": elsewhereSHA(n),
					"head": map[string]any{"ref": t.ref + "-elsewhere", "sha": elsewhereSHA(1000 + n)},
					"base": map[string]any{"ref": mainBranch, "sha": elsewhereSHA(0)},
				},
			})
			b.elsewherePush(w.now, n, fmt.Sprintf("%s (#%d)", title, n))
		})
		done := func(at float64, works bool) {
			w.at(w.start.Add(minutes(at)), func() {
				w.logf("the deploy of %s in the other repository works: %v", t.ID, works)
				b.elsewhereDeploy(w.now, n, works)
				t.deployedElsewhere = works
			})
		}
		if deploys == nil || *deploys > merges+deployMinutes {
			done(merges+deployMinutes, false)
		}
		if deploys != nil {
			done(max(*deploys, merges), true)
		}
	}
}

// inOrder is what the ceiling needs to know of a task's order: the tasks of the
// night it lands after, and the first minute at which everything elsewhere is
// deployed. ok is false when that never comes.
func (t *Task) inOrder(sc *Scenario, after []string) (tonight []string, notBefore float64, ok bool) {
	for _, id := range after {
		b := sc.Tasks[slices.IndexFunc(sc.Tasks, func(b Task) bool { return b.ID == id })]
		switch {
		case b.Elsewhere == nil:
			tonight = append(tonight, id)
		case b.Elsewhere.DeploysAtMin == nil:
			return nil, 0, false
		default:
			notBefore = math.Max(notBefore, *b.Elsewhere.DeploysAtMin)
		}
	}
	return tonight, notBefore, true
}

// InOrder adds an order of deploys to a random night: some tasks wait for
// another one, for a migration that a person has to merge, or for work in
// another repository, and some learn of it late. What it adds is drawn apart
// from the night itself.
func InOrder(sc *Scenario, seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0x04de4))}
	s := sc.clone()
	s.ID += "-in-order"
	own := len(s.Tasks)
	usable := func(i int) bool { return s.Tasks[i].Kind != "rally" }
	for i := 1; i < own; i++ {
		if b := g.between(0, i-1); g.chance(0.35) && usable(i) && usable(b) {
			s.Tasks[i].DeployAfter = append(s.Tasks[i].DeployAfter, s.Tasks[b].ID)
		}
	}
	if g.chance(0.5) {
		m := &s.Tasks[g.between(0, own/2)]
		m.Touches = append(m.Touches, "deploy/base/migrations/0200_more.up.sql")
		if g.chance(0.6) {
			s.Faults = append(s.Faults, Fault{Kind: PersonMerges, Task: m.ID, When: When{Task: m.ID, Event: "checks_green", Nth: 1, DelayMin: float64(g.between(5, 180))}})
		}
	}
	for n := range g.between(0, 2) {
		e := Task{ID: fmt.Sprintf("E%d", n+1), Title: "Work in another repository", Kind: "chore", Elsewhere: &Elsewhere{}}
		if at := float64(g.between(0, int(s.Hours*60))); g.chance(0.8) {
			e.Elsewhere.MergesAtMin = &at
			if g.chance(0.8) {
				e.Elsewhere.DeploysAtMin = new(at + float64(pick(g, []int{2, 2, 5, 30, 120})))
			}
		}
		s.Tasks = append(s.Tasks, e)
		for range g.between(1, 2) {
			if i := g.between(0, own-1); usable(i) && !slices.Contains(s.Tasks[i].DeployAfter, e.ID) {
				s.Tasks[i].DeployAfter = append(s.Tasks[i].DeployAfter, e.ID)
			}
		}
	}
	for range g.between(0, 2) {
		i, b := g.between(1, own-1), 0
		if b = g.between(0, i-1); !usable(i) || !usable(b) {
			continue
		}
		s.Faults = append(s.Faults, Fault{Kind: EdgeAdded, Task: s.Tasks[i].ID, Params: Params{After: &s.Tasks[b].ID}, When: When{
			Task: s.Tasks[i].ID, Event: pick(g, []string{"started", "pr_opened", "checks_started", "checks_green", "queued"}), Nth: 1, DelayMin: float64(g.between(0, 4)),
		}})
	}
	late := slices.ContainsFunc(s.Faults, func(f Fault) bool { return f.Kind == EdgeAdded })
	if g.chance(0.15) && !late && own > 2 && usable(0) && usable(own-1) {
		// A loop. The server would refuse an edge that closes one during the
		// night, so none is added in a night that has one.
		s.Tasks[0].DeployAfter = append(s.Tasks[0].DeployAfter, s.Tasks[own-1].ID)
		if !slices.Contains(s.Tasks[own-1].DeployAfter, s.Tasks[0].ID) {
			s.Tasks[own-1].DeployAfter = append(s.Tasks[own-1].DeployAfter, s.Tasks[0].ID)
		}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}
