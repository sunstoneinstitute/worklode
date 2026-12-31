package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Worklode's review gate (WL-REQ-1777) holds a merge until a reviewer has approved
// the commit. The rules read what it says (internal/run/reviewgate.go). The runner
// tells it why the run's own rules leave a commit to a person, before anybody is
// asked to review it, and gives the agents the words of whoever asks for changes.
// Without a gate nothing in this file does anything.

// reviewStatus is the context of the commit status that Worklode posts for its
// review gate. A ruleset may require it.
const reviewStatus = "worklode/review"

// told is what the gate was told of a commit. The server shortens long reasons, so
// what it gives back cannot be compared.
type told struct {
	Head    string   `json:"head"`
	Reasons []string `json:"reasons"`
}

// asked is the newest request for changes in Worklode that an agent was started
// on. Answered is set once an agent has changed something since.
type asked struct {
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Answered bool      `json:"answered,omitempty"`
}

// unanswered is why a person looks at a change whose agent did nothing about a
// request, or nothing.
func (st attemptState) unanswered(a *model.RunAttempt) string {
	if q := st.Asked; q != nil && !q.Answered && (goesOn(a) || a.Gate != nil && a.Gate.Mode == "enforce") {
		return "No commit answers what " + q.By + " asks for in Worklode."
	}
	return ""
}

// gateFacts keeps the gate and what is known here of each other's mind.
func (r *Runner) gateFacts(ctx context.Context, s *seen) {
	if s.Gate == nil || s.PR == nil || s.PR.Merged || s.State == model.AttemptMerged || s.foreign {
		return
	}
	if s.HeadSHA != "" && s.Gate.HeadSHA == s.HeadSHA {
		rejected := ""
		if s.Gate.State == "rejected" {
			rejected = s.HeadSHA
		}
		if r.st.attempt(&s.RunAttempt).Rejected != rejected {
			r.sayErr("state", r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Rejected = rejected }))
		}
	}
	if s.Sandbox.Agent != nil || s.unknown != "" {
		return
	}
	if err := r.tellReasons(ctx, s); err != nil {
		r.sayErr(s.Task+" reasons", err)
	} else {
		r.quiet(s.Task + " reasons")
	}
}

// reasonsOf returns why the run's own rules leave commit sha to a person, none
// when they let it merge, or nil when they have not looked at it.
func (r *Runner) reasonsOf(s *seen, sha string) *[]string {
	st := r.st.attempt(&s.RunAttempt)
	if s.Gate == nil || sha == "" || st.ReviewedSHA != sha {
		return nil
	}
	out := []string{}
	for _, why := range st.Reasons {
		out = append(out, r.cfg.Secrets.Blank(why))
	}
	if len(out) == 0 && st.Review != "" { // an older runner wrote it down
		out = append(out, r.cfg.Secrets.Blank(st.Review))
	}
	return &out
}

// tellReasons gives the gate those reasons for the commit on the pull request.
func (r *Runner) tellReasons(ctx context.Context, s *seen) error {
	why := r.reasonsOf(s, s.HeadSHA)
	if why == nil || s.PRNumber == 0 {
		return nil
	}
	return r.tell(ctx, s, *why)
}

func (r *Runner) tell(ctx context.Context, s *seen, why []string) error {
	t := r.st.attempt(&s.RunAttempt).Told
	if s.NeedsPerson != nil && t != nil && t.Head == s.HeadSHA && slices.Equal(t.Reasons, why) {
		return nil
	}
	return r.patch(ctx, s, model.UpdateAttemptInput{NeedsPerson: &why}) // which writes down what it told
}

// hear takes in what the gate says in the answer to in.
func (r *Runner) hear(s *seen, got model.RunAttempt, in model.UpdateAttemptInput) error {
	s.Gate, s.NeedsPerson = got.Gate, got.NeedsPerson
	if in.NeedsPerson == nil {
		return nil
	}
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Told = &told{Head: s.HeadSHA, Reasons: *in.NeedsPerson} })
}

