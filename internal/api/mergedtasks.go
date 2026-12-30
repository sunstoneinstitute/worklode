// mergedtasks.go serves what each merged task cost and how well it held up.
package api

import (
	"net/http"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getMergedTasks handles
// GET /api/v1/projects/{id}/merged-tasks?from=&to=&split=: the project's merged
// tasks with their cost, the setups that did the work and their quality, plus
// totals per kind.
func (s *server) getMergedTasks(w http.ResponseWriter, r *http.Request) {
	var p model.MergedTasksParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	var opts store.MergedTasksOpts
	for _, d := range []struct {
		name, value string
		dst         *time.Time
	}{{"from", p.From, &opts.From}, {"to", p.To, &opts.To}, {"split", p.Split, &opts.Split}} {
		day, err := parseDay(d.name, d.value)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		*d.dst = day
	}
	tasks, err := s.st.MergedTasks(r.Context(), r.PathValue("id"), opts)
	s.observeCostRead(readMergedTasks, err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

// mergedtaskRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var mergedtaskRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/merged-tasks": {
		summary: "List a project's merged tasks with their cost and quality",
		params:  model.MergedTasksParams{},
		responses: map[int]any{
			http.StatusOK:         model.MergedTasks{},
			http.StatusBadRequest: model.ErrorResponse{},
			http.StatusNotFound:   model.ErrorResponse{},
		},
	},
}
