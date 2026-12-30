package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"

	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/watcher"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// docLifecycleSubscriber is the subscriber name this server consumes the log
// under (WL-RULE-179). It is the offset row `lode event seek` addresses, so it
// is a name in the operator's vocabulary, not an implementation detail.
const docLifecycleSubscriber = "doc-lifecycle"

// watcherActorID is tasks.created_by on everything the rules mint, so
// "who created this task" answers with the mechanism rather than with
// whoever happened to submit the document. tasks.created_by REFERENCES
// actors(id), so the row must exist before the first mint — NewServer
// asserts it with EnsureServiceActor when it starts the loop.
const watcherActorID = "watcher"

// watcherEventSource is events.source on the action events the executor
// records. Together with the external id below it forms the
// (source, external_id) unique key, which is the whole idempotency story:
//
//   - Layer 1, exactly-once per delivery: every action's external id ends in
//     the triggering event's id ("doc-lifecycle:<rule>:<event-id>"), so a
//     redelivered event collides on the constraint. RecordEvent then returns
//     the existing id and skips apply entirely — which is what makes the
//     mint happen once, with no side-effect table to keep in step (WL-RULE-179).
//   - Layer 2, the open-task guard: a genuinely new event (a later version,
//     hence a different id) still mints nothing while an open task of that
//     kind already references the document. That is internal/watcher's
//     decision, not this file's.
//
// Both layers are needed and neither subsumes the other: layer 1 is about the
// same event arriving twice, layer 2 about two different events meaning the
// same outstanding work.
const watcherEventSource = "watcher"

// handleDocLifecycle is the doc-lifecycle subscriber of WL-RULE-179: it
// parses the event, fetches the guard facts, lets the pure rules decide
// (internal/watcher), and performs whatever they return. The action event's
// payload carries prov:wasInformedBy back to the triggering event, so the
// provenance chain webhook → event → task holds through the watcher.
//
// The action events are dotted types (task.created, task.updated), so
// eventbus's JSON-LD payload validation does not apply to them — they are
// backbone bookkeeping, not RDF the knowledge graph consumes.
func (s *server) handleDocLifecycle(ctx context.Context, ev store.Event) (eventbus.Outcome, error) {
	switch ev.Type {
	case eventbus.TypeDocumentSubmitted, eventbus.TypeDocumentAccepted,
		watcher.TypeDocPatched, watcher.TypeDocStale:
	case watcher.TypeRuleAccepted, watcher.TypeApprovalDecided, eventbus.TypeReviewClosed:
		// These name no document to act on; they only settle reviews.
		return s.performDocActions(ctx, ev, nil, watcher.Input{EventID: ev.ID, EventType: ev.Type})
	case store.TypeProjectWorkflowsSet:
		return s.handleWorkflowsSet(ctx, ev)
	default:
		// The vendor/webhook population of the log passes through
		// untouched: it carries dotted types (push, pod.crashloop, …;
		// WL-RULE-179) that are not RDF and that these rules say nothing
		// about. Acking them is what keeps the offset moving.
		return eventbus.OutcomeApplied, nil
	}

	// Every error path below returns OutcomeApplied alongside the error:
	// Run ignores the outcome whenever the error is non-nil (it counts
	// outcome="error" itself), and WL-RULE-179 forbids a handler from
	// returning OutcomeError.
	var payload map[string]any
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d payload: %w", ev.ID, err)
	}
	// A document the payload names but that resolves to no row is an
	// error, not a skip. Redelivery retries it, which is right while the
	// doc is merely not visible yet; if the document is really gone, the
	// operator steps the subscriber past it with `lode event seek` — that
	// is what the verb is for.
	doc, iri, err := s.docForEvent(ctx, ev, payload)
	if err != nil {
		return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d: %w", ev.ID, err)
	}

	in := watcher.Input{
		EventID:   ev.ID,
		EventType: ev.Type,
		DocID:     doc.ID,
		DocIRI:    iri,
		DocKind:   doc.Kind,
		DocTitle:  string(doc.Title),
		Version:   doc.Version,
		Project:   doc.Project,
	}
	in.DocRef = s.withProjectKey(ctx, *doc).FormatRef()
	// Only the guard the rule for this event type can consult: a
	// submission never looks at design tasks and an acceptance never at
	// review tasks, so fetching both would be a wasted round trip on
	// every event.
	switch ev.Type {
	case eventbus.TypeDocumentSubmitted:
		if in.OpenReviewTask, err = s.st.OpenTaskForDoc(ctx, doc.ID, "review"); err == nil {
			in.OpenApprovalBound, err = s.st.OpenApprovalBound(ctx, "doc",
				store.DocEntityID(doc.ID), strconv.Itoa(doc.Version))
		}
	case eventbus.TypeDocumentAccepted:
		in.OpenDesignTask, err = s.st.OpenTaskForDoc(ctx, doc.ID, "design")
	case watcher.TypeDocPatched:
		in.Classification, _ = payload["classification"].(string)
		in.ChangedAnchors = payloadStrings(payload["anchors"])
		in.OpenReviewTask, err = s.st.OpenTaskForDoc(ctx, doc.ID, "review")
	case watcher.TypeDocStale:
		in.StaleCause, _ = payload["cause"].(string)
		in.OpenDesignTask, err = s.st.OpenTaskForDoc(ctx, doc.ID, "design")
	}
	if err != nil {
		return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d: %w", ev.ID, err)
	}
	return s.performDocActions(ctx, ev, doc, in)
}

