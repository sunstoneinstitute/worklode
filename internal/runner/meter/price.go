package meter

import (
	"math"
	"math/big"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

// pico counts millionths of a micro-US-dollar. Tokens times a rate in micros
// per million tokens is a whole number of them, so the meter adds up exactly
// what calls cost and rounds only when it reports.
type pico int64

const (
	picoPerMicro = 1_000_000
	maxPico      = pico(math.MaxInt64)
)

// micros rounds up, so a report never says less than was spent.
func (p pico) micros() int64 {
	n := int64(p) / picoPerMicro
	if int64(p)%picoPerMicro != 0 {
		n++
	}
	return n
}

// plus stops at the largest amount instead of wrapping around to a small one.
func (p pico) plus(q pico) pico {
	if p > maxPico-q {
		return maxPico
	}
	return p + q
}

func toPico(n *big.Int) pico {
	if !n.IsInt64() {
		return maxPico
	}
	return pico(n.Int64())
}

// Price is what one model costs at one speed from one day on.
type Price struct {
	Model string
	Speed string // rates.Standard or rates.Fast
	From  time.Time
	Rates rates.Rates
	// LongAbove is the prompt length in tokens above which the whole request
	// pays Long. 0 means that the price does not depend on the length.
	LongAbove int64
	Long      rates.Rates
}

// Prices looks up the price in force on a day. A model without a price is
// refused, never taken for free.
type Prices interface {
	Price(model, speed string, day time.Time) (Price, bool)
}

// PriceList is a fixed list of prices, looked up the way internal/store looks
// up model_prices: the model's own id first, then the id without its date
// suffix, and of those the newest that is in force.
type PriceList []Price

func (l PriceList) Price(model, speed string, day time.Time) (Price, bool) {
	for _, name := range rates.Names(model) {
		var best *Price
		for i, p := range l {
			if p.Model == name && p.Speed == speed && !p.From.After(day) && (best == nil || p.From.After(best.From)) {
				best = &l[i]
			}
		}
		if best != nil {
			return *best, true
		}
	}
	return Price{}, false
}

// usOnlyPercent is what a request costs that may only run in the United
// States, in percent of the normal price. It covers every token class.
const usOnlyPercent = 110

// cost is what t costs at p, exactly. Only the surcharge can need rounding,
// and rounds up.
func (p Price) cost(t rates.Tokens, usOnly bool) pico {
	r := p.Rates
	if p.LongAbove > 0 && t.Prompt() > p.LongAbove {
		r = p.Long
	}
	n := r.Exact(t)
	if usOnly {
		n.Mul(n, big.NewInt(usOnlyPercent))
		n.Add(n, big.NewInt(99))
		n.Quo(n, big.NewInt(100))
	}
	return toPico(n)
}

// inputClass is the dearest way a request allows its prompt to be billed.
type inputClass int

const (
	noCacheWrite inputClass = iota
	cacheWrite5m
	cacheWrite1h
)

// worst is the most that a request of at most prompt input tokens and output
// output tokens can cost at p.
func (p Price) worst(prompt, output int64, class inputClass, usOnly bool) pico {
	most := func(r rates.Rates) pico {
		in := max(r.Input, r.CacheRead)
		if class >= cacheWrite5m {
			in = max(in, r.CacheWrite5m)
		}
		if class >= cacheWrite1h {
			in = max(in, r.CacheWrite1h)
		}
		flat := Price{Rates: rates.Rates{Input: in, Output: r.Output}}
		return flat.cost(rates.Tokens{Input: prompt, Output: output}, usOnly)
	}
	cost := most(p.Rates)
	if p.LongAbove > 0 && prompt > p.LongAbove {
		cost = max(cost, most(p.Long))
	}
	return cost
}
