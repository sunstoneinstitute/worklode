package model

import "time"

// ModelPrice is what one model costs at one speed from EffectiveFrom on, in
// micro-units of Currency per million tokens. A rate holds until the next one
// for the same model and speed starts.
type ModelPrice struct {
	Model              string    `json:"model"`
	Speed              string    `json:"speed"` // standard | fast
	EffectiveFrom      time.Time `json:"effective_from"`
	Currency           string    `json:"currency"`
	InputMicros        int64     `json:"input_micros"`
	CacheWrite5mMicros int64     `json:"cache_write_5m_micros"`
	CacheWrite1hMicros int64     `json:"cache_write_1h_micros"`
	CacheReadMicros    int64     `json:"cache_read_micros"`
	OutputMicros       int64     `json:"output_micros"`
}

// ModelPriceListResponse is GET /api/v1/model-prices: every rate in force
// today, and those filed for a later day. A model that is not in it has no
// price, which is not the same as costing nothing.
type ModelPriceListResponse struct {
	Prices []ModelPrice `json:"prices"`
}
