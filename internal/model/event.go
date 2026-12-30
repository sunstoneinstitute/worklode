package model

import (
	"encoding/json"
	"time"
)

// Event is the wire form of one event log row (WL-RULE-179, WL-REQ-182).
type Event struct {
	ID         int64           `json:"id"`
	Source     string          `json:"source"`
	ExternalID string          `json:"external_id"`
	Type       string          `json:"type"`
	Payload    json.RawMessage `json:"payload"`
	ReceivedAt time.Time       `json:"received_at"`
}

// EventListResponse is the response body of GET /api/v1/events. Events are
// the ones the caller may read (WL-RULE-1918), so a page can hold fewer than
// limit while more follow. NextAfter is the id of the last event the server
// examined, the after of the next page; it is absent only when the page
// examined nothing, having reached the commit horizon (WL-REQ-1921).
// Attributions[i] is Events[i]'s attribution (WL-REQ-1916), which lets the
// local event bus apply a subscription's project and task filters to a
// backfill (WL-REQ-1923).
type EventListResponse struct {
	Events       []Event            `json:"events"`
	Attributions []EventAttribution `json:"attributions"`
	NextAfter    int64              `json:"next_after,omitempty"`
}

// EventListParams is the query string of GET /api/v1/events. Zero-valued
// string/After fields do not filter. Limit is a pointer so an absent limit
// (server default/cap applies) can be told apart from an explicit zero,
// which the handler rejects.
type EventListParams struct {
	// Type narrows to one event type; empty matches every type.
	Type string `query:"type,omitempty"`
	// Since narrows to events received at or after this RFC3339 timestamp.
	Since string `query:"since,omitempty"`
	// After is an exclusive id cursor.
	After int64 `query:"after,omitempty"`
	// Limit caps the page returned; nil means the server default/cap. A
	// present value must be positive.
	Limit *int `query:"limit,omitempty"`
	// Latest reads the newest page instead of the oldest: the newest Limit
	// events the caller may read, still oldest first, with NextAfter the id
	// of the newest event examined, the head (WL-REQ-1921). Not with After.
	Latest bool `query:"latest,omitempty"`
}

// EventStreamParams is the query string of GET /api/v1/events/stream. The
// client's omitempty sends no after for a zero field, so a bare follow
// starts at the head and shows only what happens next.
type EventStreamParams struct {
	// Type narrows the stream to one event type; empty matches every type.
	Type string `query:"type,omitempty"`
	// After is the exclusive resume cursor: absent means the current head; 0
	// replays from the first event.
	After int64 `query:"after,omitempty"`
	// Project narrows the stream to events attributed to this project
	// (WL-REQ-1917); empty matches every project.
	Project string `query:"project,omitempty"`
	// Task narrows the stream to events attributed to this task; empty
	// matches every task.
	Task string `query:"task,omitempty"`
}

// EventStreamFrame is the data: payload of one GET /api/v1/events/stream
// frame: the event row plus its attribution (WL-REQ-1917).
type EventStreamFrame struct {
	Event
	Attribution EventAttribution `json:"attribution"`
}

// EventBusSubscription is the JSON line a client writes to the local event
// bus socket (WL-REQ-1923). Every filter is optional. After absent means only
// new events; present, the bus replays the events after it first. Release is
// the client's build version: a bus of another release exits instead of
// serving it (WL-REQ-1922), and the client starts a new one.
type EventBusSubscription struct {
	Type    string `json:"type,omitempty"`
	Project string `json:"project,omitempty"`
	Task    string `json:"task,omitempty"`
	After   *int64 `json:"after,omitempty"`
	Release string `json:"release,omitempty"`
}

// EventBusCloseRelease is the EventBusClose.Close value of a bus that exits
// because the client is of another release.
const EventBusCloseRelease = "release"

// EventBusClose is the one line a local event bus writes before it closes a
// connection on purpose (WL-REQ-1923). Event lines never have a "close" key,
// so a client tells the two apart by it. Only EventBusCloseRelease exists: the
// client may subscribe again and reach a bus of its own release. A close
// without the line is a bus that went away, and a new subscription would skip
// the events in between.
type EventBusClose struct {
	Close string `json:"close"`
}

// EventSubscriberStatus is the wire form of one event_subscribers row plus
// its derived lag and lock holder (WL-REQ-182).
type EventSubscriberStatus struct {
	Name            string `json:"name"`
	LastReadOffset  int64  `json:"last_read_offset"`
	LastAckedOffset int64  `json:"last_acked_offset"`
	// Lag is the newest committed event id minus LastAckedOffset. 0 means the
	// subscriber has handled every event committed so far; an event that waits
	// for an older open transaction counts (WL-REQ-106).
	Lag       int64     `json:"lag"`
	HolderPID int64     `json:"holder_pid"`
	UpdatedAt time.Time `json:"updated_at"`
}

// EventSubscriberListResponse is the response body of GET
// /api/v1/event-subscribers.
type EventSubscriberListResponse struct {
	Subscribers []EventSubscriberStatus `json:"subscribers"`
}

// EventSubscriberSeekRequest is the body of POST
// /api/v1/event-subscribers/{name}/seek.
type EventSubscriberSeekRequest struct {
	To int64 `json:"to"`
}

// The entity kinds event attribution finds (WL-REQ-1916). An event whose
// attribution has an empty Kind is unattributed.
const (
	EventEntityTask    = "task"
	EventEntityDoc     = "doc"
	EventEntityRule    = "rule"
	EventEntityIdea    = "idea"
	EventEntityProject = "project"
)

// EventAttribution is the entity one event is about, as event attribution
// finds it (WL-REQ-1916): its kind, id and project, and the task's state when
// the entity is a task. ID is the task id, the doc's row id in decimal, the
// rule's ref, the idea id or the project id. An unshared idea has no project.
type EventAttribution struct {
	Kind    string `json:"kind,omitempty"`
	ID      string `json:"id,omitempty"`
	Project string `json:"project,omitempty"`
	State   string `json:"state,omitempty"`
	// Tasks is every live task a "tasks" payload names, in payload order. The
	// first is also ID, Project and State. Empty for every other payload.
	Tasks []EventTask `json:"tasks,omitempty"`
}

// EventTask is one task an event names, with its project and state.
type EventTask struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	State   string `json:"state"`
}

// AttributedTo applies the event stream's project and task filters
// (WL-REQ-1917) to a. The server's stream and the local event bus
// (WL-REQ-1923) both filter with it. An event that names several tasks
// matches when any of them does.
func (a EventAttribution) AttributedTo(project, task string) bool {
	tasks := a.Tasks
	if len(tasks) == 0 && a.Kind == EventEntityTask {
		tasks = []EventTask{{ID: a.ID, Project: a.Project}}
	}
	if task != "" {
		for _, t := range tasks {
			if t.ID == task && (project == "" || t.Project == project) {
				return true
			}
		}
		return false
	}
	if project == "" || a.Project == project {
		return true
	}
	for _, t := range tasks {
		if t.Project == project {
			return true
		}
	}
	return false
}

// AutomatedMove is the part of a wl:AutomationFired event's payload that tells
// a reader what happened: which automation moved which task, and where.
type AutomatedMove struct {
	Automation string `json:"wl:automationName"`
	Task       string `json:"task"`
	From       string `json:"wl:fromState"`
	To         string `json:"wl:toState"`
}
