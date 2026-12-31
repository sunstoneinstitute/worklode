package plan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// subscription is what is known of the owner's plan.
type subscription struct {
	open   bool      // the model has answered, and the plan has room
	asking bool      // a small request is under way
	next   time.Time // not before this is the model asked again
	back   time.Time // when the limit resets; zero when nobody said
	why    string    // why it is not open
	tries  int       // questions in a row without an answer
	stop   string    // why no agent may start until a person has done something
	doubt  bool      // an agent's answer did not say that extra usage is off
	sure   time.Time // when the small request last cleared such a doubt
	words  []string  // for the run's report
}

const (
	// limitRetry is how long to wait when a limit is reached and nobody says
	// until when.
	limitRetry = 15 * time.Minute
	// askWithin is how long the small request may take.
	askWithin = 3 * time.Minute
	// askMicros bounds it, in case it is no small one.
	askMicros = 500_000
	// sureFor is how long it holds when the small request has cleared a doubt.
	// With an account whose agents never hear of extra usage, the doubt comes
	// back with every answer. The longest command gets done in this time, so
	// that the agents get on.
	sureFor = toolWithin + 5*time.Minute

	askPrompt = "Answer with the one word: ready"
)

// Plan implements runner.Plan. The first call, and one after each time of
// waiting, sends a small request to the model: no task is begun before the plan
// is known to have room.
func (h *Host) Plan() runner.PlanState {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.askAgain()
	a := &h.account
	return runner.PlanState{
		Away: !a.open, Back: a.back, Why: a.why, Stop: a.stop, Words: append([]string(nil), a.words...),
	}
}

// askAgain sends the small request if it is time for it. The caller holds the
// mutex.
func (h *Host) askAgain() {
	a := &h.account
	if a.open || a.stop != "" || a.asking || h.paused || h.ctx.Err() != nil || h.cfg.Now().Before(a.next) {
		return
	}
	a.asking = true
	h.talks.Add(1)
	go func() {
		defer h.talks.Done()
		h.ask1(h.ctx)
	}()
}

// ask1 sends the small request and takes in what comes of it.
func (h *Host) ask1(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, askWithin)
	defer cancel()
	t, end, why := h.askModel(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changed()
	h.cfg.Metrics.start(startOutcomes[end])
	a, now := &h.account, h.cfg.Now()
	a.asking = false
	switch {
	case a.stop != "":
	case end == turnRefused:
		h.halt(why)
	case end == turnLimited: // wait has said when to ask again
		if !a.next.After(now) {
			a.next = now.Add(time.Minute)
		}
	case end != turnDone:
		a.tries++
		a.why = "Claude does not answer: " + h.cfg.Blank(clip(cmp.Or(why, "it said nothing")))
		a.next = now.Add(min(time.Minute<<min(a.tries-1, 4), 10*time.Minute))
		if a.tries == 1 {
			h.cfg.Log("No agent starts yet. " + a.why)
		}
	case t.extra != extraOff && !h.cfg.AllowUnknown:
		h.halt(fmt.Sprintf("Claude did not say clearly that extra usage is switched off for this account (%s), so answers might be billed per token. "+
			"Look on claude.ai, under Settings, Usage. If it is off there, whoever keeps this runner may start it with --allow-unknown-extra-usage. Then start a run again.", t.saidOfExtra()))
	default:
		if !a.back.IsZero() || a.tries > 0 || a.doubt {
			h.cfg.Log("Claude answers again.")
		}
		if t.extra != extraOff {
			h.wordUnknown()
		} else if a.doubt {
			a.sure = now
			h.word("An answer to an agent did not say that extra usage is switched off for this Claude account, so all agents were stopped until a small request said that it is.")
		}
		a.open, a.why, a.back, a.tries, a.doubt = true, "", time.Time{}, 0, false
	}
	h.cfg.Metrics.waiting(!a.open)
}

// askModel starts the program without any tool for one short answer.
func (h *Host) askModel(ctx context.Context) (t *turn, end turnEnd, why string) {
	t = &turn{h: h, tell: askPrompt}
	dir := filepath.Join(h.cfg.Dir, "ask")
	if err := furnish(dir); err != nil {
		return t, turnFailed, err.Error()
	}
	var no *refused
	email, err := h.check(ctx, dir)
	h.hide(email)
	if errors.As(err, &no) {
		return t, turnRefused, no.why
	} else if err != nil {
		return t, turnFailed, err.Error()
	}
	config, err := h.toolsConfig(dir, nil, nil)
	if err != nil {
		return t, turnFailed, err.Error()
	}
	end, why = t.run(ctx, h.neverShut(), dir, h.arguments(config, "", askMicros))
	if err := h.cfg.Login.forget(t.session); err != nil {
		h.cfg.Log("remove the small request from the login directory: " + err.Error())
	}
	// An organization's settings are there only now.
	if err := h.unmanaged(dir); end == turnDone && errors.As(err, &no) {
		return t, turnRefused, no.why
	}
	return t, end, why
}

