// setups.go serves the agent setup recommendation per task kind and takes the
// trials it rests on. The recommendation is computed in internal/setups on
// each read and never stored.
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// recordSetupTrials handles POST /api/v1/projects/{id}/setup-trials: write one
// batch of trials, all or none. Sending a batch again changes nothing.
func (s *server) recordSetupTrials(w http.ResponseWriter, r *http.Request) {
	var req model.SetupTrialsInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	res, err := s.st.RecordSetupTrials(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// getProjectSetups handles GET /api/v1/projects/{id}/setups: the recommended
// setup for each task kind an agent can claim, with its evidence.
func (s *server) getProjectSetups(w http.ResponseWriter, r *http.Request) {
	recs, err := s.st.SetupRecommendations(r.Context(), r.PathValue("id"))
	s.observeCostRead(readSetups, err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, recs)
}

// setupRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var setupRouteDocs = map[string]routeDoc{
	"POST /api/v1/projects/{id}/setup-trials": {
		summary: "Record a batch of agent setup trials",
		request: model.SetupTrialsInput{},
		responses: map[int]any{
			http.StatusOK:       model.SetupTrialsResult{},
			http.StatusNotFound: model.ErrorResponse{},
		},
	},
	"GET /api/v1/projects/{id}/setups": {
		summary: "Get the recommended agent setup for each task kind",
		responses: map[int]any{
			http.StatusOK:       model.SetupRecommendations{},
			http.StatusNotFound: model.ErrorResponse{},
		},
	},
}
