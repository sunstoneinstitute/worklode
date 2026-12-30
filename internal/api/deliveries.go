// deliveries.go serves the Deliveries page's one read, GET
// /api/v1/deliverables: every project's deliverables with the state reported
// about each (WL-RULE-121), where the newest report says it is, and its review
// state (WL-REQ-1913).
package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// deliveryStates are the state filter's values.
var deliveryStates = append([]string{model.DeliveryDeclared}, model.ArtifactStates...)

// listDeliveries handles GET /api/v1/deliverables.
func (s *server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	var p model.DeliveryListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.State != "" && !slices.Contains(deliveryStates, p.State) {
		writeErr(w, http.StatusUnprocessableEntity, "invalid state: must be one of "+strings.Join(deliveryStates, ", "))
		return
	}
	items, err := s.st.ListDeliveries(r.Context(), p)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	for i := range items {
		items[i].ReportedURL = webLink(items[i].ReportedURL)
	}
	s.observeDeliveryList(p, len(items))
	writeJSON(w, http.StatusOK, model.DeliveryListResponse{Deliveries: items, States: deliveryStates})
}

// deliveryListFilters and deliveryListOutcomes bound
// worklode_delivery_lists_total's two labels.
var (
	deliveryListFilters  = []string{"none", "project", "state", "both"}
	deliveryListOutcomes = []string{"entries", "empty"}
)

// observeDeliveryList counts one served list of n deliverables. Nil-safe.
func (s *server) observeDeliveryList(p model.DeliveryListParams, n int) {
	if s.deliveryLists == nil {
		return
	}
	filter, outcome := "none", "entries"
	switch {
	case p.Project != "" && p.State != "":
		filter = "both"
	case p.Project != "":
		filter = "project"
	case p.State != "":
		filter = "state"
	}
	if n == 0 {
		outcome = "empty"
	}
	s.deliveryLists.WithLabelValues(filter, outcome).Inc()
}

// deliveryRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var deliveryRouteDocs = map[string]routeDoc{
	"GET /api/v1/deliverables": {
		summary: "List every project's deliverables, with their reported state, where they are and their review state",
		params:  model.DeliveryListParams{},
		responses: map[int]any{
			http.StatusOK:                  model.DeliveryListResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
}