// handleWorkflowsSet runs the review-on-workflow-change rule (WL-REQ-1617).
// The event names a project and no document, and carries both versions, so what
// changed is read off it rather than off the project as it is by now.
func (s *server) handleWorkflowsSet(ctx context.Context, ev store.Event) (eventbus.Outcome, error) {
	var payload struct {
		Project   string                 `json:"project"`
		Actor     string                 `json:"actor"`
		Workflows model.ProjectWorkflows `json:"workflows"`
		Previous  model.ProjectWorkflows `json:"previous"`
	}
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d payload: %w", ev.ID, err)
	}
	open, err := s.st.OpenWorkflowReview(ctx, payload.Project)
	if err != nil {
		return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d: %w", ev.ID, err)
	}
	return s.performDocActions(ctx, ev, nil, watcher.Input{
		EventID: ev.ID, EventType: ev.Type, Project: payload.Project, Actor: payload.Actor,
		OpenReviewTask: open, WorkflowChange: workflow.Compare(payload.Previous, payload.Workflows),
	})
}

// performDocActions fills in the settled reviews when the event can settle
// any, evaluates the rules and carries out what they return. doc is nil for an
// event that names no document.
func (s *server) performDocActions(ctx context.Context, ev store.Event, doc *model.Doc, in watcher.Input) (eventbus.Outcome, error) {
	if watcher.SettlesReviews(ev.Type) {
		var err error
		if in.SettledReviews, err = s.st.SettledReviewTasks(ctx); err != nil {
			return eventbus.OutcomeApplied, fmt.Errorf("doc-lifecycle: event %d: %w", ev.ID, err)
		}
	}
	outcome := eventbus.OutcomeApplied
	for _, act := range watcher.Evaluate(in) {
		if err := s.performDocAction(ctx, ev, doc, in.Project, act); err != nil {
			s.watcherMetrics.Action(act.Rule, string(eventbus.OutcomeError))
			return outcome, err
		}
		if act.Suppressed {
			s.watcherMetrics.Action(act.Rule, string(eventbus.OutcomeSuppressed))
			outcome = eventbus.OutcomeSuppressed
			continue
		}
		s.watcherMetrics.Action(act.Rule, string(eventbus.OutcomeApplied))
	}
	return outcome, nil
}

