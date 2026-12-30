package rates

import (
	"math"
	"math/big"
	"slices"
	"testing"
)

func TestMicrosRoundsOnceHalfUp(t *testing.T) {
	r := Rates{Input: 1, CacheWrite5m: 1, CacheWrite1h: 1, CacheRead: 1, Output: 1}
	// Five classes of 100,000 tokens at one micro per million: half a micro in
	// all. Rounding per class would give zero.
	fifth := int64(100_000)
	half := Tokens{Input: fifth, CacheWrite5m: fifth, CacheWrite1h: fifth, CacheRead: fifth, Output: fifth}
	if got := r.Micros(half); got.Int64() != 1 {
		t.Errorf("Micros(half) = %s, want 1", got)
	}
	half.Output--
	if got := r.Micros(half); got.Int64() != 0 {
		t.Errorf("Micros(just under half) = %s, want 0", got)
	}
}

func TestExactDoesNotOverflow(t *testing.T) {
	r := Rates{Output: math.MaxInt64}
	want := new(big.Int).Mul(big.NewInt(math.MaxInt64), big.NewInt(math.MaxInt64))
	if got := r.Exact(Tokens{Output: math.MaxInt64}); got.Cmp(want) != 0 {
		t.Errorf("Exact = %s, want %s", got, want)
	}
}

func TestNames(t *testing.T) {
	for model, want := range map[string][]string{
		"":                 nil,
		"m-1":              {"m-1"},
		"m-1-20260101":     {"m-1-20260101", "m-1"},
		"m-1-2026010":      {"m-1-2026010"},
		"m-1-20260101-eu":  {"m-1-20260101-eu"},
		"20260101":         {"20260101"},
		"m-20260101-extra": {"m-20260101-extra"},
	} {
		if got := Names(model); !slices.Equal(got, want) {
			t.Errorf("Names(%q) = %q, want %q", model, got, want)
		}
	}
}
