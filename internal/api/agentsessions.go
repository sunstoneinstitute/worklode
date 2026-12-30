package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// touchAgentSession handles POST /api/v1/tasks/{id}/agent-session: record
// that an agent session is working the task, or heartbeat an existing one.
// Only the lease holder may report; a non-holder gets 404, the same
// probe-resistant answer as renew.
func (s *server) touchAgentSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.AgentSessionInput
	if err := readSessionJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID := actorIDFrom(r)

	sess, err := s.st.TouchAgentSession(r.Context(), id, actorID,
		req.Agent, req.AgentVersion, req.SessionID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

// readSessionJSON reads an optional session report and ignores fields it does
// not know. Released clients still send the token counts that sessions once
// reported, and refusing those bodies would lose the session.
func readSessionJSON(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAPIBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

// endAgentSession handles POST /api/v1/tasks/{id}/agent-session/end: close
// the caller's open session. Same holder policy as touchAgentSession (404 for
// a non-holder or an unknown task), and an already-closed or unknown session
// is also a 404.
func (s *server) endAgentSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EndAgentSessionInput
	if err := readSessionJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID := actorIDFrom(r)

	if err := s.st.EndAgentSession(r.Context(), id, actorID, req.Agent, req.SessionID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentsessionRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var agentsessionRouteDocs = map[string]routeDoc{
	"POST /api/v1/tasks/{id}/agent-session": {
		summary:   "Report or heartbeat the lease holder's agent session",
		request:   model.AgentSessionInput{},
		responses: map[int]any{http.StatusOK: model.AgentSession{}},
	},
	"POST /api/v1/tasks/{id}/agent-session/end": {
		summary:   "Close the caller's agent session on a task",
		request:   model.EndAgentSessionInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
}
