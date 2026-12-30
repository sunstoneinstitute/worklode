package api

// Task activity: the Claude Code log records of one task, read from
// ClickHouse's otel_logs on request (WL-REQ-1234). Nothing is stored here.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// activityEvents is the events the card shows (WL-REQ-1234) and, for each, the
// only attributes the query reads (WL-REQ-1235). Body, prompt text, tool
// content and user.* are never selected.
var activityEvents = []struct {
	name  string // event.name, which carries no claude_code. prefix
	attrs []string
}{
	{"user_prompt", []string{"command_name"}},
	{"subagent_completed", []string{"agent_type", "total_tool_uses", "duration_ms", "total_tokens"}},
	{"skill_activated", []string{"skill.name"}},
	{"compaction", []string{"trigger", "pre_tokens", "post_tokens"}},
	{"tool_decision", []string{"tool_name", "source"}},
	{"permission_mode_changed", []string{"from_mode", "to_mode"}},
	{"api_retries_exhausted", []string{"status_code", "total_attempts"}},
}

const (
	// activityPageSize is the most rows one read may carry: a page of the log,
	// or one poll of a stream (WL-REQ-1237).
	activityPageSize = 200
	// activityRetention is how long ClickStack keeps a log record. A window
	// that closed before it holds nothing, so it is not asked about.
	activityRetention = 30 * 24 * time.Hour
	// activityReadTimeout bounds one read of the log, and activityPeekTimeout
	// the question whether there is any, which the whole task page waits for.
	activityReadTimeout = 10 * time.Second
	activityPeekTimeout = 2 * time.Second
)

// activityQuery selects the records of a set of session windows. The inner
// SELECT reads only allowlisted keys, chosen per event. h identifies a record
// together with its timestamp, so grouping on both shows a record exported
// twice once.
var activityQuery = func() string {
	names, keys := make([]string, len(activityEvents)), make([]string, 0, 2*len(activityEvents))
	for i, e := range activityEvents {
		names[i] = "'" + e.name + "'"
		keys = append(keys, "event = '"+e.name+"', ['"+strings.Join(e.attrs, "', '")+"']")
	}
	return `
SELECT toUnixTimestamp64Nano(ts), toString(h), sid, service, event, attrs
FROM (
  SELECT Timestamp AS ts,
         toUnixTimestamp64Nano(Timestamp) AS ns,
         ServiceName AS service,
         LogAttributes['event.name'] AS event,
         if(LogAttributes['session.id'] != '', LogAttributes['session.id'], ResourceAttributes['session.id']) AS sid,
         toJSONString(mapSort(mapFilter((k, v) -> has(multiIf(` + strings.Join(keys, ", ") + `, emptyArrayString()), k), LogAttributes))) AS attrs,
         cityHash64(sid, service, event, attrs, LogAttributes['event.sequence']) AS h
    FROM otel_logs
   WHERE Timestamp >= fromUnixTimestamp64Nano({lo:Int64})
     AND Timestamp <= fromUnixTimestamp64Nano({hi:Int64})
     AND event IN (` + strings.Join(names, ", ") + `)
     AND (event != 'tool_decision' OR LogAttributes['decision'] = 'reject')
     AND arrayExists((s, f, t) -> s = sid AND ns >= toInt64(f) AND ns < toInt64(t),
                     {sids:Array(String)}, {froms:Array(String)}, {tos:Array(String)})
     AND (ns, h) > ({after_ns:Int64}, toUInt64({after_id:String}))
     AND ({before_ns:Int64} = 0 OR (ns, h) < ({before_ns:Int64}, toUInt64({before_id:String})))
)
GROUP BY ts, h, sid, service, event, attrs`
}()

// activityCursor is a record's place in the log: its timestamp, then its
// identity among records of that nanosecond (WL-REQ-1732). The zero cursor is
// before every record.
type activityCursor struct {
	ns int64
	id uint64
}

// String is the row id clients see. Both halves are padded to their longest,
// so ids compare as text in the order of the log.
func (c activityCursor) String() string {
	return fmt.Sprintf("%019d-%020d", c.ns, c.id)
}

