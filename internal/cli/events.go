package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ListEvents calls GET /api/v1/events.
func (c *Client) ListEvents(ctx context.Context, p model.EventListParams) (model.EventListResponse, []byte, error) {
	return doJSON[model.EventListResponse](ctx, c, http.MethodGet, withParams("/api/v1/events", p), nil, "event list")
}

// maxSSELine caps one line of the stream. An event's payload is a webhook
// body, which can legitimately be large, so this is generous — but it is a
// bound, because a server that never sends a newline must not grow the
// client's buffer without limit.
const maxSSELine = 4 << 20

// maxAPIErrBody caps how much of a refused stream's body is read for its
// error message. do reads whole bodies because they are bounded responses;
// this one is a stream, and a refusal is a small JSON object.
const maxAPIErrBody = 64 << 10

// ErrStreamEnded reports that the server closed the stream. A follow is meant
// to last, so this is never success — and because reconnecting is not
// implemented yet, it is the only thing that tells a caller its view of the
// log has stopped advancing. Without it a server restart is indistinguishable
// from a clean stop.
var ErrStreamEnded = errors.New("event stream closed by the server")

// StreamEvents follows GET /api/v1/events/stream, calling fn once per frame
// until the context is cancelled (returning the context's error), the server
// closes the stream (ErrStreamEnded), or fn returns an error (returned
// unchanged, so a caller can stop cleanly).
//
// A dropped connection is returned, not retried: reconnecting means deciding
// what to do about the gap. ResumeEvents is the reconnect.
func (c *Client) StreamEvents(ctx context.Context, p model.EventStreamParams, fn func(model.EventStreamFrame) error) error {
	return c.streamEvents(ctx, p, "", fn)
}

// ResumeEvents is StreamEvents reconnecting after lastEventID, sent as the
// Last-Event-ID header (WL-REQ-1917). The local event bus resumes with it
// (WL-REQ-1922).
func (c *Client) ResumeEvents(ctx context.Context, p model.EventStreamParams, lastEventID int64, fn func(model.EventStreamFrame) error) error {
	return c.streamEvents(ctx, p, strconv.FormatInt(lastEventID, 10), fn)
}

func (c *Client) streamEvents(ctx context.Context, p model.EventStreamParams, lastEventID string, fn func(model.EventStreamFrame) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+withParams("/api/v1/events/stream", p), nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	// c.http caps every request at 30s, which is a correct default for a
	// request/response call and fatal for one meant to stay open. The context
	// is what ends this one.
	resp, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return fmt.Errorf("GET /api/v1/events/stream: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrBody))
		return apiError(resp.StatusCode, body)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), maxSSELine)
	var data []byte
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			// End of one message. id: and event: are deliberately not kept:
			// both are also fields of the JSON, and one parse is better than
			// two that can disagree.
			if len(data) == 0 {
				continue
			}
			var e model.EventStreamFrame
			if err := json.Unmarshal(data, &e); err != nil {
				return fmt.Errorf("decode streamed event %q: %w", data, err)
			}
			data = data[:0]
			if err := fn(e); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
			// Comment line: the server's heartbeat.
		case strings.HasPrefix(line, "data:"):
			// The spec joins repeated data: lines with a newline, which is
			// how a value containing one is transmitted at all. The server
			// emits a single line per message today, so this is latent —
			// but a parser that concatenates instead would corrupt the first
			// message that isn't, silently.
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:"))...)
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read event stream: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrStreamEnded
}

// EventSubscribers calls GET /api/v1/event-subscribers.
func (c *Client) EventSubscribers(ctx context.Context) (model.EventSubscriberListResponse, []byte, error) {
	return doJSON[model.EventSubscriberListResponse](ctx, c, http.MethodGet, "/api/v1/event-subscribers", nil, "event subscriber list")
}

// SeekEventSubscriber calls POST /api/v1/event-subscribers/{name}/seek,
// moving both of the subscriber's offsets to to — an admin correction of
// consumer state (WL-REQ-182), safe only because handlers are idempotent.
func (c *Client) SeekEventSubscriber(ctx context.Context, name string, to int64) (model.EventSubscriberStatus, []byte, error) {
	return doJSON[model.EventSubscriberStatus](ctx, c, http.MethodPost, "/api/v1/event-subscribers/"+url.PathEscape(name)+"/seek", model.EventSubscriberSeekRequest{To: to}, "event subscriber status")
}

// EventTable prints one row per event, newest last (WL-REQ-182): id, received
// time, source, type, external id. The `lode event tail` view.
func EventTable(w io.Writer, events []model.Event) {
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "ID\tRECEIVED\tSOURCE\tTYPE\tEXTERNAL_ID")
	for _, e := range events {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", e.ID, LocalTime(e.ReceivedAt), e.Source, e.Type, eventIdentity(e))
	}
	tw.Flush()
}

// eventStreamRowFmt lays out one `lode event tail --follow` row. Fixed
// widths rather than a tabwriter: a stream has no complete row set to
// measure, and re-measuring per row would make the columns jitter as events
// arrive.
const eventStreamRowFmt = "%-8v  %-20v  %-10v  %-28v  %v\n"

// EventStreamHeader prints the follow view's column header, once.
func EventStreamHeader(w io.Writer) {
	fmt.Fprintf(w, eventStreamRowFmt, "ID", "RECEIVED", "SOURCE", "TYPE", "EXTERNAL_ID")
}

// EventStreamRow prints one streamed event in EventTable's column order.
func EventStreamRow(w io.Writer, e model.Event) {
	fmt.Fprintf(w, eventStreamRowFmt, e.ID, LocalTime(e.ReceivedAt), e.Source, e.Type, eventIdentity(e))
}

// eventIdentity is the event's external id, or for an event about a project's
// workflow what happened: that id says nothing a reader could use, and --json
// has it.
func eventIdentity(e model.Event) string {
	if e.Type != "wl:AutomationFired" && e.Type != "project.workflows_set" {
		return e.ExternalID
	}
	var payload map[string]any
	if json.Unmarshal(e.Payload, &payload) != nil {
		return e.ExternalID
	}
	str := func(key string) string { v, _ := payload[key].(string); return dash(v) }
	if e.Type == "project.workflows_set" {
		return fmt.Sprintf("workflow of project %s, by %s", str("project"), str("actor"))
	}
	return fmt.Sprintf("%s: %s -> %s, by automation %q",
		str("task"), str("wl:fromState"), str("wl:toState"), str("wl:automationName"))
}

// EventSubscriberTable prints one row per subscriber: name, offsets, lag,
// lock holder pid (- when unheld), last updated. The `lode event
// subscribers` view.
func EventSubscriberTable(w io.Writer, subs []model.EventSubscriberStatus) {
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "NAME\tREAD\tACKED\tLAG\tHOLDER\tUPDATED")
	for _, s := range subs {
		holder := "-"
		if s.HolderPID != 0 {
			holder = strconv.FormatInt(s.HolderPID, 10)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\n",
			s.Name, s.LastReadOffset, s.LastAckedOffset, s.Lag, holder, LocalTime(s.UpdatedAt))
	}
	tw.Flush()
}
