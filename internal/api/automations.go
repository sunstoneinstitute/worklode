package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/automations"
	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/llm"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// automationsSubscriber is the eventbus subscriber that runs projects'
// workflow automations (WL-REQ-158).
const automationsSubscriber = "workflow-automations"

// automationsActorID is who an automation's moves are attributed to. The
// engine skips every event that names it, which is the self-loop guard
// (WL-REQ-1619).
const automationsActorID = "automations"

// automationRetryWaits is how long a pass waits before each further try at a
// store call that failed for a transient reason, such as a deadlock. Trying
// inside the pass saves asking the model again. After the last one the event
// goes back to the subscriber loop, which redelivers it.
var automationRetryWaits = []time.Duration{100 * time.Millisecond, time.Second}

// automationBatch is how many events the subscriber takes at a time. A pass can
// wait for the model ten times, and a restart hands the whole batch out again,
// so it is far below the loop's default. It is not 1 because each batch costs a
// few round trips and a new subscriber replays the whole log (WL-REQ-107).
const automationBatch = 5

// automationCooldown is how long prompt automations are not asked about after
// the model timed out or could not be reached. The subscriber works on one
// event at a time for all projects, so waiting for a dead endpoint once per
// prompt would hold up everybody's automations.
const automationCooldown = time.Minute

// newAutomationLLM builds the client prompt automations ask (WL-REQ-1624).
// With no endpoint it still returns one, which answers llm.ErrUnconfigured and
// counts it, so a deployment without a model runs structured automations alone
// (WL-REQ-1623). A half-configured endpoint fails the boot. The errors leave
// the URL out because it may hold a key.
func newAutomationLLM(cfg Config, reg prometheus.Registerer) (*llm.Client, error) {
	if cfg.AutomationLLMURL != "" {
		u, err := url.Parse(cfg.AutomationLLMURL)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
			return nil, errors.New("LODE_AUTOMATION_LLM_URL: want a full http or https URL")
		}
		if cfg.AutomationLLMModel == "" {
			return nil, errors.New("LODE_AUTOMATION_LLM_MODEL is required when LODE_AUTOMATION_LLM_URL is set")
		}
	}
	return &llm.Client{
		URL:     cfg.AutomationLLMURL,
		Key:     cfg.AutomationLLMKey,
		Model:   cfg.AutomationLLMModel,
		Timeout: cfg.AutomationLLMTimeout,
		Metrics: llm.NewMetrics(reg),
	}, nil
}