// parseActivityCursor reads String's form, or "" and "0" for the zero cursor.
func parseActivityCursor(v string) (activityCursor, bool) {
	if v == "" || v == "0" {
		return activityCursor{}, true
	}
	ns, id, ok := strings.Cut(v, "-")
	n, err1 := strconv.ParseInt(ns, 10, 64)
	i, err2 := strconv.ParseUint(id, 10, 64)
	return activityCursor{n, i}, ok && err1 == nil && err2 == nil && n >= 0
}

// activityRecord is one log record attributed to a task.
type activityRecord struct {
	cursor  activityCursor
	session string
	agent   string
	actor   string
	event   string
	attrs   map[string]string
}

// activitySpan is the part of a log to read: the records after one cursor and
// before another, each open when zero. Newest first, unless oldestFirst.
type activitySpan struct {
	after, before activityCursor
	oldestFirst   bool
}

// readActivity returns up to limit records of the windows in the span.
func (s *server) readActivity(ctx context.Context, windows []store.SessionWindow, span activitySpan, limit int) ([]activityRecord, error) {
	now := s.now()
	cutoff := now.Add(-activityRetention)
	var sids, froms, tos []string
	var lo, hi time.Time
	for _, w := range windows {
		from, to := w.From, w.To
		if to.IsZero() {
			to = now
		}
		if from.Before(cutoff) {
			from = cutoff
		}
		if !from.Before(to) {
			continue
		}
		sids = append(sids, w.Session)
		froms = append(froms, strconv.FormatInt(from.UnixNano(), 10))
		tos = append(tos, strconv.FormatInt(to.UnixNano(), 10))
		if lo.IsZero() || from.Before(lo) {
			lo = from
		}
		if to.After(hi) {
			hi = to
		}
	}
	if len(sids) == 0 {
		return nil, nil
	}
	if at := time.Unix(0, span.after.ns); at.After(lo) {
		lo = at
	}
	if at := time.Unix(0, span.before.ns); span.before.ns > 0 && at.Before(hi) {
		hi = at
	}

	order := " ORDER BY ts DESC, h DESC"
	if span.oldestFirst {
		order = " ORDER BY ts, h"
	}
	var out []activityRecord
	err := s.clickhouse.Reader("activity", s.clickhouseMetrics).Query(ctx,
		activityQuery+order+" LIMIT "+strconv.Itoa(limit),
		clickhouse.Params{
			"lo": lo, "hi": hi, "sids": sids, "froms": froms, "tos": tos,
			"after_ns": span.after.ns, "after_id": strconv.FormatUint(span.after.id, 10),
			"before_ns": span.before.ns, "before_id": strconv.FormatUint(span.before.id, 10),
		},
		func(row clickhouse.Row) error {
			var ns int64
			var id, sid, service, event, attrs string
			if err := row.Scan(&ns, &id, &sid, &service, &event, &attrs); err != nil {
				return err
			}
			rec := activityRecord{session: sid, agent: activityAgent(service), event: event}
			rec.cursor.ns = ns
			var err error
			if rec.cursor.id, err = strconv.ParseUint(id, 10, 64); err != nil {
				return fmt.Errorf("activity record id %q: %w", id, err)
			}
			if err := json.Unmarshal([]byte(attrs), &rec.attrs); err != nil {
				return fmt.Errorf("activity attributes: %w", err)
			}
			at := time.Unix(0, ns)
			for _, w := range windows {
				if w.Session == sid && !at.Before(w.From) && (w.To.IsZero() || at.Before(w.To)) {
					rec.actor = w.Actor
					break
				}
			}
			out = append(out, rec)
			return nil
		})
	return out, err
}

// hasActivity says whether the task page shows the Activity card: when the task
// has rows or a running session (WL-REQ-1237). With no ClickHouse there is
// none. A ClickHouse that fails leaves the card to say so, and the rest of the
// page alone (WL-REQ-1234); the error is the store's.
func (s *server) hasActivity(ctx context.Context, taskID string, running bool) (bool, error) {
	if !s.clickhouse.Configured() {
		return false, nil
	}
	if running {
		return true, nil
	}
	windows, err := s.st.TaskSessionWindows(ctx, taskID)
	if err != nil {
		return false, err
	}
	qctx, cancel := context.WithTimeout(ctx, activityPeekTimeout)
	defer cancel()
	records, err := s.readActivity(qctx, windows, activitySpan{}, 1)
	if err != nil {
		s.log.Warn("task activity: read failed", "task", taskID, "err", err)
		return true, nil
	}
	return len(records) > 0, nil
}

