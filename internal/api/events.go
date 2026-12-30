package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func toEventJSON(e store.Event) model.Event {
	return model.Event{
		ID:         e.ID,
		Source:     e.Source,
		ExternalID: e.ExternalID,
		Type:       e.Type,
		Payload:    json.RawMessage(e.Payload),
		ReceivedAt: e.ReceivedAt,
	}
}

// visibleEvents is event log visibility (WL-RULE-1918): the events of an
// attributed batch that sub may read, with their attributions, in order. A
// subject holding permEventReadAll reads every event. Any other subject reads
// an event only when it holds the permission eventEntityPerms names for the
// event's entity kind, and an idea event only when the ideas predicate admits
// the idea, checked in one query for the batch. An unattributed event names
// no entity, so it is withheld; an event naming a renamed rule's old ref is
// one.
func (s *server) visibleEvents(ctx context.Context, sub Subject, events []store.Event, attrs []model.EventAttribution) ([]store.Event, []model.EventAttribution, error) {
	if Decide(Request{Subject: sub, Permission: permEventReadAll}).Allowed {
		return events, attrs, nil
	}
	may := func(a model.EventAttribution) bool {
		perm, ok := eventEntityPerms[a.Kind]
		return ok && Decide(Request{Subject: sub, Permission: perm}).Allowed
	}
	var ideaIDs []string
	for _, a := range attrs {
		if a.Kind == model.EventEntityIdea && may(a) {
			ideaIDs = append(ideaIDs, a.ID)
		}
	}
	ideas, err := s.st.VisibleIdeas(ctx, sub.ActorID, ideaIDs)
	if err != nil {
		return nil, nil, err
	}
	var outEvents []store.Event
	var outAttrs []model.EventAttribution
	for i, a := range attrs {
		if may(a) && (a.Kind != model.EventEntityIdea || ideas[a.ID]) {
			outEvents, outAttrs = append(outEvents, events[i]), append(outAttrs, a)
		}
	}
	return outEvents, outAttrs, nil
}

func toEventSubscriberJSON(st store.EventSubscriberStatus) model.EventSubscriberStatus {
	return model.EventSubscriberStatus{
		Name:            st.Name,
		LastReadOffset:  st.LastRead,
		LastAckedOffset: st.LastAcked,
		Lag:             st.Lag,
		HolderPID:       st.HolderPID,
		UpdatedAt:       st.UpdatedAt,
	}
}

// eventScanFactor bounds one GET /api/v1/events request to examining this
// many times its limit (WL-REQ-1921), so a long run of events the caller may
// not read cannot make one request scan the whole log.
const eventScanFactor = 10

// listEvents handles GET /api/v1/events?type=&since=&after=&limit=&latest=. Any
// authenticated actor may read it (permEventRead), and each page holds only
// the events the caller may read (WL-RULE-1918). It pages on next_after
// (WL-REQ-1921).
func (s *server) listEvents(w http.ResponseWriter, r *http.Request) {
	var p model.EventListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Latest && p.After != 0 {
		writeErr(w, http.StatusUnprocessableEntity, "latest reads the newest page: it cannot be combined with after")
		return
	}
	f := store.EventFilter{Type: p.Type, After: p.After}
	if p.Since != "" {
		t, err := time.Parse(time.RFC3339, p.Since)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "invalid since: must be RFC3339")
			return
		}
		f.Since = t
	}
	// Limit is validated only when the caller actually supplied one: nil
	// means absent, and the store's default/cap applies.
	limit := store.MaxEventListLimit
	if p.Limit != nil {
		if *p.Limit < 1 {
			writeErr(w, http.StatusUnprocessableEntity, "invalid limit: must be a positive integer")
			return
		}
		limit = min(*p.Limit, store.MaxEventListLimit)
	}

	page := s.visibleEventPage
	if p.Latest {
		page = s.visibleLatestEventPage
	}
	out, attrs, next, err := page(r.Context(), subjectFrom(r), f, limit, eventScanFactor*limit)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.EventListResponse{Events: make([]model.Event, 0, len(out)), Attributions: append([]model.EventAttribution{}, attrs...), NextAfter: next}
	for _, e := range out {
		resp.Events = append(resp.Events, toEventJSON(e))
	}
	writeJSON(w, http.StatusOK, resp)
}

