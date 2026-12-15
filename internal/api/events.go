package api

import (
	"context"
	"encoding/json"
	"net/http"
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

// listEvents handles GET /api/v1/events?type=&since=&after=&limit=. Any
// authenticated actor may read it (permEventRead).
func (s *server) listEvents(w http.ResponseWriter, r *http.Request) {
	var p model.EventListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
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
	// means absent (server default/cap applies), so a bare GET keeps
	// meaning "no limit", not "invalid limit".
	if p.Limit != nil {
		if *p.Limit < 1 {
			writeErr(w, http.StatusUnprocessableEntity, "invalid limit: must be a positive integer")
			return
		}
		f.Limit = *p.Limit
	}

	events, err := s.st.ListEvents(r.Context(), f)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	out := make([]model.Event, 0, len(events))
	for _, e := range events {
		out = append(out, toEventJSON(e))
	}
	writeJSON(w, http.StatusOK, model.EventListResponse{Events: out})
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
		responses: map[int]any{http.StatusOK: model.EventListResponse{}},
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
