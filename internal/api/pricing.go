package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// listModelPrices handles GET /api/v1/model-prices. The meter of an
// unattended run prices each model call with it, so the rates live in one
// place, model_prices.
func (s *server) listModelPrices(w http.ResponseWriter, r *http.Request) {
	prices, err := s.st.ModelPricesFrom(r.Context(), s.st.Now())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	out := make([]model.ModelPrice, len(prices))
	for i, p := range prices {
		out[i] = model.ModelPrice(p)
	}
	writeJSON(w, http.StatusOK, model.ModelPriceListResponse{Prices: out})
}

// pricingRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var pricingRouteDocs = map[string]routeDoc{
	"GET /api/v1/model-prices": {
		summary:   "List the model prices in force today and those filed for a later day",
		responses: map[int]any{http.StatusOK: model.ModelPriceListResponse{}},
	},
}
