package meter

import (
	"encoding/json"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

// Answer adds up what one answer of the model costs, for a program that reports
// its usage itself and is not behind a Meter. It reads the provider's usage
// objects the way the meter does. The zero value is an answer without any.
type Answer struct {
	Model string
	r     report
}

// Add takes in the next usage object of the answer. The counts are cumulative.
func (a *Answer) Add(usage json.RawMessage) { a.r.merge(readUsage(usage)) }

// Tokens is what the answer has used so far, and at which speed.
func (a *Answer) Tokens() (rates.Tokens, string) {
	speed := a.r.speed
	if speed == "" {
		speed = rates.Standard
	}
	return a.r.billed(cacheWrite1h), speed
}

// Micros is the answer's list price in millionths of a USD, rounded up. unknown
// is not empty when a part of it has no price that is known.
func (a *Answer) Micros(prices Prices, day time.Time) (micros int64, unknown string) {
	cost, unknown := a.r.price(prices, a.Model, cacheWrite1h, day)
	return cost.micros(), unknown
}