// taskActivity handles GET /api/v1/tasks/{id}/activity: one page of a task's
// activity log, newest first. next_before pages back to the log's start.
func (s *server) taskActivity(w http.ResponseWriter, r *http.Request) {
	var p model.TaskActivityParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	before, ok := parseActivityCursor(p.Before)
	if !ok || p.Limit < 0 || p.Limit > activityPageSize {
		writeErr(w, http.StatusUnprocessableEntity,
			fmt.Sprintf("before must be an activity row's id, and limit must be 1 to %d", activityPageSize))
		return
	}
	limit := cmp.Or(p.Limit, activityPageSize)
	t, err := s.st.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.TaskActivityResponse{Activity: []model.TaskActivityRow{}}
	if !s.clickhouse.Configured() {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	windows, err := s.st.TaskSessionWindows(r.Context(), t.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), activityReadTimeout)
	defer cancel()
	// One row more than the page says whether another page follows.
	records, err := s.readActivity(ctx, windows, activitySpan{before: before}, limit+1)
	if err != nil {
		s.log.Warn("task activity: read failed", "task", t.ID, "err", err)
		writeErr(w, http.StatusBadGateway, "activity could not be read from ClickHouse")
		return
	}
	if len(records) > limit {
		records = records[:limit]
		resp.NextBefore = records[limit-1].cursor.String()
	}
	for _, rec := range records {
		resp.Activity = append(resp.Activity, activityRow(rec))
	}
	writeJSON(w, http.StatusOK, resp)
}

// activityAgent maps a resource service.name onto the agent values of
// WL-REQ-288. An absent name is claude-code; an unknown one is other.
func activityAgent(service string) string {
	switch service {
	case "", "claude", "claude-code":
		return "claude-code"
	default:
		return model.NormalizeAgent(service)
	}
}

// activityRow maps one record to the row a person reads. Everything a row shows
// is derived here, so the page and the stream cannot word one event two ways.
func activityRow(r activityRecord) model.TaskActivityRow {
	return model.TaskActivityRow{
		ID:      r.cursor.String(),
		At:      time.Unix(0, r.cursor.ns).UTC(),
		Event:   r.event,
		Summary: activitySummary(r.event, r.attrs),
		Session: r.session,
		Agent:   r.agent,
		Actor:   r.actor,
	}
}

// activitySummary is the one line a row shows beside its event name, built
// from the allowlisted attributes alone (WL-REQ-1237). An absent attribute
// adds nothing rather than a zero.
func activitySummary(event string, attrs map[string]string) string {
	var parts []string
	add := func(key, unit string) {
		if v := attrs[key]; v != "" {
			parts = append(parts, v+unit)
		}
	}
	// arrow joins a before and an after value, or shows the one there is.
	arrow := func(from, to, unit string) {
		v := slices.DeleteFunc([]string{attrs[from], attrs[to]}, func(s string) bool { return s == "" })
		if len(v) > 0 {
			parts = append(parts, strings.Join(v, " → ")+unit)
		}
	}
	switch event {
	case "user_prompt":
		add("command_name", "")
	case "subagent_completed":
		add("agent_type", "")
		add("total_tool_uses", " tool calls")
		if ms, err := strconv.ParseInt(attrs["duration_ms"], 10, 64); err == nil {
			if d := activityDuration(ms); d != "" {
				parts = append(parts, d)
			}
		}
		add("total_tokens", " tokens")
	case "skill_activated":
		add("skill.name", "")
	case "compaction":
		add("trigger", "")
		arrow("pre_tokens", "post_tokens", " tokens")
	case "tool_decision":
		add("tool_name", "")
		parts = append(parts, "rejected")
		add("source", "")
	case "permission_mode_changed":
		arrow("from_mode", "to_mode", "")
	case "api_retries_exhausted":
		add("status_code", "")
		add("total_attempts", " attempts")
	}
	return strings.ToValidUTF8(strings.Join(parts, " "), string(utf8.RuneError))
}

// activityDuration writes a duration in whole milliseconds under a second and
// in seconds, to one decimal, above it.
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

