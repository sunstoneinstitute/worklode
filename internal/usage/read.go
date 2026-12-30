package usage

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// record is one row of token_points: a point of Claude Code's token counter,
// or one class of the tokens of a completed Codex response.
type record struct {
	agent string
	repo  string // owner/name, "" when the record names none
	// start and at bound the interval the tokens were used in.
	start, at time.Time
	labels
	tokens classTokens
}

// labels are the parts of a record that survive summing.
type labels struct {
	model, effort string
	speed         string // "" when the record names none
	source        string // main, subagent or auxiliary, "" when unknown
}

// classTokens are tokens by the class they are billed at. cacheWrite is not
// yet split by TTL.
type classTokens struct {
	input, output, cacheRead, cacheWrite int64
}

func (t *classTokens) add(o classTokens) {
	t.input += o.input
	t.output += o.output
	t.cacheRead += o.cacheRead
	t.cacheWrite += o.cacheWrite
}

func (t classTokens) total() int64 { return t.input + t.output + t.cacheRead + t.cacheWrite }

const (
	agentClaude  = "claude-code"
	unknownModel = "unknown"
)

// inDay bounds a query to the UTC day {from} to {to}.
const inDay = "at >= fromUnixTimestamp64Nano({from:Int64}) AND at < fromUnixTimestamp64Nano({to:Int64})"

func dayParams(d time.Time) clickhouse.Params {
	return clickhouse.Params{"from": d, "to": d.Add(day)}
}

// pointsQuery reads the day's token counts. FINAL counts a point that an
// exporter sent twice once.
const pointsQuery = `
SELECT session, service, repo, toUnixTimestamp64Nano(started), toUnixTimestamp64Nano(at),
       model, effort, speed, source, class, delta, tokens
  FROM token_points FINAL
 WHERE ` + inDay + `
 ORDER BY session, at`

// records are one UTC day's.
type records struct {
	// bySession is keyed by session id, "" for records that name none.
	bySession map[string][]record
	// ignored counts the records that could not be used, by reason.
	ignored map[string]int
}

func readRecords(ctx context.Context, ch *clickhouse.Client, d time.Time) (records, error) {
	out := records{bySession: map[string][]record{}, ignored: map[string]int{}}
	err := ch.Query(ctx, pointsQuery, dayParams(d), func(row clickhouse.Row) error {
		var session, service, class string
		var delta bool
		var n int64
		var r record
		if err := row.Scan(&session, &service, &r.repo, &r.start, &r.at,
			&r.model, &r.effort, &r.speed, &r.source, &class, &delta, &n); err != nil {
			return err
		}
		if !delta {
			// A cumulative point repeats everything before it. Claude Code
			// exports deltas by default; summing totals would multiply them.
			out.ignored["not a delta"]++
			return nil
		}
		switch class {
		case "input":
			r.tokens.input = n
		case "output":
			r.tokens.output = n
		case "cacheRead":
			r.tokens.cacheRead = n
		case "cacheCreation":
			r.tokens.cacheWrite = n
		default:
			out.ignored["unknown token type"]++
			return nil
		}
		if r.speed != "" {
			r.speed = store.NormalizeSpeed(r.speed)
		}
		r.agent, r.model = agentOf(service), cmp.Or(r.model, unknownModel)
		out.bySession[session] = append(out.bySession[session], r)
		return nil
	})
	if err != nil {
		return records{}, fmt.Errorf("read token points of %s: %w", d.Format(time.DateOnly), err)
	}
	return out, nil
}

// requestKey is what a session's requests and its counter points have in
// common.
type requestKey struct{ model, source string }

// requestTokens are the tokens of the requests of one key and speed.
type requestTokens struct {
	classTokens
	write5m, write1h int64
}

// requestsQuery sums the day's requests to the model. They say what the token
// counts do not: the TTL of a cache write, and the speed.
const requestsQuery = `
SELECT session, model, source, speed, sum(input), sum(output), sum(cache_read), sum(cache_write), sum(write_5m), sum(write_1h)
  FROM requests FINAL
 WHERE ` + inDay + `
 GROUP BY session, model, source, speed`

// readRequests returns the day's requests by session, key and speed.
func readRequests(ctx context.Context, ch *clickhouse.Client, d time.Time) (map[string]map[requestKey]map[string]requestTokens, error) {
	out := map[string]map[requestKey]map[string]requestTokens{}
	err := ch.Query(ctx, requestsQuery, dayParams(d), func(row clickhouse.Row) error {
		var session, speed string
		var k requestKey
		var t requestTokens
		if err := row.Scan(&session, &k.model, &k.source, &speed,
			&t.input, &t.output, &t.cacheRead, &t.cacheWrite, &t.write5m, &t.write1h); err != nil {
			return err
		}
		k.model = cmp.Or(k.model, unknownModel)
		if out[session] == nil {
			out[session] = map[requestKey]map[string]requestTokens{}
		}
		if out[session][k] == nil {
			out[session][k] = map[string]requestTokens{}
		}
		speed = store.NormalizeSpeed(speed) // the event says "normal" or "fast"
		sum := out[session][k][speed]
		sum.add(t.classTokens)
		sum.write5m += t.write5m
		sum.write1h += t.write1h
		out[session][k][speed] = sum
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read API requests of %s: %w", d.Format(time.DateOnly), err)
	}
	return out, nil
}

// agentOf turns a point's service name into an agent id. An operator can have
// changed Claude Code's, so an unknown one is Claude Code too.
func agentOf(service string) string {
	if service != "" && model.AgentKnown(service) {
		return service
	}
	return agentClaude
}
