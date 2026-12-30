package model

import "time"

// TaskActivity is one row of a task's activity log: a decoded OTLP log
// record attributed to a task (WL-REQ-1234). It is distinct from the events
// table's append-only provenance — activity is high-volume, per-tool-call
// telemetry with a retention window, not a durable audit trail.
type TaskActivity struct {
	ID      int64         `json:"id"`
	Task    string        `json:"task"`
	Actor   string        `json:"actor"`
	Agent   string        `json:"agent"`
	Session string        `json:"session"`
	At      time.Time     `json:"at"`
	Event   string        `json:"event"`
	Attrs   ActivityAttrs `json:"attrs"`
}

// ActivityAttrs is the allowlisted set of OTLP log-record attributes a
// TaskActivity row may carry (WL-REQ-1234). internal/otlp.DecodeLogs
// is the only writer; the record body, prompt/response text, tool content,
// and every other attribute are dropped before reaching here. Every field
// is omitempty so an activity row with none of a kind of attribute doesn't
// carry a field of zeroes on the wire.
type ActivityAttrs struct {
	ToolName            string `json:"tool_name,omitempty"`
	Success             *bool  `json:"success,omitempty"`
	DurationMS          int64  `json:"duration_ms,omitempty"`
	ErrorType           string `json:"error_type,omitempty"`
	DecisionType        string `json:"decision_type,omitempty"`
	DecisionSource      string `json:"decision_source,omitempty"`
	Model               string `json:"model,omitempty"`
	RequestID           string `json:"request_id,omitempty"`
	Attempt             int64  `json:"attempt,omitempty"`
	StatusCode          int64  `json:"status_code,omitempty"`
	Error               string `json:"error,omitempty"`
	PromptLength        int64  `json:"prompt_length,omitempty"`
	ResponseLength      int64  `json:"response_length,omitempty"`
	CommandName         string `json:"command_name,omitempty"`
	ToolUseID           string `json:"tool_use_id,omitempty"`
	ToolInputSizeBytes  int64  `json:"tool_input_size_bytes,omitempty"`
	ToolResultSizeBytes int64  `json:"tool_result_size_bytes,omitempty"`
}

// TaskActivityRow is one activity row as a person reads it (WL-REQ-1237):
// when it happened, the event without its claude_code. prefix, a one-line
// summary derived from the allowlisted attributes, and the agent session it
// came from. ID orders the rows and is the live stream's cursor.
type TaskActivityRow struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Event   string    `json:"event"`
	Summary string    `json:"summary,omitempty"`
	Session string    `json:"session,omitempty"`
}

// TaskActivityResponse is GET /api/v1/tasks/{id}/activity: one page, newest
// first. NextBefore is the next page's before, 0 when this page ends the log.
type TaskActivityResponse struct {
	Activity   []TaskActivityRow `json:"activity"`
	NextBefore int64             `json:"next_before,omitempty"`
}

// TaskActivityParams is the query string of
// GET /api/v1/tasks/{id}/activity?before=&limit=.
type TaskActivityParams struct {
	// Before names the row the page ends above: rows older than it follow.
	// Absent, the page starts at the newest row.
	Before int64 `query:"before,omitempty"`
	// Limit is the most rows to return, 200 when absent and at most 200.
	Limit int `query:"limit,omitempty"`
}

// TaskActivityStreamParams is the query string of
// GET /api/v1/tasks/{id}/activity/events?after=.
type TaskActivityStreamParams struct {
	// After is the id of the newest row the client has; the stream sends what
	// follows it. Absent, the stream starts at the newest stored row. A
	// Last-Event-ID header, which a reconnecting browser sends, wins over it.
	After int64 `query:"after,omitempty"`
}
