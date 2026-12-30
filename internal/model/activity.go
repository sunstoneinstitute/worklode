package model

import "time"

// TaskActivityRow is one activity row as a person reads it (WL-REQ-1237):
// when it happened, the event without its claude_code. prefix, a one-line
// summary derived from the allowlisted attributes, and the agent session it
// came from, with that session's agent and the actor who held the task. IDs
// compare as text in the order of the log, and are the live stream's cursor.
type TaskActivityRow struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Event   string    `json:"event"`
	Summary string    `json:"summary,omitempty"`
	Session string    `json:"session,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Actor   string    `json:"actor,omitempty"`
}

// TaskActivityResponse is GET /api/v1/tasks/{id}/activity: one page, newest
// first. NextBefore is the next page's before, absent when this page ends the
// log.
type TaskActivityResponse struct {
	Activity   []TaskActivityRow `json:"activity"`
	NextBefore string            `json:"next_before,omitempty"`
}

// TaskActivityParams is the query string of
// GET /api/v1/tasks/{id}/activity?before=&limit=.
type TaskActivityParams struct {
	// Before is the id of the row the page ends above: rows older than it
	// follow. Absent, the page starts at the newest row.
	Before string `query:"before,omitempty"`
	// Limit is the most rows to return, 200 when absent and at most 200.
	Limit int `query:"limit,omitempty"`
}

// TaskActivityStreamParams is the query string of
// GET /api/v1/tasks/{id}/activity/events?after=.
type TaskActivityStreamParams struct {
	// After is the id of the newest row the client has; the stream sends what
	// follows it, and everything after 0. Absent, the stream starts at the
	// newest row. A Last-Event-ID header, which a reconnecting browser sends,
	// wins over it.
	After string `query:"after,omitempty"`
}
