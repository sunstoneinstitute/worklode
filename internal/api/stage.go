// stage.go serves a project's derived stage and its lead's two acts on it:
// confirming the next stage and closing the project (WL-REQ-1602).
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func (s *server) getProjectStage(w http.ResponseWriter, r *http.Request) { notBuilt(w) }
func (s *server) enterStage(w http.ResponseWriter, r *http.Request)      { notBuilt(w) }
func (s *server) closeProject(w http.ResponseWriter, r *http.Request)    { notBuilt(w) }

// stageRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var stageRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/stage": {
		summary:   "Read where an investigation stands and what its lead may do next",
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
	"POST /api/v1/projects/{id}/stage": {
		summary:   "Enter a stage (the project lead only)",
		request:   model.EnterStageInput{},
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
	"POST /api/v1/projects/{id}/close": {
		summary:   "Close the project and its Crew (the project lead only)",
		request:   model.CloseProjectInput{},
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
}
