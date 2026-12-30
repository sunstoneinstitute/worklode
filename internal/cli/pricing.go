package cli

import (
	"context"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ModelPrices calls GET /api/v1/model-prices: the rates in force today and
// those filed for a later day.
func (c *Client) ModelPrices(ctx context.Context) ([]model.ModelPrice, error) {
	resp, _, err := doJSON[model.ModelPriceListResponse](ctx, c,
		http.MethodGet, "/api/v1/model-prices", nil, "model prices")
	return resp.Prices, err
}