// handReasons tells the gate why a person has to approve what the run leaves. An
// agent's approval is enough only for a change that is finished, that the run's rules
// would have let merge, and that nothing holds which only the run looks at.
func (r *Runner) handReasons(ctx context.Context, s *seen, reason model.ParkReason) error {
	if s.Gate == nil || s.HeadSHA == "" || s.PRNumber == 0 || s.State == model.AttemptMerged || s.PR != nil && s.PR.Merged {
		return nil
	}
	var why []string
	if known := r.reasonsOf(s, s.HeadSHA); known != nil {
		why = *known
	} else {
		why = []string{"The run has not judged this commit."}
	}
	st, last := r.st.attempt(&s.RunAttempt), lastAgentOf(s.RunAttempt)
	whole := st.published(&s.RunAttempt) && st.Lost == nil && s.Change.Kept == "" && (last == nil || last.Outcome == model.AgentDone)
	switch {
	case reason == model.ParkWaits, reason == model.ParkStopped && whole:
	case reason == model.ParkReview && len(why) > 0:
	case reason == model.ParkReview && s.NeedsPerson != nil && s.Gate.State == "needs_person":
	default:
		// Everybody who may read the pull request can read this, so it does not quote
		// the note, which can name a place on this machine.
		why = append([]string{fmt.Sprintf("The run left it to a person (%s).", reason)}, why...)
	}
	if s.hold != "" {
		why = append(why, "Held when the run left it: "+r.cfg.Secrets.Blank(s.hold)+".")
	}
	err := r.tell(ctx, s, why)
	if err != nil && r.enough(fmt.Sprintf("%d reasons", s.ID), err) {
		r.sayErr(s.Task+" reasons", err)
		return nil
	}
	return err
}

// stillAsked says that a request in Worklode is open when no agent has answered it
// with a commit that is on the pull request, for the note of a hand-over.
func (r *Runner) stillAsked(s *seen) string {
	st := r.st.attempt(&s.RunAttempt)
	if s.Gate == nil || s.PR != nil && !s.PR.Open || s.Gate.State != "rejected" || len(s.Gate.Asked) == 0 {
		return ""
	}
	last := s.Gate.Asked[len(s.Gate.Asked)-1]
	if q := st.Asked; q != nil && q.Answered && !last.At.After(q.At) && st.published(&s.RunAttempt) {
		return ""
	}
	return "What " + last.By + " asks for in Worklode is still open."
}

// readAsked gets the requests for changes in Worklode that are open when an agent
// begins on a change with a pull request, whatever it begins for: the server takes
// them for answered from then on. What came later is new, and is for the next one,
// or it would be paid for twice.
//
// An agent that begins for a request alone gets nothing when that one was taken
// back, or has more to it by now: older ones were given to an agent already.
func (r *Runner) readAsked(ctx context.Context, s *seen, l launch) (*run.Requests, error) {
	if s.Gate == nil || s.PRNumber == 0 {
		return nil, nil //nolint:nilnil // nobody can ask there
	}
	// The server knows by now that the agent begins. It counts in whole seconds, and
	// what comes later in the same one is answered for it, so that one has to be over.
	if err := r.cfg.Sleep(ctx, time.Second); err != nil {
		return nil, err
	}
	cur, err := r.readRun(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(cur.Attempts, func(a model.RunAttempt) bool { return a.ID == s.ID })
	if i < 0 || cur.Attempts[i].Gate == nil {
		return nil, nil //nolint:nilnil // it was switched off
	}
	begun := func(at time.Time) bool { return !at.Truncate(time.Second).After(s.Sandbox.Agent.StartedAt) }
	var open []model.GateRequest
	for _, q := range cur.Attempts[i].Gate.Asked {
		if begun(q.At) {
			open = append(open, q)
		}
	}
	// Somebody may have written more since, which moves the time of their request.
	// Then there is less to tell now, and another agent gets all of it.
	req := &run.Requests{Number: s.PRNumber, Reviewers: true}
	var ids []int64
	for _, q := range cur.Attempts[i].Gate.Asked {
		if !slices.Contains(ids, q.Review) {
			ids = append(ids, q.Review)
		}
	}
	fresh := func(q model.GateRequest) bool { return q.At.After(l.Since) }
	if len(ids) == 0 || l.forAsked() && !slices.ContainsFunc(open, fresh) {
		return nil, nil //nolint:nilnil // nobody asks
	}
	if len(open) > 0 {
		last := open[len(open)-1]
		req.By, req.At = last.By, last.At
		if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
			// An agent that goes on with the work of one that was told of it has
			// that one's commits.
			if st.Asked == nil || last.At.After(st.Asked.At) {
				st.Asked = &asked{By: last.By, At: last.At}
			}
		}); err != nil {
			return nil, err
		}
	}
	var words []run.Comment
	for _, id := range ids {
		sctx, cancel := r.step(ctx)
		rev, _, err := r.cfg.Server.GetReview(sctx, id)
		cancel()
		if err != nil {
			return nil, r.serverError(ctx, fmt.Sprintf("read review %d", id), err)
		}
		words = append(words, wordsOf(rev, s.PRNumber, s.HeadSHA, cur.Attempts[i].Gate.Asked, begun)...)
	}
	for _, q := range open {
		if !slices.ContainsFunc(words, func(c run.Comment) bool { return c.By == q.By }) {
			words = append(words, run.Comment{By: q.By, At: q.At, Text: "(They ask for changes, and wrote no more than that.)"})
		}
	}
	for i := range words {
		words[i].Text, words[i].Where = r.cfg.Secrets.Blank(words[i].Text), r.cfg.Secrets.Blank(words[i].Where)
	}
	if req.SetComments(words); len(req.Comments) == 0 {
		return nil, nil //nolint:nilnil // all of it is newer than the agent
	}
	return req, nil
}

