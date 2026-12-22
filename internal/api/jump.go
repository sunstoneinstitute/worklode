// jump.go serves the jump box's completions (WL-REQ-1246).
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func (s *server) jump(w http.ResponseWriter, r *http.Request) {
	var p model.JumpParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	stage, entries, err := s.st.Jump(r.Context(), actorIDFrom(r), p.Q)
	if err != nil {
		s.observeJump(stage, "error")
		s.mapStoreErr(w, err)
		return
	}
	outcome := "ok"
	if len(entries) == 0 {
		outcome = "empty"
	}
	s.observeJump(stage, outcome)
	writeJSON(w, http.StatusOK, model.JumpResponse{Entries: entries})
}

// jumpRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var jumpRouteDocs = map[string]routeDoc{
	"GET /api/v1/jump": {
		summary:   "Complete a reference typed into the jump box",
		responses: map[int]any{http.StatusOK: model.JumpResponse{}},
		params:    model.JumpParams{},
	},
}