// neverShut is a gate for the small request, which goes out while the plan is
// not open. A pause does not matter to it: it is no agent's.
func (h *Host) neverShut() <-chan struct{} { return nil }

// halt ends every program, and lets none start again. The caller holds the
// mutex.
func (h *Host) halt(why string) {
	a := &h.account
	if a.stop != "" {
		return
	}
	a.open, a.stop, a.why = false, h.cfg.Blank(why), h.cfg.Blank(why)
	h.cfg.Metrics.start(startRefused)
	h.cfg.Log("No agent may go on: " + a.stop)
	h.shut()
}

// cut ends the programs that run now. Their agents go on when the plan is open
// again. The caller holds the mutex.
func (h *Host) cut() {
	if h.paused || h.account.stop != "" {
		return // they end already
	}
	close(h.gate)
	h.gate = make(chan struct{})
}

// doubt ends every program after an answer that did not say that extra usage is
// off, and sends the small request. The agents go on when that says so.
func (h *Host) doubt() {
	h.mu.Lock()
	defer h.mu.Unlock()
	a, now := &h.account, h.cfg.Now()
	if h.cfg.AllowUnknown {
		h.wordUnknown()
		return
	}
	if a.doubt || a.stop != "" || now.Sub(a.sure) < sureFor {
		return
	}
	a.doubt = true
	h.cut()
	why := "an answer did not say that extra usage is switched off for this Claude account"
	h.cfg.Log("No agent goes on until Claude was asked again: " + why + ".")
	if a.open { // or it waits for a limit, and is asked after that
		a.open, a.back, a.next, a.why = false, time.Time{}, now, why
		h.cfg.Metrics.waiting(true)
		h.askAgain()
	}
	h.changed()
}

func (h *Host) wordUnknown() {
	h.word("Claude did not say whether extra usage is switched off for this account, and this runner may go on without knowing it. The run stops at the first sign that extra usage pays for an answer.")
}

// word adds a sentence for the report, once. The caller holds the mutex.
func (h *Host) word(s string) {
	for _, had := range h.account.words {
		if had == s {
			return
		}
	}
	h.account.words = append(h.account.words, s)
	h.cfg.Log(s)
}

// limit takes in how the plan stands. It returns why the night must stop, or
// nothing.
func (h *Host) limit(l *limitInfo) (stop string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg.Metrics.plan(l)
	a, now := &h.account, h.cfg.Now()
	switch l.extra() {
	case extraBilled:
		stop = "Extra usage pays for the answers of this Claude account now, so they are billed per token. " + switchOff
	case extraOn:
		stop = "Extra usage is switched on for this Claude account, so what goes beyond the plan would be billed per token. " + switchOff
	}
	if stop != "" {
		h.halt(stop)
		return stop
	}
	if l.Status != "rejected" {
		return ""
	}
	back := l.reset()
	if !back.After(now) {
		back = time.Time{}
	}
	if !a.open && a.back.Equal(back) && !back.IsZero() {
		return "" // another agent has said so
	}
	h.wait(back, "the plan's "+l.name()+" is reached")
	return ""
}

const switchOff = "Switch it off on claude.ai, under Settings, Usage, and then start a run again."

// wait closes the plan until a limit resets. The caller holds the mutex.
func (h *Host) wait(back time.Time, why string) {
	a, now := &h.account, h.cfg.Now()
	news := a.open || a.why != why || !a.back.Equal(back)
	a.open, a.back, a.why, a.tries = false, back, why, 0
	said := fmt.Sprintf("At %s, %s.", clock(now), why)
	if back.IsZero() {
		a.next = now.Add(limitRetry)
		said += " Claude did not say when it resets."
	} else {
		a.next = back.Add(h.after)
		said += " It resets at " + clock(back) + "."
	}
	if news {
		h.word(said)
	}
	h.cfg.Metrics.waiting(true)
	h.changed()
}

func clock(t time.Time) string { return t.UTC().Format("15:04 UTC on January 2") }
