package runnertest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Checker is the reviewer agent. Every other reviewer is a person.
const Checker = "checker"

// said is a verdict of a reviewer on one commit of a pull request, or with
// Thread a request for a change, which stays open whatever is pushed.
type said struct {
	by, head, text string
	asks, thread   bool
	at             time.Time
	path           string
	line           int
	more           []model.ReviewMessage // what came in the thread since
	resolved       bool
}

// reviewsFrom is where the ids of the reviews begin: one for each pull request.
const reviewsFrom = 1000

// Approve is a reviewer approving a pull request as it is now.
func (s *Server) Approve(number int64, by string) { s.review(number, said{by: by}) }

// Ask is a reviewer's verdict that the pull request has to change.
func (s *Server) Ask(number int64, by, text string) {
	s.review(number, said{by: by, text: text, asks: true})
}

// Discuss is a reviewer asking for a change at one line, in a thread.
func (s *Server) Discuss(number int64, by, path string, line int, text string) {
	s.review(number, said{by: by, text: text, asks: true, thread: true, path: path, line: line})
}

func (s *Server) review(number int64, v said) {
	v.head, _ = s.Hub.at(number)
	s.mu.Lock()
	defer s.mu.Unlock()
	v.at = s.Clock.Now().Truncate(time.Second)
	if s.said == nil {
		s.said = map[int64][]said{}
	}
	s.said[number] = append(s.said[number], v)
	s.gates()
}

// Reply is somebody writing in the last thread of a pull request.
func (s *Server) Reply(number int64, by, text string) {
	s.thread(number, func(v *said) {
		v.more = append(v.more, model.ReviewMessage{Author: by, Body: text, CreatedAt: s.Clock.Now().Truncate(time.Second)})
	})
}

// Resolve closes the threads of a pull request.
func (s *Server) Resolve(number int64) { s.thread(number, func(v *said) { v.resolved = true }) }

func (s *Server) thread(number int64, fn func(v *said)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.said[number] {
		if v := &s.said[number][i]; v.thread && !v.resolved {
			fn(v)
		}
	}
	s.gates()
}

