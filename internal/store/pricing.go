package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

// TokenCounts is one turn's tokens split by how they are billed; see
// rates.Tokens for what each class means.
type TokenCounts = rates.Tokens

// SpeedStandard and SpeedFast are the billing SKUs a model can run under.
// Fast mode is priced separately, not derived from standard.
const (
	SpeedStandard = rates.Standard
	SpeedFast     = rates.Fast
)

// NormalizeSpeed maps an absent or unrecognized speed to the standard SKU.
// A vendor payload omits the field entirely on a standard turn.
func NormalizeSpeed(speed string) string {
	if speed == SpeedFast {
		return SpeedFast
	}
	return SpeedStandard
}

// ModelPrice is one model's rates, in micro-units of Currency per million
// tokens. Integers: cost arithmetic stays exact and never touches a float.
type ModelPrice struct {
	Model              string
	Speed              string
	EffectiveFrom      time.Time
	Currency           string
	InputMicros        int64
	CacheWrite5mMicros int64
	CacheWrite1hMicros int64
	CacheReadMicros    int64
	OutputMicros       int64
}

// Cost prices t at p, returning a decimal string with exactly six fractional
// digits — the precision of the numeric(12,6)/numeric(14,6) columns it lands
// in, and of a micro-unit of currency. The amount is rounded once, half up.
func (p ModelPrice) Cost(t TokenCounts) string {
	return formatMicros(rates.Rates{
		Input:        p.InputMicros,
		CacheWrite5m: p.CacheWrite5mMicros,
		CacheWrite1h: p.CacheWrite1hMicros,
		CacheRead:    p.CacheReadMicros,
		Output:       p.OutputMicros,
	}.Micros(t))
}

// formatMicros renders a whole number of micro-units as a decimal string with
// six fractional digits. Costs are never negative — tokens and rates are both
// non-negative by CHECK constraint — but the sign is handled rather than left
// to corrupt the padding, so this stays a correct decimal formatter for any
// caller that finds it.
func formatMicros(micros *big.Int) string {
	digits := micros.String()
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	if len(digits) <= 6 {
		return sign + "0." + strings.Repeat("0", 6-len(digits)) + digits
	}
	return sign + digits[:len(digits)-6] + "." + digits[len(digits)-6:]
}

// microAmount sums money exactly, as a whole number of micro-units. Adding
// decimal strings by way of float64 would drift: a third of a cent is not
// representable, and an agentic workload is thousands of small amounts.
// The zero value is a usable zero.
type microAmount struct {
	micros big.Int
}

// add folds in a decimal amount with at most six fractional digits — the shape
// Cost emits and numeric(_,6) returns.
func (m *microAmount) add(amount string) error {
	parsed, err := parseMicros(amount)
	if err != nil {
		return err
	}
	m.micros.Add(&m.micros, parsed)
	return nil
}

// String renders the running total in the same six-fraction-digit form as Cost.
func (m *microAmount) String() string { return formatMicros(&m.micros) }

// parseMicros converts a decimal string to whole micro-units. It accepts the
// forms Postgres numeric(_,6) and Cost produce; anything else is an error
// rather than a silent zero.
func parseMicros(amount string) (*big.Int, error) {
	trimmed := strings.TrimSpace(amount)
	if trimmed == "" {
		return nil, fmt.Errorf("amount is empty: %w", ErrInvalidInput)
	}
	whole, frac, _ := strings.Cut(trimmed, ".")
	if len(frac) > 6 {
		return nil, fmt.Errorf("amount %q has more than six fractional digits: %w", amount, ErrInvalidInput)
	}
	digits := whole + frac + strings.Repeat("0", 6-len(frac))
	n, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return nil, fmt.Errorf("amount %q is not a decimal number: %w", amount, ErrInvalidInput)
	}
	return n, nil
}

// queryer is the read surface shared by *sql.DB and *sql.Tx, so pricing can
// be looked up inside the transaction that records the usage it prices.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// modelPriceFor returns the rate in effect for model/speed on day, or nil if
// no rate is on file. A nil price is NOT a zero price: usage priced by it is
// recorded with a NULL amount and counted as unpriced, so an unknown model
// shows up as a coverage gap rather than as free work.
func modelPriceFor(ctx context.Context, q queryer, model, speed string, day time.Time) (*ModelPrice, error) {
	if model == "" {
		return nil, nil
	}
	speed = NormalizeSpeed(speed)
	for _, candidate := range rates.Names(model) {
		p, err := lookupModelPrice(ctx, q, candidate, speed, day)
		if err != nil {
			return nil, err
		}
		if p != nil {
			// Report the id we were asked about, not the alias we matched.
			p.Model = model
			return p, nil
		}
	}
	return nil, nil
}