// wordsOf returns what a review says that somebody wants changed: the open threads
// that ask for it, and the notes of the verdicts on commit head of those who still
// ask. begun leaves out what is too new.
func wordsOf(rev model.Review, number int64, head string, asking []model.GateRequest, begun func(time.Time) bool) (out []run.Comment) {
	for _, t := range rev.Threads {
		if t.Status != "open" || t.Intent != "change_request" {
			continue
		}
		at, where := t.Anchor, ""
		if at.Path != "" {
			where = fmt.Sprintf("%q", at.Path)
			if at.Line > 0 {
				where += fmt.Sprintf(", line %d", at.Line)
			}
		}
		for i, m := range t.Messages {
			if !begun(m.CreatedAt) {
				continue
			}
			text := m.Body
			if line := strings.TrimSpace(orElse(at.Quote, at.AnchorText)); i == 0 && line != "" {
				text = "> " + strings.ReplaceAll(line, "\n", "\n> ") + "\n\n" + text
			}
			out = append(out, run.Comment{By: m.Author, At: m.CreatedAt, Where: where, Text: text})
		}
	}
	for _, d := range rev.Rounds {
		if d.Verdict == "changes_requested" && begun(d.SubmittedAt) &&
			slices.ContainsFunc(asking, func(q model.GateRequest) bool { return q.By == d.Actor }) &&
			slices.ContainsFunc(d.Heads, func(h model.ReviewHead) bool { return h.Number == number && h.HeadSHA == head }) {
			out = append(out, run.Comment{By: d.Actor, At: d.SubmittedAt, Text: d.OverallNote})
		}
	}
	return out
}

// forAsked is whether what somebody asks for in Worklode is all that the agent is
// started for.
func (l launch) forAsked() bool { return l.Purpose == model.AgentRepair && l.Check == nil }

// nothingToDo ends the launch of an agent whose request was gone before it began.
// The change is as the last one left it, and the rules go on from there.
func (r *Runner) nothingToDo(ctx context.Context, s *seen) error {
	r.say(s.Task, "what was asked for has changed, so this agent does not start.")
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		if st.Save != nil {
			next := *st.Save
			next.Agent = s.Sandbox.Agent.ID
			st.Save = &next
		}
	}); err != nil {
		return err
	}
	return r.settle(ctx, s, model.AgentDone)
}

// both puts what people wrote on the pull request and in Worklode together.
func both(hub, gate *run.Requests) *run.Requests {
	if hub == nil || gate == nil {
		if gate != nil {
			return gate
		}
		return hub
	}
	out := *gate
	if hub.By != "" {
		out.By, out.At = hub.By, hub.At
	}
	out.SetComments(append(slices.Clone(hub.Comments), gate.Comments...))
	out.Left += hub.Left + gate.Left
	return &out
}

// overrule writes down that a commit merged which a reviewer had wanted changed.
func (r *Runner) overrule(s *seen) error {
	if st := r.st.attempt(&s.RunAttempt); s.Gate == nil || s.Gate.Mode != "advisory" || st.Overruled || st.Rejected == "" || st.Rejected != s.HeadSHA {
		return nil
	}
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Overruled = true })
}

// overruled names the tasks that merged under an advisory gate although a reviewer
// asked for changes, for the note on the run: whoever wants to enforce the gate
// reads there what it would have held.
func overruled(s *state) string {
	var ids []int64
	for id, st := range s.Attempts {
		if st.Overruled {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	slices.Sort(ids)
	var tasks []string
	for _, id := range ids {
		tasks = append(tasks, s.Attempts[id].Task)
	}
	return fmt.Sprintf("The reviewer asked for changes to %s, which merged all the same: the review gate is only advisory.", strings.Join(tasks, ", "))
}

// askedAgain names a pull request of an earlier run that somebody wants changed in
// Worklode since the last agent began on it, or nothing. Where a person has to approve
// it in any case, only what a person asks for counts: a reviewer agent and the runs
// would go on with each other night after night.
func askedAgain(p model.RunPullRequest) *model.GateRequest {
	if p.Gate == nil || p.Gate.HeadSHA != p.HeadSHA {
		return nil
	}
	g := *p.Gate
	if len(g.NeedsPerson) > 0 {
		g.Asked = slices.DeleteFunc(slices.Clone(g.Asked), func(q model.GateRequest) bool { return !q.Person })
	}
	var since time.Time
	if g.AnsweredAt != nil {
		since = *g.AnsweredAt
	}
	return run.NewRequest(&g, since)
}