// visibleEventPage reads events matching f, from f.After on, and keeps the
// ones sub may read (visibleEvents) with their attributions until it holds
// limit of them, has examined budget events, or reaches the commit horizon.
// next is the id of
// the last event examined, 0 when it examined none; an event past the last
// one kept is not examined, so the next page starts at it.
func (s *server) visibleEventPage(ctx context.Context, sub Subject, f store.EventFilter, limit, budget int) (out []store.Event, outAttrs []model.EventAttribution, next int64, err error) {
	for budget > 0 && len(out) < limit {
		f.Limit = min(budget, store.MaxEventListLimit)
		page, err := s.st.ListEvents(ctx, f)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(page) == 0 {
			break
		}
		attrs, err := s.st.AttributeEvents(ctx, page)
		if err != nil {
			return nil, nil, 0, err
		}
		shown, shownAttrs, err := s.visibleEvents(ctx, sub, page, attrs)
		if err != nil {
			return nil, nil, 0, err
		}
		examined := page
		if room := limit - len(out); len(shown) > room {
			shown, shownAttrs = shown[:room], shownAttrs[:room]
			last := shown[room-1].ID
			for i, e := range page {
				if e.ID == last {
					examined = page[:i+1]
					break
				}
			}
		}
		out, outAttrs = append(out, shown...), append(outAttrs, shownAttrs...)
		next = examined[len(examined)-1].ID
		budget -= len(examined)
		f.After = next
		if len(page) < f.Limit {
			break // short page: reached the horizon
		}
	}
	return out, outAttrs, next, nil
}

// visibleLatestEventPage is visibleEventPage from the newest event down: it
// keeps the newest limit events sub may read, within the same examination
// budget (WL-RULE-1918), and returns them oldest first. next is the id of the
// newest event examined, the head, even when it is hidden from sub.
func (s *server) visibleLatestEventPage(ctx context.Context, sub Subject, f store.EventFilter, limit, budget int) (out []store.Event, outAttrs []model.EventAttribution, next int64, err error) {
	f.Latest = true
	for budget > 0 && len(out) < limit {
		f.Limit = min(budget, store.MaxEventListLimit)
		page, err := s.st.ListEvents(ctx, f)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(page) == 0 {
			break
		}
		if next == 0 {
			next = page[0].ID
		}
		attrs, err := s.st.AttributeEvents(ctx, page)
		if err != nil {
			return nil, nil, 0, err
		}
		shown, shownAttrs, err := s.visibleEvents(ctx, sub, page, attrs)
		if err != nil {
			return nil, nil, 0, err
		}
		examined := page
		if room := limit - len(out); len(shown) > room {
			shown, shownAttrs = shown[:room], shownAttrs[:room]
			last := shown[room-1].ID
			for i, e := range page {
				if e.ID == last {
					examined = page[:i+1]
					break
				}
			}
		}
		out, outAttrs = append(out, shown...), append(outAttrs, shownAttrs...)
		budget -= len(examined)
		f.Before = examined[len(examined)-1].ID
		if len(page) < f.Limit {
			break // short page: reached the oldest event
		}
	}
	slices.Reverse(out)
	slices.Reverse(outAttrs)
	return out, outAttrs, next, nil
}

// listEventSubscribers handles GET /api/v1/event-subscribers. Any
// authenticated actor may read it (permEventRead).
func (s *server) listEventSubscribers(w http.ResponseWriter, r *http.Request) {
	statuses, err := s.st.EventSubscriberStatuses(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	out := make([]model.EventSubscriberStatus, 0, len(statuses))
	for _, st := range statuses {
		out = append(out, toEventSubscriberJSON(st))
	}
	writeJSON(w, http.StatusOK, model.EventSubscriberListResponse{Subscribers: out})
}

// seekEventSubscriber handles POST /api/v1/event-subscribers/{name}/seek:
// an admin correction of consumer state (permEventAdmin), moving both
// offsets to the given position. Deliberately not wrapped in RecordEvent —
// nothing derives from subscriber offsets, and logging offset moves into the
// log they index would be noise.
func (s *server) seekEventSubscriber(w http.ResponseWriter, r *http.Request) {
	var req model.EventSubscriberSeekRequest
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.To < 0 {
		writeErr(w, http.StatusUnprocessableEntity, "to must not be negative")
		return
	}
	name := r.PathValue("name")

	if err := s.st.SeekEventSubscriber(r.Context(), name, req.To); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.observeEventSubscriberSeek(name)

	statuses, err := s.st.EventSubscriberStatuses(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	for _, st := range statuses {
		if st.Name == name {
			writeJSON(w, http.StatusOK, toEventSubscriberJSON(st))
			return
		}
	}
	// SeekEventSubscriber just proved the row exists; this would mean it was
	// deleted between the two calls, which nothing in this codebase does.
	s.mapStoreErr(w, store.ErrNotFound)
}

// eventRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var eventRouteDocs = map[string]routeDoc{
	"GET /api/v1/events": {
		summary:   "List recorded events",
		responses: map[int]any{http.StatusOK: model.EventListResponse{}, http.StatusServiceUnavailable: model.ErrorResponse{}},
		params:    model.EventListParams{},
	},
	"GET /api/v1/event-subscribers": {
		summary:   "List event subscriber consumer offsets",
		responses: map[int]any{http.StatusOK: model.EventSubscriberListResponse{}},
	},
	"POST /api/v1/event-subscribers/{name}/seek": {
		summary:   "Move an event subscriber's offsets to a given position",
		request:   model.EventSubscriberSeekRequest{},
		responses: map[int]any{http.StatusOK: model.EventSubscriberStatus{}},
	},
}
