// Package rates is the arithmetic of what a model call costs: token classes,
// rates and speeds. internal/store prices recorded usage with it, and
// internal/runner/meter prices a call before and after it is made. Both must
// come to the same amount, so neither has its own copy. The rates themselves
// are data and live elsewhere.
package rates

import (
	"math/big"
	"regexp"
)

// Tokens is one turn's tokens split by how they are billed. A vendor
// prices these classes at rates that differ by up to 20x, so a total is not a
// substitute for the breakdown:
//
//   - Input is the uncached remainder of the prompt only — NOT the prompt
//     size. The full prompt is Input + CacheWrite5m + CacheWrite1h + CacheRead.
//   - CacheWrite5m / CacheWrite1h are prompt prefix written to cache, billed
//     above base input (1.25x and 2x by current vendor convention) and split
//     because the two TTLs cost differently.
//   - CacheRead is prefix served from cache at a fraction of base input
//     (0.1x). It dominates volume in a long agentic session, so dropping it
//     loses most of the input bill and counting it as plain input overstates
//     that bill tenfold.
//   - Output is never cached. Last turn's output re-enters the next turn's
//     prompt and is cached there, so its tail is billed as CacheRead.
type Tokens struct {
	Input        int64
	CacheWrite5m int64
	CacheWrite1h int64
	CacheRead    int64
	Output       int64
}

// Total is every billed token, for coverage reporting. It is not a quantity
// anything can be priced from.
func (t Tokens) Total() int64 { return t.Prompt() + t.Output }

// Prompt is the length of the whole prompt, cached or not.
func (t Tokens) Prompt() int64 {
	return t.Input + t.CacheWrite5m + t.CacheWrite1h + t.CacheRead
}

// Add accumulates other into t.
func (t *Tokens) Add(other Tokens) {
	t.Input += other.Input
	t.CacheWrite5m += other.CacheWrite5m
	t.CacheWrite1h += other.CacheWrite1h
	t.CacheRead += other.CacheRead
	t.Output += other.Output
}

// Rates are one model's prices, in micro-units of a currency per million
// tokens. Integers: cost arithmetic stays exact and never touches a float.
type Rates struct {
	Input        int64
	CacheWrite5m int64
	CacheWrite1h int64
	CacheRead    int64
	Output       int64
}

// perMillion is the divisor implied by rates being quoted per million tokens.
var perMillion = big.NewInt(1_000_000)

// Exact is what t costs at r, in millionths of a micro-unit. Nothing is
// rounded.
func (r Rates) Exact(t Tokens) *big.Int {
	sum := new(big.Int)
	scratch := new(big.Int)
	add := func(tokens, micros int64) {
		sum.Add(sum, scratch.Mul(big.NewInt(tokens), big.NewInt(micros)))
	}
	add(t.Input, r.Input)
	add(t.CacheWrite5m, r.CacheWrite5m)
	add(t.CacheWrite1h, r.CacheWrite1h)
	add(t.CacheRead, r.CacheRead)
	add(t.Output, r.Output)
	return sum
}

// Micros is what t costs at r in whole micro-units. The five products are
// summed before the single divide, so the result is rounded once (half up)
// rather than once per class. Tokens and rates are never negative, so no
// negative-half case exists.
func (r Rates) Micros(t Tokens) *big.Int {
	sum := r.Exact(t)
	sum.Add(sum, big.NewInt(500_000))
	return sum.Quo(sum, perMillion)
}

// Standard and Fast are the billing SKUs a model can run under. Fast mode is
// priced separately, not derived from standard.
const (
	Standard = "standard"
	Fast     = "fast"
)

// datedSuffix matches the -YYYYMMDD snapshot suffix a vendor appends to a
// pinned model id.
var datedSuffix = regexp.MustCompile(`-\d{8}$`)

// Names are the ids a model's price can be filed under, best first. Prices are
// filed against the alias, so a snapshot id falls back to it rather than
// reading as unpriced.
func Names(model string) []string {
	if model == "" {
		return nil
	}
	if alias := datedSuffix.ReplaceAllString(model, ""); alias != model {
		return []string{model, alias}
	}
	return []string{model}
}