// performDocAction carries out one rule decision. Four shapes reach it, in
// the order it tests them: a suppression, an approval materialization
// (Action.MintApproval), a review completion (Action.CompleteTask), and
// otherwise a task mint.
//
// A suppression with no NoteTask records nothing at all: there is no entity
// whose timeline the absence of a mint belongs on, and the metric already
// counts it. A suppression with one notes the absorbed event on that task,
// so the timeline of the open design task shows the acceptances it stands
// for rather than losing them (WL-RULE-179).
func (s *server) performDocAction(ctx context.Context, ev store.Event, doc *model.Doc, project string, act watcher.Action) error {
	if act.Suppressed {
		if act.NoteTask == "" {
			return nil
		}
		payload, err := json.Marshal(map[string]any{
			"rule":               act.Rule,
			"task":               act.NoteTask,
			"absorbed_event":     ev.ID,
			"prov:wasInformedBy": eventIRI(ev.ID),
		})
		if err != nil {
			return fmt.Errorf("doc-lifecycle: marshal note payload: %w", err)
		}
		_, _, err = s.st.RecordEvent(ctx, watcherEventSource,
			"doc-lifecycle:note:"+strconv.FormatInt(ev.ID, 10), "task.updated", payload,
			func(tx *sql.Tx, eventID int64) error {
				return store.LogChange(tx, "task", act.NoteTask, eventID,
					map[string]any{"absorbed_event": ev.ID, "type": ev.Type})
			})
		if err != nil {
			return fmt.Errorf("doc-lifecycle: note absorbed event %d on %s: %w", ev.ID, act.NoteTask, err)
		}
		return nil
	}
	if act.MintApproval {
		return s.materializeDocApproval(ctx, ev, doc, act)
	}
	if act.CompleteTask != "" {
		return s.completeSettledReview(ctx, ev, act)
	}

	// The payload names the rule and the document, if any; the minted task id is
	// added by store.AttributeEventToTask inside apply, because RecordEvent
	// marshals the payload before the transaction opens and the id is
	// allocated from the project counter inside it (WL-RULE-179). CreateTask
	// also writes a state_log row for the new task attributed to this event,
	// so "why does this task exist" reads task → task.created event →
	// prov:wasInformedBy → the document event from either direction.
	fields := map[string]any{
		"rule":               act.Rule,
		"kind":               act.TaskKind,
		"prov:wasInformedBy": eventIRI(ev.ID),
	}
	var aboutDoc int64
	if doc != nil {
		fields["doc"] = store.DocIRI(*doc)
		aboutDoc = doc.ID
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("doc-lifecycle: marshal mint payload: %w", err)
	}
	_, _, err = s.st.RecordEvent(ctx, watcherEventSource,
		"doc-lifecycle:"+act.Rule+":"+strconv.FormatInt(ev.ID, 10), "task.created", payload,
		func(tx *sql.Tx, eventID int64) error {
			// CreateTask writes that state_log row itself, attributed to this
			// event id, so there is no second LogChange here — the task's
			// timeline already starts at the mint.
			t, err := store.CreateTask(tx, s.st.Now(), store.TaskInput{
				ProjectID:  project,
				Title:      act.Title,
				Body:       act.Body,
				Kind:       act.TaskKind,
				Priority:   "medium",
				AboutDoc:   aboutDoc,
				CreatedBy:  watcherActorID,
				InformedBy: ev.ID,
			}, eventID)
			if err != nil {
				return err
			}
			return store.AttributeEventToTask(tx, eventID, t.ID)
		})
	if err != nil {
		return fmt.Errorf("doc-lifecycle: mint %s task for event %d: %w", act.TaskKind, ev.ID, err)
	}
	return nil
}

