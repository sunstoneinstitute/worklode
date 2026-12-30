package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/otlp"
	"github.com/sunstoneinstitute/worklode/internal/ui"
)

// maxOTLPBody caps an OTLP log batch at 4 MiB (WL-REQ-1234).
const maxOTLPBody = 4 << 20

// ingestOTLPLogs handles POST /otlp/v1/logs: an OTLP/JSON
// ExportLogsServiceRequest from a coding agent's log exporter (WL-REQ-1234).
// Attributed records are stored as task activity, the raw body is queued for
// the otel-gateway (WL-REQ-1236), and the answer is an empty
// ExportLogsServiceResponse.
//
// The status codes are the exporter's retry contract: 400 on an undecodable
// body means "do not resend", 500 on a store failure means "resend".
func (s *server) ingestOTLPLogs(w http.ResponseWriter, r *http.Request) {
	sub := subjectFrom(r)
	// Per-actor budget, checked before the body is read so a throttled
	// request costs nothing but the lookup (WL-863). The gateway's own
	// throttle protects the gateway, not this table.
	if !s.otlpLimit.Allow(otlpLimitKey(sub)) {
		s.otlpMetrics.Ingest("throttled")
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "too many OTLP log batches; retry in a second")
		return
	}

	contentType := r.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "application/json") {
		s.otlpMetrics.Ingest("unsupported_media")
		writeErr(w, http.StatusUnsupportedMediaType,
			"OTLP logs must be application/json (OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/json)")
		return
	}

	// Read the whole body rather than decode from the stream: the forwarder
	// needs the original bytes. io.ReadAll returns a buffer nothing else
	// holds, so it can be handed to Enqueue without copying.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOTLPBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.otlpMetrics.Ingest("too_large")
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		s.otlpMetrics.Ingest("bad_request")
		writeErr(w, http.StatusBadRequest, "read request body: "+err.Error())
		return
	}

	records, err := otlp.DecodeLogs(body)
	if err != nil {
		s.otlpMetrics.Ingest("bad_request")
		writeErr(w, http.StatusBadRequest, "invalid OTLP/JSON body: "+err.Error())
		return
	}

	rows := make([]model.TaskActivity, 0, len(records))
	unattributed := 0
	for _, rec := range records {
		if rec.Task == "" {
			unattributed++
			continue
		}
		// A task-scoped token speaks for its own task only (WL-REQ-48). The
		// whole batch is refused, since a mixed batch means the exporter is
		// stamping records it has no claim on.
		if sub.TaskID != "" && rec.Task != sub.TaskID {
			s.otlpMetrics.Ingest("forbidden")
			d := Decision{Reason: "task_scope"}
			s.observeAuthz(permProjectReport, d)
			s.logDenial(r, sub, permProjectReport, d)
			writeErr(w, http.StatusForbidden, "token is scoped to task "+sub.TaskID)
			return
		}
		rows = append(rows, model.TaskActivity{
			Task:    rec.Task,
			Actor:   sub.ActorID,
			Agent:   activityAgent(rec.Service),
			Session: rec.Session,
			At:      rec.At,
			Event:   rec.Event,
			Attrs:   rec.Attrs,
		})
	}

	stored, err := s.st.AppendTaskActivity(r.Context(), rows)
	if err != nil {
		s.otlpMetrics.Ingest("store_error")
		s.mapStoreErr(w, err)
		return
	}
	s.otlpMetrics.Records("stored", stored)
	s.otlpMetrics.Records("unattributed", unattributed)
	// The store drops a row whose task id it has never seen. Counting the
	// difference is how a mis-stamped exporter becomes visible.
	s.otlpMetrics.Records("unknown_task", len(rows)-stored)

	s.otlpForward.Enqueue(contentType, body)
	s.otlpMetrics.Ingest("ok")
	writeJSON(w, http.StatusOK, struct{}{})
}

// otlpLimitKey names the bucket a request counts against: the token's actor,
// the same identity every stored row is attributed to. An open deployment
// has no actor, so its callers share one bucket.
func otlpLimitKey(sub Subject) string {
	if sub.ActorID == "" {
		return "anon"
	}
	return sub.ActorID
}

// activityAgent maps an OTLP resource service.name onto WL-SPEC-80's agent
// vocabulary (WL-REQ-1234). An absent name is the route's own default,
// claude-code; a name worklode has no id for is recorded as other, so an
// unfamiliar harness keeps its activity instead of losing the batch.
func activityAgent(service string) string {
	switch service {
	case "", "claude", "claude-code":
		return "claude-code"
	default:
		return model.NormalizeAgent(service)
	}
}

// activityPageSize is the most activity rows one read may carry: a page of
// the log, or one poll of a stream (WL-REQ-1237).
const activityPageSize = 200

