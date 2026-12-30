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

// record is the tokens one telemetry record reports: a point of Claude Code's
// token counter, or one completed response of Codex.
type record struct {
	agent string
	repo  string // owner/name, "" when the record names none
	// start and at bound the interval a counter point covers. start is zero
	// for a record of one moment.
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
	agentCodex   = "codex"
	unknownModel = "unknown"
)

// attr is a SQL expression for a record's attribute name in the map column
// attrs, or in the resource's attributes when the record has none
// (WL-REQ-1730).
func attr(attrs, name string) string {
	return fmt.Sprintf("if(%[1]s['%[2]s'] != '', %[1]s['%[2]s'], ResourceAttributes['%[2]s'])", attrs, name)
}

// repoExpr is a SQL expression for owner/name, "" unless both are set.
func repoExpr(attrs string) string {
	owner, name := attr(attrs, "vcs.owner.name"), attr(attrs, "vcs.repository.name")
	return fmt.Sprintf("if(%[1]s != '' AND %[2]s != '', concat(%[1]s, '/', %[2]s), '')", owner, name)
}

// inDay bounds a query on column to the UTC day {from} to {to}.
func inDay(column string) string {
	return column + " >= fromUnixTimestamp64Nano({from:Int64}) AND " + column + " < fromUnixTimestamp64Nano({to:Int64})"
}

func dayParams(d time.Time) clickhouse.Params {
	return clickhouse.Params{"from": d, "to": d.Add(day)}
}

// pointsQuery reads the points of Claude Code's token counter. An exporter
// that retries sends a point again, so a point is one combination of all its
// attributes, its session and its interval. Two points that differ in any
// attribute, for example skill.name, are two points.
var pointsQuery = `
SELECT session, any(ServiceName), any(` + repoExpr("Attributes") + `),
       toUnixTimestamp64Nano(StartTimeUnix), toUnixTimestamp64Nano(TimeUnix),
       attrs['model'], attrs['effort'], attrs['speed'], attrs['query_source'], attrs['type'],
       any(AggregationTemporality) = 1, toInt64(round(max(Value)))
  FROM otel_metrics_sum
 WHERE MetricName = 'claude_code.token.usage' AND ` + inDay("TimeUnix") + `
 GROUP BY mapSort(Attributes) AS attrs, ` + attr("Attributes", "session.id") + ` AS session, StartTimeUnix, TimeUnix
 ORDER BY session, TimeUnix`

// codexQuery reads Codex's completed-response records. Codex exports no token
// counter with a session on it. The names come from Codex's published
// telemetry reference: no real Codex record has been checked against them.
// The service name is tested first because otel_logs holds every service's
// logs, and reading all their attributes costs far more.
var codexQuery = `
SELECT if(session != '', session, attrs['conversation.id']), any(` + repoExpr("LogAttributes") + `),
       toUnixTimestamp64Nano(Timestamp), attrs['model'],
       toInt64OrZero(attrs['input_token_count']), toInt64OrZero(attrs['cached_token_count']),
       toInt64OrZero(attrs['output_token_count'])
  FROM otel_logs
 WHERE positionCaseInsensitive(ServiceName, 'codex') > 0
   AND LogAttributes['event.name'] = 'codex.sse_event' AND LogAttributes['event.kind'] = 'response.completed'
   AND ` + inDay("Timestamp") + `
 GROUP BY mapSort(LogAttributes) AS attrs, ` + attr("LogAttributes", "session.id") + ` AS session, Timestamp
 ORDER BY session, Timestamp`

// records are one UTC day's.
type records struct {
	// bySession is keyed by session id, "" for records that name none.
	bySession map[string][]record
	// services are the service names of the counter points.
	services map[string]bool
	// ignored counts the records that could not be used, by reason.
	ignored map[string]int
}

func readRecords(ctx context.Context, ch *clickhouse.Client, d time.Time) (records, error) {
	out := records{bySession: map[string][]record{}, services: map[string]bool{}, ignored: map[string]int{}}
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
		out.services[service] = true
		out.bySession[session] = append(out.bySession[session], r)
		return nil
	})
	if err != nil {
		return records{}, fmt.Errorf("read token points of %s: %w", d.Format(time.DateOnly), err)
	}
	err = ch.Query(ctx, codexQuery, dayParams(d), func(row clickhouse.Row) error {
		var session string
		var input, cached int64
		r := record{agent: agentCodex}
		if err := row.Scan(&session, &r.repo, &r.at, &r.model, &input, &cached, &r.tokens.output); err != nil {
			return err
		}
		// Codex's input count includes the cached part, and its output count
		// includes reasoning_token_count.
		r.tokens.input, r.tokens.cacheRead = max(input-cached, 0), cached
		r.model, r.speed = cmp.Or(r.model, unknownModel), store.SpeedStandard
		out.bySession[session] = append(out.bySession[session], r)
		return nil
	})
	if err != nil {
		return records{}, fmt.Errorf("read Codex responses of %s: %w", d.Format(time.DateOnly), err)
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

// requestsQuery sums the day's api_request events. They say what the counter
// does not: the TTL of a cache write, and the speed. The counter names a
// request's source in three words, the event in detail.
var requestsQuery = `
SELECT session, model, source, speed, sum(input), sum(output), sum(cache_read), sum(cache_write), sum(write_5m), sum(write_1h)
  FROM (
    SELECT ` + attr("LogAttributes", "session.id") + ` AS session,
           LogAttributes['request_id'] AS request,
           if(request != '', request, toString(cityHash64(Timestamp, LogAttributes))) AS id,
           any(LogAttributes['model']) AS model,
           any(LogAttributes['query_source']) AS detail,
           multiIf(detail = '', '', detail = 'main' OR detail = 'sdk' OR startsWith(detail, 'repl_main_thread'), 'main',
                   detail = 'subagent' OR startsWith(detail, 'agent:'), 'subagent', 'auxiliary') AS source,
           any(LogAttributes['speed']) AS speed,
           toInt64OrZero(any(LogAttributes['input_tokens'])) AS input,
           toInt64OrZero(any(LogAttributes['output_tokens'])) AS output,
           toInt64OrZero(any(LogAttributes['cache_read_tokens'])) AS cache_read,
           toInt64OrZero(any(LogAttributes['cache_creation_tokens'])) AS cache_write,
           toInt64OrZero(any(LogAttributes['cache_creation_5m_tokens'])) AS write_5m,
           toInt64OrZero(any(LogAttributes['cache_creation_1h_tokens'])) AS write_1h
      FROM otel_logs
     WHERE ServiceName IN {services:Array(String)} AND LogAttributes['event.name'] = 'api_request' AND ` + inDay("Timestamp") + `
     GROUP BY session, request, id)
 GROUP BY session, model, source, speed`

// readRequests returns the requests services made on the day, by session, key
// and speed.
func readRequests(ctx context.Context, ch *clickhouse.Client, d time.Time, services []string) (map[string]map[requestKey]map[string]requestTokens, error) {
	out := map[string]map[requestKey]map[string]requestTokens{}
	params := dayParams(d)
	params["services"] = services
	err := ch.Query(ctx, requestsQuery, params, func(row clickhouse.Row) error {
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

// agentOf turns the service.name of Claude Code's counter into an agent id. An
// operator can have changed the name, so an unknown one is Claude Code too.
func agentOf(service string) string {
	if service != "" && model.AgentKnown(service) {
		return service
	}
	return agentClaude
}