// streamTaskActivity handles GET /api/v1/tasks/{id}/activity/events: one
// task's activity followed live (WL-REQ-1732). Each message's id is the row's
// id and its data the row, the shape the list answers with, so a client that
// reads the list and then follows from its newest id misses nothing. It polls
// ClickHouse, resumes from Last-Event-ID and sends heartbeats while idle. A
// ClickHouse failure keeps the stream open and the polling going. Every poll
// checks the subject again and ends the stream of one that may no longer read
// it (WL-RULE-1918). An unknown task is a 404, not an endless empty stream.
func (s *server) streamTaskActivity(w http.ResponseWriter, r *http.Request) {
	var p model.TaskActivityStreamParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	t, err := s.st.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// Last-Event-ID wins: it is where this client actually stopped. With no
	// cursor at all the follow starts at the newest record.
	given := cmp.Or(r.Header.Get("Last-Event-ID"), p.After)
	cursor, ok := parseActivityCursor(given)
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, "invalid cursor: must be an activity row's id or 0")
		return
	}
	atHead := given == ""
	if !s.clickhouse.Configured() {
		w.WriteHeader(http.StatusNoContent) // tells EventSource not to reconnect
		return
	}

	ctx, rc, stop, ok := s.beginStream(w, r, "activity event stream")
	if !ok {
		return
	}
	s.observeActivityStreamOpen()
	defer s.observeActivityStreamClose()
	defer stop()

	ticker := time.NewTicker(streamPoll())
	defer ticker.Stop()
	lastWrite := time.Now()
	failing := false

	for {
		if _, err := s.reauthenticate(ctx, r); err != nil {
			s.streamEnd(ctx, "re-authenticate", err)
			return
		}
		// The windows are read on every poll: a claim or a new session adds one.
		windows, err := s.st.TaskSessionWindows(ctx, t.ID)
		if err != nil {
			s.streamEnd(ctx, "list session windows", err)
			return
		}
		var records []activityRecord
		if atHead {
			records, err = s.readActivity(ctx, windows, activitySpan{}, 1)
			if err == nil {
				atHead = false
				if len(records) > 0 {
					cursor, records = records[0].cursor, nil
				}
			}
		} else {
			records, err = s.readActivity(ctx, windows, activitySpan{after: cursor, oldestFirst: true}, activityPageSize)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if !failing {
				s.log.Warn("activity event stream: read failed, still polling", "task", t.ID, "err", err)
			}
			records = nil // the next poll reads them again from the same cursor
		}
		failing = err != nil

		switch {
		case len(records) > 0:
			for _, rec := range records {
				if err := writeActivityFrame(w, activityRow(rec)); err != nil {
					if errors.Is(err, errEncodeEvent) {
						s.log.Error("activity event stream: encoding a row failed", "cursor", rec.cursor, "err", err)
					}
					return
				}
				cursor = rec.cursor
			}
			if err := rc.Flush(); err != nil {
				return
			}
			s.observeActivityStreamFrames(len(records))
			lastWrite = time.Now()
		case time.Since(lastWrite) >= streamHeartbeat():
			// An SSE comment, ignored by clients: it keeps a proxy from
			// dropping an idle follow.
			if _, err := w.Write([]byte(":\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
			lastWrite = time.Now()
		}

		if len(records) == activityPageSize {
			continue // behind: drain at query speed rather than one page a tick
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// writeActivityFrame writes one row as an SSE message. JSON escapes every line
// break, so the row is always one data: line.
func writeActivityFrame(w io.Writer, row model.TaskActivityRow) error {
	data, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("%w %s: %w", errEncodeEvent, row.ID, err)
	}
	_, err = fmt.Fprintf(w, "id: %s\nevent: activity\ndata: %s\n\n", row.ID, data)
	return err
}

// activityRouteDocs documents this file's /api/v1 routes.
var activityRouteDocs = map[string]routeDoc{
	"GET /api/v1/tasks/{id}/activity": {
		summary: "List a task's agent activity, newest first",
		responses: map[int]any{http.StatusOK: model.TaskActivityResponse{},
			http.StatusBadGateway: model.ErrorResponse{}},
		params: model.TaskActivityParams{},
	},
	"GET /api/v1/tasks/{id}/activity/events": {
		summary:             "Follow a task's agent activity as server-sent events; each message's data is one row",
		responses:           map[int]any{http.StatusOK: model.TaskActivityRow{}, http.StatusNoContent: nil},
		params:              model.TaskActivityStreamParams{},
		responseContentType: "text/event-stream",
	},
}
