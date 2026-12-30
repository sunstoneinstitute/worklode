package setups

import "math"

// z95 is the one-sided 95% point of the normal distribution.
const z95 = 1.6448536269514722

// score is Tango's score statistic for a paired difference of proportions
// (Statistics in Medicine 17, 1998). worse and better count the tasks where
// the compared setup did worse or better than the baseline, out of n shared
// tasks, and delta is the difference in pass rate being tested. The statistic
// is z95 or more when the true difference is above delta with 95% confidence.
//
// Agresti and Min's adjusted Wald interval is simpler and was tried first. It
// is too generous where it matters most here: with no disagreement at all it
// clears a 10 point limit after 15 tasks, and a setup that really passes 10
// points less gets there one time in five. The score interval needs 25 tasks
// and stays near the 5% it promises; TestWronglyAcceptedShare holds it to that.
//
// A task run several times contributes the difference of its two pass rates, a
// share instead of a whole count. That keeps the task the unit of evidence:
// ten replays of one task are not ten tasks.
func score(worse, better, n, delta float64) float64 {
	if n == 0 {
		return 0
	}
	// q is the likeliest share of "worse" pairs when the difference is delta.
	b := (worse+better)*(1-delta) - 2*worse*delta - 2*(n-worse-better)*delta
	c := worse * delta * (1 - delta)
	q := (b + math.Sqrt(math.Max(b*b+8*n*c, 0))) / (4 * n)
	q = math.Max(q, math.Max(0, -delta))

	diff := better - worse - n*delta
	variance := n * (2*q + delta*(1-delta))
	if variance < 1e-12 {
		// No spread: every pair agrees and delta is the observed difference,
		// or delta is an end of the scale. Nothing is shown either way unless
		// the difference is not zero.
		if math.Abs(diff) < 1e-9 {
			return 0
		}
		return math.Copysign(math.Inf(1), diff)
	}
	return diff / math.Sqrt(variance)
}

// lowerBound is the one-sided 95% lower bound of the difference in pass rate:
// the largest delta that score still rules out. It is -1 when n is 0.
func lowerBound(worse, better, n float64) float64 {
	if n == 0 {
		return -1
	}
	lo, hi := -1.0, (better-worse)/n
	if score(worse, better, n, lo+1e-9) < z95 {
		return -1
	}
	for range 60 {
		mid := (lo + hi) / 2
		if score(worse, better, n, mid) >= z95 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// settledAt is the number of shared tasks at which the verdict against margin
// would be settled, either way, if further tasks went like the n so far. With
// no tasks yet it assumes full agreement, the soonest case. ok is false when
// maxProjected tasks would not do.
func settledAt(worse, better, n, margin float64) (total int, ok bool) {
	var worseShare, betterShare float64
	if n > 0 {
		worseShare, betterShare = worse/n, better/n
	}
	for m := int(n) + 1; m <= maxProjected; m++ {
		size := float64(m)
		if math.Abs(score(worseShare*size, betterShare*size, size, -margin)) >= z95 {
			return m, true
		}
	}
	return 0, false
}
