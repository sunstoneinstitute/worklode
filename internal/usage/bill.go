package usage

import (
	"math"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// destination is where a record bills: a task, through the agent_sessions row
// of its lease, or a project's overhead when rowID is 0.
type destination struct {
	rowID     int64
	projectID string
}

// bill turns one session's records of day d into the usage to store. It adds
// their tokens to tokens by attribution. A record with no lease and no mapped
// repository is only counted there.
func bill(d time.Time, sessionID string, records []record, requests map[requestKey]map[string]requestTokens,
	windows []store.SessionWindow, projects map[string]string, tokens map[string]int64) store.SessionUsage {
	u := store.SessionUsage{SessionID: sessionID, Agent: records[0].agent, Days: []time.Time{d},
		Tasks: map[int64][]store.SessionUsageBucket{}, Overhead: map[string][]store.SessionUsageBucket{}}

	type key struct {
		destination
		labels
	}
	sums := map[key]classTokens{}
	// Claude Code names a speed only when it is not the standard one. Once a
	// record of a model and source names one, the others are standard; until
	// then it is an agent too old to say, and the requests decide.
	named := map[requestKey]bool{}
	for _, r := range records {
		if r.speed != "" {
			named[requestKey{r.model, r.source}] = true
		}
	}
	for _, r := range records {
		var to destination
		attribution := unattributed
		if sessionID != "" {
			at := middle(r.start, r.at)
			if i := slices.IndexFunc(windows, func(w store.SessionWindow) bool { return w.Contains(at) }); i >= 0 {
				to.rowID, attribution = windows[i].RowID, attributedTask
			} else if p := projects[r.repo]; p != "" {
				to.projectID, attribution = p, attributedOverhead
			}
		}
		tokens[attribution] += r.tokens.total()
		if attribution == unattributed || r.tokens.total() == 0 {
			continue
		}
		if r.speed == "" && named[requestKey{r.model, r.source}] {
			r.speed = store.SpeedStandard
		}
		k := key{to, r.labels}
		sum := sums[k]
		sum.add(r.tokens)
		sums[k] = sum
	}

	for k, sum := range sums {
		reqs := requests[requestKey{k.model, k.source}]
		parts := map[string]classTokens{k.speed: sum}
		if k.speed == "" {
			parts = splitSpeed(sum, reqs)
		}
		for speed, t := range parts {
			if t.total() == 0 {
				continue
			}
			write5m, write1h := splitWrites(t.cacheWrite, k.source, speed, reqs)
			b := store.SessionUsageBucket{Day: d, Model: k.model, Effort: k.effort, Speed: speed,
				Tokens: store.TokenCounts{Input: t.input, Output: t.output, CacheRead: t.cacheRead,
					CacheWrite5m: write5m, CacheWrite1h: write1h}}
			if k.rowID != 0 {
				u.Tasks[k.rowID] = append(u.Tasks[k.rowID], b)
			} else {
				u.Overhead[k.projectID] = append(u.Overhead[k.projectID], b)
			}
		}
	}
	return u
}

// middle is the moment a record is placed at. A counter point covers up to a
// minute, so one that spans a claim or a release goes to the side that holds
// most of it.
func middle(start, at time.Time) time.Time {
	if start.UnixNano() <= 0 || !start.Before(at) {
		return at
	}
	return start.Add(at.Sub(start) / 2)
}

// splitSpeed divides tokens of an unnamed speed as the requests' tokens of
// each class are divided. Without requests they are standard.
func splitSpeed(t classTokens, reqs map[string]requestTokens) map[string]classTokens {
	speeds := []string{store.SpeedStandard, store.SpeedFast}
	parts := make([]classTokens, len(speeds))
	for _, class := range []func(*classTokens) *int64{
		func(t *classTokens) *int64 { return &t.input },
		func(t *classTokens) *int64 { return &t.output },
		func(t *classTokens) *int64 { return &t.cacheRead },
		func(t *classTokens) *int64 { return &t.cacheWrite },
	} {
		weights := make([]int64, len(speeds))
		for i, s := range speeds {
			req := reqs[s].classTokens
			weights[i] = *class(&req)
		}
		for i, n := range share(*class(&t), weights) {
			*class(&parts[i]) = n
		}
	}
	return map[string]classTokens{speeds[0]: parts[0], speeds[1]: parts[1]}
}

// splitWrites divides cache writes between the five-minute and the one-hour
// TTL, which cost different amounts, as the requests' writes are divided.
// Without requests it follows Claude Code's default: one hour for the main
// conversation, five minutes for everything else.
func splitWrites(n int64, source, speed string, reqs map[string]requestTokens) (write5m, write1h int64) {
	req := reqs[speed]
	if req.write5m+req.write1h == 0 {
		for _, r := range reqs {
			req.write5m += r.write5m
			req.write1h += r.write1h
		}
	}
	weights := []int64{req.write5m, req.write1h}
	if req.write5m+req.write1h == 0 {
		if source == "subagent" || source == "auxiliary" {
			weights = []int64{1, 0}
		} else {
			weights = []int64{0, 1}
		}
	}
	parts := share(n, weights)
	return parts[0], parts[1]
}

// share divides n in proportion to weights. The parts add up to n. When every
// weight is 0 the first part takes it all.
func share(n int64, weights []int64) []int64 {
	out := make([]int64, len(weights))
	var total int64
	for _, w := range weights {
		total += w
	}
	if total == 0 {
		out[0] = n
		return out
	}
	var seen, given int64
	for i, w := range weights {
		seen += w
		upTo := int64(math.Round(float64(n) * (float64(seen) / float64(total))))
		out[i], given = upTo-given, upTo
	}
	return out
}