// gate is what the review gate says of a pull request, worked out anew.
func (s *Server) gate(number int64, task string, needs *[]string) *model.RunGate {
	if s.Gate == "" {
		return nil
	}
	g := &model.RunGate{ReviewGate: model.ReviewGate{Mode: s.Gate, State: "missing", Summary: "Waits for a review by " + Checker}, AnsweredAt: s.answered(task)}
	if needs != nil {
		g.NeedsPerson = slices.Clone(*needs)
	}
	head, open := s.Hub.at(number)
	if !open || head == "" {
		return g
	}
	g.HeadSHA = head
	last, asked := map[string]said{}, map[string]time.Time{}
	for _, v := range s.said[number] {
		g.Review = reviewsFrom + number
		switch {
		case v.thread && !v.resolved:
			at := v.at
			for _, m := range v.more {
				at = m.CreatedAt
			}
			asked[v.by] = latest(asked[v.by], at)
		case !v.thread && v.head == head:
			last[v.by] = v
		case !v.thread:
			g.State, g.Summary = "outdated", "Every review is of an earlier commit"
		}
	}
	agent, person := "", ""
	for by, v := range last {
		switch {
		case v.asks:
			asked[by] = latest(asked[by], v.at)
		case by == Checker:
			agent = by
		default:
			person = by
		}
	}
	for by, at := range asked {
		g.Asked = append(g.Asked, model.GateRequest{By: by, Person: by != Checker, At: at, Review: g.Review})
	}
	slices.SortFunc(g.Asked, func(a, b model.GateRequest) int {
		return cmp.Or(a.At.Compare(b.At), strings.Compare(a.By, b.By))
	})
	switch {
	case len(g.Asked) > 0:
		g.State, g.Summary = "rejected", "Changes requested by "+g.Asked[len(g.Asked)-1].By
	case person != "":
		g.State, g.Summary = "approved", "Approved by "+person
	case agent != "" && (needs == nil || len(*needs) > 0):
		g.State, g.Summary = "needs_person", agent+" approved it, and a person has to as well"
	case agent != "":
		g.State, g.Summary = "approved", "Approved by "+agent
	}
	return g
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// answered is when the newest agent on a task was started, without one that was
// cut short with its attempt.
func (s *Server) answered(task string) *time.Time {
	at := s.Began[task]
	for _, a := range s.run.Attempts {
		cut := a.EndedAt != nil && slices.Contains([]model.ParkReason{model.ParkBudget, model.ParkStopped, model.ParkOutage}, a.ParkReason)
		for _, g := range a.Agents {
			if a.Task == task && (!cut || g.Outcome == model.AgentDone) {
				at = latest(at, g.StartedAt.Truncate(time.Second))
			}
		}
	}
	if at.IsZero() {
		return nil
	}
	return &at
}

// gates works out the gate of everything, and posts the commit statuses.
func (s *Server) gates() {
	if s.Gate == "" {
		return
	}
	show := func(number int64, g *model.RunGate) *model.RunGate {
		if g.HeadSHA != "" {
			s.Hub.status(g.HeadSHA, map[bool]string{true: "success", false: map[bool]string{true: "failure", false: "pending"}[g.State == "rejected"]}[g.Mode == "advisory" || g.State == "approved"], g.Mode == "enforce")
		}
		return g
	}
	for i := range s.run.Attempts {
		if a := &s.run.Attempts[i]; a.PRNumber != 0 || a.EndedAt == nil {
			a.Gate = show(a.PRNumber, s.gate(a.PRNumber, a.Task, a.NeedsPerson))
		}
	}
	for why, p := range s.Left {
		needs := []string{}
		if why != "" {
			needs = append(needs, why)
		}
		p.Gate = show(p.Number, s.gate(p.Number, p.Task, &needs))
		s.Left[why] = p
	}
}

// refuses is whether the gate lets no run merge an attempt.
func (s *Server) refuses(a model.RunAttempt) bool {
	if s.Gate != "enforce" {
		return false
	}
	_, open := s.Hub.at(a.PRNumber)
	g := s.gate(a.PRNumber, a.Task, a.NeedsPerson)
	return open && (g.State != "approved" || g.HeadSHA != a.HeadSHA)
}

// sentBack is whether somebody asks in Worklode for a change that no agent heard
// of.
func sentBack(b model.SentBack, g *model.RunGate) bool {
	return g != nil && g.State == "rejected" && slices.ContainsFunc(g.Asked, func(q model.GateRequest) bool {
		return q.By == b.By && q.At.Equal(b.At) && (g.AnsweredAt == nil || q.At.After(*g.AnsweredAt))
	})
}

// setNeeds stores why the run leaves the commit to a person, as the server does:
// one line each, not too long, and only for the commit it was said of.
func setNeeds(a *model.RunAttempt, was model.RunAttempt, in model.UpdateAttemptInput, changed *bool) {
	if a.HeadSHA != was.HeadSHA {
		a.NeedsPerson = nil
	}
	if in.NeedsPerson == nil {
		return
	}
	list := []string{}
	for _, w := range *in.NeedsPerson {
		w = strings.Join(strings.Fields(w), " ")
		list = append(list, w[:min(len(w), 300)])
	}
	list = list[:min(len(list), 20)]
	if a.NeedsPerson == nil || !slices.Equal(*a.NeedsPerson, list) {
		a.NeedsPerson, *changed = &list, true
	}
}

// ended notes a hand-over that leaves the gate without an answer.
func (s *Server) ended(a model.RunAttempt) {
	if s.Gate == "" || a.State != model.AttemptParked || a.HeadSHA == "" || a.PRNumber == 0 {
		return
	}
	if _, open := s.Hub.at(a.PRNumber); open && a.NeedsPerson == nil {
		s.problem("%s was left (%s) without a word on whether a person has to approve it", a.Task, a.ParkReason)
	}
}

// GetReview is for runner.Server.
func (s *Server) GetReview(_ context.Context, id int64) (model.Review, []byte, error) {
	out, err := call(s, "server.GetReview", -1, func() (model.Review, error) {
		number := id - reviewsFrom
		out := model.Review{ID: id, Subject: "change", PRNumber: number, State: "open"}
		for i, v := range s.said[number] {
			if !v.thread {
				verdict := "approved"
				if v.asks {
					verdict = "changes_requested"
				}
				out.Rounds = append(out.Rounds, model.ReviewRound{Review: id, Round: i + 1, Actor: v.by, OverallNote: v.text, Verdict: verdict, SubmittedAt: v.at,
					Heads: []model.ReviewHead{{Repo: "o/r", Number: number, HeadSHA: v.head}}})
				continue
			}
			t := model.ReviewThread{ID: int64(i + 1), Review: id, Intent: "change_request", Status: "open", Author: v.by, CreatedAt: v.at,
				Anchor:   model.ReviewAnchor{Repo: "o/r", Path: v.path, Side: "new", Line: v.line, AnchorText: "the line"},
				Messages: append([]model.ReviewMessage{{Author: v.by, Role: "reviewer", Body: v.text, CreatedAt: v.at}}, v.more...)}
			if v.resolved {
				t.Status = "resolved"
			}
			out.Threads = append(out.Threads, t)
		}
		if out.Threads == nil && out.Rounds == nil {
			return out, fmt.Errorf("review %d: not found", id)
		}
		return out, nil
	})
	return out, nil, err
}

// Heard is the commit that Worklode knows a pull request to be at, or "".
func (h *Hub) Heard(number int64) string {
	head, _ := h.at(number)
	return head
}

// at is that commit, and whether the pull request is open.
func (h *Hub) at(number int64) (sha string, open bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if number < 1 || number > int64(len(h.prs)) {
		return "", false
	}
	h.play()
	p := h.prs[number-1]
	for _, c := range p.heads {
		if h.Clock.Now().Sub(c.pushed) >= h.Hears {
			sha = c.sha
		}
	}
	return sha, p.Open
}

// status posts the commit status of the review gate.
func (h *Hub) status(sha, state string, enforced bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reviewed == nil {
		h.reviewed = map[string]string{}
	}
	h.reviewed[sha], h.enforced = state, enforced
}