// materializeDocApproval performs the approval-on-submit rule (WL-REQ-170,
// WL-REQ-124): one unlaned 'awaiting' approvals row bound to the submitted
// version, which the /reviews queue lists and AcceptDoc refuses to accept
// past. Requirement rows for named reviewers are RequestDocApproval's
// business; they take their own lane on the same (kind, id, version) and do
// not collide with this one.
//
// The event is recorded exactly like a mint — same source, same
// "doc-lifecycle:<rule>:<event-id>" external id — so redelivery is absorbed
// at the log before apply runs. InsertAwaitingApproval's ON CONFLICT and the
// rule's own OpenApprovalBound guard are the other two layers.
func (s *server) materializeDocApproval(ctx context.Context, ev store.Event, doc *model.Doc, act watcher.Action) error {
	payload, err := json.Marshal(map[string]any{
		"rule":               act.Rule,
		"doc":                store.DocIRI(*doc),
		"version":            doc.Version,
		"prov:wasInformedBy": eventIRI(ev.ID),
	})
	if err != nil {
		return fmt.Errorf("doc-lifecycle: marshal approval payload: %w", err)
	}
	_, _, err = s.st.RecordEvent(ctx, watcherEventSource,
		"doc-lifecycle:"+act.Rule+":"+strconv.FormatInt(ev.ID, 10),
		"approval.awaiting_materialized", payload,
		func(tx *sql.Tx, eventID int64) error {
			_, err := store.InsertAwaitingApproval(tx, s.st.Now(), "doc",
				store.DocEntityID(doc.ID), strconv.Itoa(doc.Version), "", nil, nil, nil)
			return err
		})
	if err != nil {
		return fmt.Errorf("doc-lifecycle: materialize approval on doc %d for event %d: %w",
			doc.ID, ev.ID, err)
	}
	return nil
}

// completeSettledReview performs the complete-review-on-settle rule
// (WL-REQ-1929). One event can settle several reviews, so the external id
// carries the task as well as the triggering event.
func (s *server) completeSettledReview(ctx context.Context, ev store.Event, act watcher.Action) error {
	payload, err := json.Marshal(map[string]any{
		"rule":               act.Rule,
		"task":               act.CompleteTask,
		"prov:wasInformedBy": eventIRI(ev.ID),
	})
	if err != nil {
		return fmt.Errorf("doc-lifecycle: marshal completion payload: %w", err)
	}
	_, _, err = s.st.RecordEvent(ctx, watcherEventSource,
		fmt.Sprintf("doc-lifecycle:%s:%d:%s", act.Rule, ev.ID, act.CompleteTask), "task.completed", payload,
		func(tx *sql.Tx, eventID int64) error {
			return store.CompleteSettledReview(tx, s.st.Now(), act.CompleteTask, ev.ID, eventID)
		})
	if err != nil {
		return fmt.Errorf("doc-lifecycle: complete review %s for event %d: %w", act.CompleteTask, ev.ID, err)
	}
	return nil
}

// docForEvent resolves the document one lifecycle event is about, plus the
// IRI to name it by. The two typed events carry a wl:subject that Emit
// validated at emit time, so a missing one is a bug upstream rather than an
// event to skip. doc.patched and doc.stale are dotted backbone types with no
// such property: they name the document by numeric id, which resolves
// directly.
func (s *server) docForEvent(ctx context.Context, ev store.Event, payload map[string]any) (*model.Doc, string, error) {
	if ev.Type == watcher.TypeDocPatched || ev.Type == watcher.TypeDocStale {
		id, ok := payload["doc"].(float64)
		if !ok {
			return nil, "", fmt.Errorf("event %d (%s) names no document", ev.ID, ev.Type)
		}
		doc, err := s.st.GetDoc(ctx, int64(id))
		if err != nil {
			return nil, "", err
		}
		return doc, store.DocIRI(*doc), nil
	}
	subject, _ := payload["wl:subject"].(string)
	if subject == "" {
		return nil, "", fmt.Errorf("event %d (%s) carries no wl:subject", ev.ID, ev.Type)
	}
	doc, err := s.st.DocBySubjectIRI(ctx, subject)
	if err != nil {
		return nil, "", err
	}
	return doc, subject, nil
}

// payloadStrings reads a JSON string array out of a decoded payload; nil for
// anything else, including the null a patch that changed no anchored section
// records.
func payloadStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// eventIRI renders WL-RULE-179's identifier for one event row.
func eventIRI(id int64) string { return iri.CURIE(iri.Event(id)) }