func lookupModelPrice(ctx context.Context, q queryer, model, speed string, day time.Time) (*ModelPrice, error) {
	p := ModelPrice{Model: model, Speed: speed}
	err := q.QueryRowContext(ctx,
		`SELECT effective_from, currency, input_micros, cache_write_5m_micros,
		        cache_write_1h_micros, cache_read_micros, output_micros
		   FROM model_prices
		  WHERE model = $1 AND speed = $2 AND effective_from <= $3
		  ORDER BY effective_from DESC
		  LIMIT 1`,
		model, speed, day).
		Scan(&p.EffectiveFrom, &p.Currency, &p.InputMicros, &p.CacheWrite5mMicros,
			&p.CacheWrite1hMicros, &p.CacheReadMicros, &p.OutputMicros)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up price for %s/%s: %w", model, speed, err)
	}
	return &p, nil
}

// ModelPriceFor exposes the rate lookup for callers that want to price
// something without recording it.
func (s *Store) ModelPriceFor(ctx context.Context, model, speed string, day time.Time) (*ModelPrice, error) {
	return modelPriceFor(ctx, s.db, model, speed, day)
}

// UpsertModelPrice files a rate, replacing any row already on file for the
// same (model, speed, effective_from). Rates are operational data rather than
// code: correcting one, or filing a rate change ahead of its date, is a write
// here and needs no redeploy.
func (s *Store) UpsertModelPrice(ctx context.Context, p ModelPrice) error {
	speed := NormalizeSpeed(p.Speed)
	currency := p.Currency
	if currency == "" {
		currency = defaultCurrency
	}
	if !currencyRE.MatchString(currency) {
		return fmt.Errorf("currency %q is not an ISO 4217 code: %w", p.Currency, ErrInvalidInput)
	}
	if p.Model == "" {
		return fmt.Errorf("model is required: %w", ErrInvalidInput)
	}
	if p.EffectiveFrom.IsZero() {
		return fmt.Errorf("effective_from is required: %w", ErrInvalidInput)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO model_prices
		   (model, speed, effective_from, currency, input_micros,
		    cache_write_5m_micros, cache_write_1h_micros, cache_read_micros,
		    output_micros)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (model, speed, effective_from) DO UPDATE SET
		    currency              = EXCLUDED.currency,
		    input_micros          = EXCLUDED.input_micros,
		    cache_write_5m_micros = EXCLUDED.cache_write_5m_micros,
		    cache_write_1h_micros = EXCLUDED.cache_write_1h_micros,
		    cache_read_micros     = EXCLUDED.cache_read_micros,
		    output_micros         = EXCLUDED.output_micros`,
		p.Model, speed, p.EffectiveFrom.UTC(), currency, p.InputMicros,
		p.CacheWrite5mMicros, p.CacheWrite1hMicros, p.CacheReadMicros, p.OutputMicros)
	if err != nil {
		return fmt.Errorf("upsert price for %s/%s: %w", p.Model, speed, err)
	}
	return nil
}

// ModelPricesFrom returns every rate in force on day or later, one row per
// model, speed and first day. The later ones are there for work that goes on
// past the day they start.
func (s *Store) ModelPricesFrom(ctx context.Context, day time.Time) ([]ModelPrice, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT model, speed, effective_from, currency, input_micros, cache_write_5m_micros,
		        cache_write_1h_micros, cache_read_micros, output_micros
		   FROM model_prices p
		  WHERE NOT EXISTS (SELECT 1 FROM model_prices n
		                     WHERE n.model = p.model AND n.speed = p.speed
		                       AND n.effective_from > p.effective_from AND n.effective_from <= $1::date)
		  ORDER BY model, speed, effective_from`, day.UTC())
	if err != nil {
		return nil, fmt.Errorf("model prices: %w", err)
	}
	return collectRows(rows, "model prices", func(r rowScanner) (ModelPrice, error) {
		var p ModelPrice
		err := r.Scan(&p.Model, &p.Speed, &p.EffectiveFrom, &p.Currency, &p.InputMicros, &p.CacheWrite5mMicros,
			&p.CacheWrite1hMicros, &p.CacheReadMicros, &p.OutputMicros)
		return p, err
	})
}