// startAutomations starts the workflow-automations subscriber until
// cfg.BackgroundCtx ends.
func (s *server) startAutomations(cfg Config, reg prometheus.Registerer, bus *eventbus.Metrics) error {
	// context.Background(), as for the other subscribers: this is part of
	// starting up.
	if err := s.st.EnsureEventSubscriber(context.Background(), automationsSubscriber); err != nil {
		return fmt.Errorf("ensure %s subscriber: %w", automationsSubscriber, err)
	}
	if err := s.st.EnsureServiceActor(context.Background(), automationsActorID, "workflow automations"); err != nil {
		return fmt.Errorf("ensure %s actor: %w", automationsActorID, err)
	}
	s.automationMetrics = automations.NewMetrics(reg)
	go func() {
		err := eventbus.Run(cfg.BackgroundCtx, eventbus.Options{
			Store:     s.st,
			Name:      automationsSubscriber,
			Handler:   s.handleAutomations,
			Poll:      cfg.EventPoll,
			BatchSize: automationBatch,
			Metrics:   bus,
			Log:       s.log,
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			s.log.Error("workflow-automations subscriber stopped", "err", err)
		}
	}()
	return nil
}

// handleAutomations gives each wl:TaskTransitioned event one pass
// (WL-REQ-156). It returns an error when ctx ended or the database is in
// trouble: the pass did not finish, so the event must come again. Any other
// failure would only repeat, so it is logged and counted, and the log moves on
// (WL-REQ-1621).
func (s *server) handleAutomations(ctx context.Context, ev store.Event) (eventbus.Outcome, error) {
	if ev.Type != eventbus.TypeTaskTransitioned {
		return eventbus.OutcomeApplied, nil
	}
	outcome, err := s.automationPass(store.WithActor(ctx, automationsActorID), ev)
	if ctx.Err() != nil && err != nil {
		return eventbus.OutcomeApplied, ctx.Err()
	}
	if store.IsTransient(err) {
		return eventbus.OutcomeApplied, fmt.Errorf("workflow-automations: event %d: %w", ev.ID, err)
	}
	if err != nil {
		s.log.Error("workflow-automations: pass failed, event skipped", "event", ev.ID, "err", err)
		outcome = automations.PassError
	}
	s.automationMetrics.Pass(outcome)
	return eventbus.OutcomeApplied, nil
}

// automationPass evaluates the project's automations against one transition
// and fires the first that matches, if any. It holds no transaction while it
// waits for the model. The result is an automations.Pass* outcome.
func (s *server) automationPass(ctx context.Context, ev store.Event) (string, error) {
	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return "", fmt.Errorf("event %d payload: %w", ev.ID, err)
	}
	str := func(key string) string { v, _ := payload[key].(string); return v }
	in := automations.Event{
		Task: str("task"), From: str("wl:fromState"), To: str("wl:toState"),
		Actor:   strings.TrimPrefix(str("prov:wasAssociatedWith"), iri.CURIE(iri.Agent(""))),
		EventID: ev.ID,
	}
	if in.Actor == automationsActorID {
		return automations.PassSkipped, nil
	}
	if in.Task == "" || in.To == "" {
		return "", fmt.Errorf("event %d names no task or no state", ev.ID)
	}

	var list []model.Automation
	var changed bool
	var facts automations.Facts
	if err := retryStore(ctx, func() (err error) {
		list, changed, facts, err = s.st.AutomationFacts(ctx, in.Task, ev.ID)
		return err
	}); err != nil {
		return "", err
	}
	if len(list) == 0 && !changed {
		return automations.PassSkipped, nil
	}

	calls := 0
	for _, step := range automations.Evaluate(list, in, facts) {
		target := step.Target
		if step.Ask != nil {
			// No answer could move the task any more, so do not pay for one.
			if facts.State != in.To {
				return automations.PassStale, nil
			}
			if s.st.Now().UnixNano() < s.automationQuietUntil.Load() {
				s.automationLLM.Metrics.Call(llm.CallCooldown)
				continue
			}
			if calls == automations.MaxCalls {
				s.automationLLM.Metrics.Call(llm.CallBudget)
				continue
			}
			raw, err := s.automationLLM.Complete(ctx, step.Ask.Frame, automations.MaxAnswerTokens)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if errors.Is(err, llm.ErrUnconfigured) {
				continue
			}
			calls++
			if errors.Is(err, llm.ErrTimeout) || errors.Is(err, llm.ErrTransport) {
				s.automationQuietUntil.Store(s.st.Now().Add(automationCooldown).UnixNano())
			}
			if err != nil {
				s.log.Warn("workflow-automations: the model did not answer, automation does not match",
					"event", ev.ID, "task", in.Task, "automation", step.Automation.Name, "err", err)
				continue
			}
			var outcome string
			target, outcome = step.Ask.Resolve(raw)
			s.automationLLM.Metrics.Call(outcome)
		}
		if target != "" {
			return s.fireAutomation(ctx, ev, in, step.Automation, target)
		}
	}
	if changed {
		// The next in the list might have matched, but it is not the one that
		// stood there when the task moved.
		return automations.PassStale, nil
	}
	return automations.PassNoMatch, nil
}

// fireAutomation moves the task to target and records the wl:AutomationFired
// event, both or neither.
func (s *server) fireAutomation(ctx context.Context, trigger store.Event, in automations.Event, a model.Automation, target string) (string, error) {
	inserted := false
	err := retryStore(ctx, func() (err error) {
		now := s.st.Now()
		_, inserted, err = eventbus.Emit(ctx, s.st, watcherEventSource, eventbus.AutomationFired{
			Task: in.Task, Automation: a.Name, From: in.To, To: target,
			Trigger: trigger.ID, Actor: automationsActorID, At: now,
		}, func(tx *sql.Tx, eventID int64) error {
			if err := store.AttributeEventToTask(tx, eventID, in.Task); err != nil {
				return err
			}
			return store.MoveByAutomation(tx, now, trigger, a, in.Task, in.To, target, eventID)
		})
		return err
	})
	outcome := automationRefusal(err)
	switch {
	case err != nil && outcome == "":
		return "", fmt.Errorf("automation %s: %w", a.Name, err)
	case err != nil:
		s.log.Info("workflow-automations: automation did not fire",
			"event", trigger.ID, "automation", a.Name, "outcome", outcome, "reason", err)
		return outcome, nil
	case !inserted:
		return automations.PassSkipped, nil // redelivered: it fired the first time
	}
	return automations.PassFired, nil
}

// automationRefusal is the pass outcome of an error by which the store answers
// that the move is not to be made, "" for a failure to answer.
func automationRefusal(err error) string {
	switch {
	case errors.Is(err, store.ErrTaskMoved), errors.Is(err, store.ErrAutomationChanged):
		return automations.PassStale
	case errors.Is(err, store.ErrNotFound):
		return automations.PassSkipped
	case errors.Is(err, store.ErrBadTransition), errors.Is(err, store.ErrInvalidInput):
		return automations.PassRefused
	}
	return ""
}

// retryStore calls fn until it gives an answer that will not change by asking
// again, ctx ends, or automationRetryWaits runs out.
func retryStore(ctx context.Context, fn func() error) error {
	for _, wait := range automationRetryWaits {
		err := fn()
		if !store.IsTransient(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	return fn()
}