// taskActivity handles GET /api/v1/tasks/{id}/activity: one page of a task's
// activity log, newest first. next_before pages back to the log's start.
func (s *server) taskActivity(w http.ResponseWriter, r *http.Request) {
	var p model.TaskActivityParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Before < 0 || p.Limit < 0 || p.Limit > activityPageSize {
		writeErr(w, http.StatusUnprocessableEntity,
			fmt.Sprintf("before must not be negative, and limit must be 1 to %d", activityPageSize))
		return
	}
	limit := cmp.Or(p.Limit, activityPageSize)
	t, err := s.st.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// One row more than the page says whether another page follows.
	rows, err := s.st.TaskActivityBefore(r.Context(), t.ID, p.Before, limit+1)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.TaskActivityResponse{Activity: activityRows(rows[:min(len(rows), limit)])}
	if len(rows) > limit {
		resp.NextBefore = rows[limit-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// streamTaskActivity handles GET /api/v1/tasks/{id}/activity/events: one
// task's activity log followed live, so the task page grows as the agent
// works. Each message's id is the row's id and its data the row, the shape
// the list answers with. A client that reads the list and then follows from
// its newest id misses nothing, and a reconnecting browser sends the last id
// it had.
func (s *server) streamTaskActivity(w http.ResponseWriter, r *http.Request) {
	var p model.TaskActivityStreamParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	t, err := s.st.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.followActivity(w, r, t.ID, func(_ context.Context, w io.Writer, a model.TaskActivity) error {
		data, err := json.Marshal(activityRow(a))
		if err != nil {
			return fmt.Errorf("%w %d: %w", errEncodeEvent, a.ID, err)
		}
		_, err = fmt.Fprintf(w, "id: %d\nevent: activity\ndata: %s\n\n", a.ID, data)
		return err
	})
}

// taskActivityEvents handles GET /tasks/{id}/activity/events, the same follow
// for the cockpit's task page. The data of a frame is the server-rendered
// row, so the page inserts markup it never built (WL-REQ-1732).
func (s *server) taskActivityEvents(w http.ResponseWriter, r *http.Request) {
	if _, err := s.st.GetTask(r.Context(), r.PathValue("id")); err != nil {
		s.webStoreErr(w, err)
		return
	}
	s.followActivity(w, r, r.PathValue("id"), writeActivityFrame)
}

// followActivity is the loop of a task's live activity: cursor from ?after or
// Last-Event-ID, a poll, heartbeat comments while idle, and an end when
// either the client or the server's background context goes away. frame
// writes one row. The caller has already answered 404 for an unknown task,
// which would otherwise be an endless empty stream.
func (s *server) followActivity(w http.ResponseWriter, r *http.Request, id string, frame func(context.Context, io.Writer, model.TaskActivity) error) {
	// -1 from beginEventStream means the client gave no cursor, which here
	// starts the follow at the newest row.
	ctx, rc, cursor, stop, ok := s.beginEventStream(w, r, "activity event stream", "activity id")
	if !ok {
		return
	}

	s.observeActivityStreamOpen()
	defer s.observeActivityStreamClose()
	defer stop()

	if cursor < 0 {
		newest, err := s.st.TaskActivityBefore(ctx, id, 0, 1)
		if err != nil {
			s.streamEnd(ctx, "find activity stream head", err)
			return
		}
		cursor = 0
		if len(newest) > 0 {
			cursor = newest[0].ID
		}
	}

	ticker := time.NewTicker(streamPoll())
	defer ticker.Stop()
	lastWrite := time.Now()

	for {
		rows, err := s.st.TaskActivityAfter(ctx, id, cursor, activityPageSize)
		if err != nil {
			s.streamEnd(ctx, "list task activity", err)
			return
		}
		switch {
		case len(rows) > 0:
			for _, a := range rows {
				if err := frame(ctx, w, a); err != nil {
					if errors.Is(err, errEncodeEvent) {
						s.log.Error("activity event stream: rendering a row failed", "activity", a.ID, "err", err)
					}
					return
				}
				cursor = a.ID
			}
			if err := rc.Flush(); err != nil {
				return
			}
			s.observeActivityStreamFrames(len(rows))
			lastWrite = time.Now()
		case time.Since(lastWrite) >= streamHeartbeat():
			// An SSE comment, same as the other two streams': ignored by
			// every client, and it keeps an idle but live follow from being
			// dropped by a proxy.
			if _, err := w.Write([]byte(":\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			lastWrite = time.Now()
		}

		if len(rows) == activityPageSize {
			continue // behind: drain at query speed rather than one page a tick
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// activityFrameLines normalises the three characters SSE reads as a line
// terminator down to one, so the split below sees every break the browser's
// parser would. An attribute the exporter chose (an error message, say) can
// carry any of them, and an unsplit \r would end a data: line mid-value and
// let the rest be read as a field of its own.
var activityFrameLines = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// writeActivityFrame writes one SSE message whose data is the rendered row.
// SSE defines no multi-line data field, so each line of the markup becomes
// its own data: line — every line, blank ones included, since an unprefixed
// blank line would end the frame early — and the browser rejoins them with
// newlines before the page inserts the row as HTML.
func writeActivityFrame(ctx context.Context, w io.Writer, a model.TaskActivity) error {
	var buf bytes.Buffer
	if err := ui.ActivityRowFragment(activityRow(a)).Render(ctx, &buf); err != nil {
		return fmt.Errorf("%w %d: %w", errEncodeEvent, a.ID, err)
	}
	if _, err := fmt.Fprintf(w, "id: %d\nevent: activity\n", a.ID); err != nil {
		return err
	}
	body := strings.TrimRight(activityFrameLines.Replace(buf.String()), "\n")
	for line := range strings.SplitSeq(body, "\n") {
		if _, err := fmt.Fprintf(w, "data: %s\n", line); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// activityRows maps a task's activity log into rendered rows (WL-REQ-1237).
// Everything a row shows is derived here, so the page and the stream cannot
// word one event two ways.
func activityRows(rows []model.TaskActivity) []model.TaskActivityRow {
	out := make([]model.TaskActivityRow, 0, len(rows))
	for _, a := range rows {
		out = append(out, activityRow(a))
	}
	return out
}

// activityRow maps one row. The claude_code. prefix is stripped because the
// card is already a coding agent's log and the prefix would be on every row.
func activityRow(a model.TaskActivity) model.TaskActivityRow {
	return model.TaskActivityRow{
		ID:      a.ID,
		At:      a.At,
		Event:   strings.TrimPrefix(a.Event, "claude_code."),
		Summary: activitySummary(a),
		Session: a.Session,
	}
}

// activitySummary is the one line a row shows beside its event name, built
// from the allowlisted attributes alone (WL-REQ-1237). The event name is the
// row's own cell, so no summary repeats it — except for a kind this switch
// does not model, where naming the event is the only honest thing to say. An
// attribute the exporter did not record contributes nothing rather than a
// zero: "ok" is a fact, and an absent success is not "failed".
func activitySummary(a model.TaskActivity) string {
	at := a.Attrs
	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	switch a.Event {
	case "claude_code.tool_result":
		add(at.ToolName)
		if at.Success != nil {
			if *at.Success {
				add("ok")
			} else {
				add("failed")
			}
		}
		add(activityDuration(at.DurationMS))
		if at.Success != nil && !*at.Success {
			add(at.ErrorType)
		}
	case "claude_code.tool_decision":
		add(at.ToolName)
		add(at.DecisionType)
		add(at.DecisionSource)
	case "claude_code.api_request":
		add(at.Model)
		add(activityAttempt(at.Attempt))
	case "claude_code.api_error":
		if at.StatusCode > 0 {
			add(strconv.FormatInt(at.StatusCode, 10))
		}
		add(at.Error)
		add(activityAttempt(at.Attempt))
	case "claude_code.user_prompt":
		add(activityChars(at.PromptLength))
		add(at.CommandName)
	case "claude_code.assistant_response":
		add(at.Model)
		add(activityChars(at.ResponseLength))
	default:
		return a.Event
	}
	return strings.Join(parts, " ")
}

// activityDuration writes a tool call's duration at the precision a reader
// scanning the card can use: whole milliseconds under a second, one decimal
// of a second above it.
func activityDuration(ms int64) string {
	switch {
	case ms <= 0:
		return ""
	case ms < 1000:
		return strconv.FormatInt(ms, 10) + "ms"
	default:
		return strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64) + "s"
	}
}

// activityAttempt names a retry. The first attempt is the ordinary case and
// saying so on every row would bury the retries worth noticing.
func activityAttempt(n int64) string {
	if n <= 1 {
		return ""
	}
	return "attempt " + strconv.FormatInt(n, 10)
}

func activityChars(n int64) string {
	if n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10) + " chars"
}

// activityRouteDocs documents this file's /api/v1 routes.
var activityRouteDocs = map[string]routeDoc{
	"GET /api/v1/tasks/{id}/activity": {
		summary:   "List a task's agent activity, newest first",
		responses: map[int]any{http.StatusOK: model.TaskActivityResponse{}},
		params:    model.TaskActivityParams{},
	},
	"GET /api/v1/tasks/{id}/activity/events": {
		summary:             "Follow a task's agent activity as server-sent events; each message's data is one row",
		responses:           map[int]any{http.StatusOK: model.TaskActivityRow{}},
		params:              model.TaskActivityStreamParams{},
		responseContentType: "text/event-stream",
	},
}
