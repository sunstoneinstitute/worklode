package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"
)

// SessionUsageBucket is one session's tokens for one day, on one model, at one
// billing speed. A session is not a single bucket: it routinely spans midnight
// and routinely mixes models — a main loop on one, subagents on another — at
// rates that differ several-fold, and neither split can be recovered from a
// session total after the fact.
type SessionUsageBucket struct {
	// Day is the UTC calendar day the tokens were billed on. Only the date
	// part is significant.
	Day   time.Time
	Model string
	Speed string
	// Effort is the reasoning effort the agent reported, "" when it named
	// none. It does not change the price.
	Effort string
	Tokens TokenCounts
}

// CostDay is one day's usage and cost, in one currency. Shared by a
// project's and a task's cost report.
type CostDay struct {
	Day      time.Time
	Currency string
	Tokens   TokenCounts
	// Cost is a decimal string with six fractional digits, so numeric(14,6)
	// round-trips exactly.
	Cost string
	// UnpricedTokens are tokens whose model had no rate on file. Cost
	// understates the bill by whatever they were worth.
	UnpricedTokens int64
	// OverheadTokens/OverheadCost/OverheadUnpricedTokens are the portion of
	// the totals above with no task to bill to (WL-SPEC-73): a main-checkout
	// orchestration session, or a worktree this actor no longer held the
	// lease on when it reported. Always zero for a TaskCost report, which
	// has no overhead concept.
	OverheadTokens         TokenCounts
	OverheadCost           string
	OverheadUnpricedTokens int64
}

// CostReport is a cost over a window: one row per day (ascending) plus
// per-currency totals. Currencies are never summed together — that needs a
// dated conversion rate this package has no business owning. Shared by a
// project's cost (ProjectCost) and a task's (TaskCost).
type CostReport struct {
	Days   []CostDay
	Totals []CostTotal
}

// CostTotal is the window total for one currency.
type CostTotal struct {
	Currency       string
	Tokens         TokenCounts
	Cost           string
	UnpricedTokens int64
	// OverheadTokens/OverheadCost/OverheadUnpricedTokens are the portion of
	// the totals above with no task to bill to (WL-SPEC-73): a main-checkout
	// orchestration session, or a worktree this actor no longer held the
	// lease on when it reported. Always zero for a TaskCost report, which
	// has no overhead concept.
	OverheadTokens         TokenCounts
	OverheadCost           string
	OverheadUnpricedTokens int64
}

// TaskCost is one task's usage and cost: the same per-day, per-currency
// report a project gets, plus the number of agent sessions behind it and
// which models did the work.
type TaskCost struct {
	CostReport
	Sessions int
	Models   []ModelCost
}

// ModelCost is a task's usage on one model at one reasoning effort and speed,
// in one currency. Effort is "" when the agent reported none.
type ModelCost struct {
	Model, Effort, Speed string
	Currency             string
	Tokens               TokenCounts
	Cost                 string
	UnpricedTokens       int64
}

// usageColumns is the token-class column list shared by the usage table and
// its rollup, in TokenCounts field order.
const usageColumns = `input_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
	cache_read_tokens, output_tokens`

// usageSums totals agent_session_usage rows, aliased u, in TokenCounts field
// order, then cost, then the tokens no price covered. ::numeric(14,6) pins the
// six-digit shape: without it an all-unpriced group's SUM renders as "0" and a
// mixed-scale sum as e.g. "1.5".
const usageSums = `SUM(u.input_tokens), SUM(u.cache_write_5m_tokens), SUM(u.cache_write_1h_tokens),
	SUM(u.cache_read_tokens), SUM(u.output_tokens),
	SUM(COALESCE(u.cost_amount, 0))::numeric(14,6)::text,
	SUM(CASE WHEN u.cost_amount IS NULL
	         THEN u.input_tokens + u.cache_write_5m_tokens + u.cache_write_1h_tokens +
	              u.cache_read_tokens + u.output_tokens
	         ELSE 0 END)`

// SessionUsage is what one agent session used on some UTC days, split by where
// it bills.
type SessionUsage struct {
	SessionID string
	// Agent is recorded on the overhead rows. A task's rows hang off the
	// session's registration, which carries its own.
	Agent string
	// Days are the days this replaces. Rows of other days stay as they are,
	// so a source that forgets old days cannot shrink history.
	Days []time.Time
	// Tasks is keyed by SessionWindow.RowID.
	Tasks map[int64][]SessionUsageBucket
	// Overhead is usage with no task to bill to, keyed by project id.
	Overhead map[string][]SessionUsageBucket
}

// ReplaceSessionUsage writes u as the complete usage of one session on u.Days,
// pricing each bucket at the rate of its own day, and rebuilds the rollups of
// every project it touches. It returns the number of rows written, which is 0
// when the stored rows already say the same.
//
// All of a session's rows are replaced together, under every lease and in
// every project (WL-REQ-40). Usage can move between two reads, for example
// from overhead to a task once the session is registered, and a write per
// destination would leave the old one holding its copy.
//
// Errors: ErrInvalidInput for an unknown agent, an empty session id or a
// malformed bucket; ErrNotFound for a row id the session does not have.
func (s *Store) ReplaceSessionUsage(ctx context.Context, u SessionUsage) (int, error) {
	if !validAgent(u.Agent) {
		return 0, fmt.Errorf("unknown agent %q: %w", u.Agent, ErrInvalidInput)
	}
	if u.SessionID == "" {
		return 0, fmt.Errorf("session id is required: %w", ErrInvalidInput)
	}
	days := make([]time.Time, len(u.Days))
	for i, d := range u.Days {
		days[i] = d.UTC().Truncate(24 * time.Hour)
	}

	written := 0
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		projects, err := sessionProjectsTx(ctx, tx, u.SessionID)
		if err != nil {
			return err
		}
		want, err := pricedUsageTx(ctx, tx, u, days, projects)
		if err != nil {
			return err
		}
		stored, err := storedUsageTx(ctx, tx, u.SessionID, days)
		if err != nil {
			return err
		}
		if maps.Equal(want, stored) {
			return nil
		}

		if _, err := tx.ExecContext(ctx,
			`DELETE FROM agent_session_usage u USING agent_sessions s
			  WHERE s.id = u.agent_session_id AND s.external_session_id = $1 AND u.usage_day = ANY($2::date[])`,
			u.SessionID, days); err != nil {
			return fmt.Errorf("clear usage of session %s: %w", u.SessionID, err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM project_overhead_usage WHERE external_session_id = $1 AND usage_day = ANY($2::date[])`,
			u.SessionID, days); err != nil {
			return fmt.Errorf("clear overhead usage of session %s: %w", u.SessionID, err)
		}
		if err := insertUsageTx(ctx, tx, u.SessionID, want); err != nil {
			return err
		}
		written = len(want)

		rowIDs := map[int64]bool{}
		taskProjects, overheadProjects := map[string]bool{}, map[string]bool{}
		for _, rows := range []map[usageRowKey]usageRowValue{stored, want} {
			for k := range rows {
				if k.rowID == 0 {
					overheadProjects[k.projectID] = true
					continue
				}
				rowIDs[k.rowID] = true
				taskProjects[projects[k.rowID]] = true
			}
		}
		if err := totalSessionsTx(ctx, tx, slices.Sorted(maps.Keys(rowIDs))); err != nil {
			return err
		}
		for _, projectID := range slices.Sorted(maps.Keys(taskProjects)) {
			if err := recomputeProjectDailyCostTx(ctx, tx, projectID, days); err != nil {
				return err
			}
		}
		for _, projectID := range slices.Sorted(maps.Keys(overheadProjects)) {
			if err := recomputeProjectOverheadDailyCostTx(ctx, tx, projectID, days); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// usageRowKey is where one usage row is stored: under an agent_sessions row,
// or under a project and agent when rowID is 0.
type usageRowKey struct {
	rowID            int64
	projectID, agent string
	usageKey
}

// usageRowValue is what the row holds. cost is "" for a model with no rate on
// file. It is stored as NULL, never as zero.
type usageRowValue struct {
	tokens         TokenCounts
	cost, currency string
}

// pricedUsageTx turns u into the rows to store, each priced at its day's rate.
func pricedUsageTx(ctx context.Context, tx *sql.Tx, u SessionUsage, days []time.Time, projects map[int64]string) (map[usageRowKey]usageRowValue, error) {
	rows := map[usageRowKey]usageRowValue{}
	add := func(k usageRowKey, buckets []SessionUsageBucket) error {
		merged, err := mergeUsageBuckets(buckets)
		if err != nil {
			return err
		}
		for _, b := range merged {
			if !slices.ContainsFunc(days, b.Day.Equal) {
				return fmt.Errorf("usage bucket on %s is outside the replaced days: %w", b.Day.Format(time.DateOnly), ErrInvalidInput)
			}
			price, err := modelPriceFor(ctx, tx, b.Model, b.Speed, b.Day)
			if err != nil {
				return err
			}
			v := usageRowValue{tokens: b.Tokens, currency: defaultCurrency}
			if price != nil {
				v.cost, v.currency = price.Cost(b.Tokens), price.Currency
			}
			k.usageKey = usageKey{day: b.Day, model: b.Model, speed: b.Speed, effort: b.Effort}
			rows[k] = v
		}
		return nil
	}
	for rowID, buckets := range u.Tasks {
		if _, ok := projects[rowID]; !ok {
			return nil, fmt.Errorf("session %s has no registration %d: %w", u.SessionID, rowID, ErrNotFound)
		}
		if err := add(usageRowKey{rowID: rowID}, buckets); err != nil {
			return nil, err
		}
	}
	for projectID, buckets := range u.Overhead {
		if err := add(usageRowKey{projectID: projectID, agent: u.Agent}, buckets); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// sessionProjectsTx maps each of a session's agent_sessions rows to the
// project of its lease's task, and locks the rows. Released leases count:
// their usage is still in the project's rollup.
func sessionProjectsTx(ctx context.Context, tx *sql.Tx, sessionID string) (map[int64]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT s.id, t.project_id
		   FROM agent_sessions s
		   JOIN leases l ON l.id = s.lease_id
		   JOIN tasks  t ON t.id = l.task_id
		  WHERE s.external_session_id = $1
		  ORDER BY s.id
		    FOR UPDATE OF s`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("find registrations of session %s: %w", sessionID, err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var projectID string
		if err := rows.Scan(&id, &projectID); err != nil {
			return nil, fmt.Errorf("scan registration of session %s: %w", sessionID, err)
		}
		out[id] = projectID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find registrations of session %s: %w", sessionID, err)
	}
	return out, nil
}

// storedUsageTx reads a session's rows of days from both usage tables.
func storedUsageTx(ctx context.Context, tx *sql.Tx, sessionID string, days []time.Time) (map[usageRowKey]usageRowValue, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT u.agent_session_id, '', '', u.usage_day, u.model, u.speed, u.effort, `+qualifyColumns(usageColumns, "u")+`,
		        COALESCE(u.cost_amount::text, ''), u.cost_currency
		   FROM agent_session_usage u JOIN agent_sessions s ON s.id = u.agent_session_id
		  WHERE s.external_session_id = $1 AND u.usage_day = ANY($2::date[])
		 UNION ALL
		 SELECT 0, project_id, agent, usage_day, model, speed, effort, `+usageColumns+`,
		        COALESCE(cost_amount::text, ''), cost_currency
		   FROM project_overhead_usage
		  WHERE external_session_id = $1 AND usage_day = ANY($2::date[])`, sessionID, days)
	if err != nil {
		return nil, fmt.Errorf("read usage of session %s: %w", sessionID, err)
	}
	defer rows.Close()
	out := map[usageRowKey]usageRowValue{}
	for rows.Next() {
		var k usageRowKey
		var v usageRowValue
		if err := rows.Scan(&k.rowID, &k.projectID, &k.agent, &k.day, &k.model, &k.speed, &k.effort,
			&v.tokens.Input, &v.tokens.CacheWrite5m, &v.tokens.CacheWrite1h, &v.tokens.CacheRead, &v.tokens.Output,
			&v.cost, &v.currency); err != nil {
			return nil, fmt.Errorf("scan usage of session %s: %w", sessionID, err)
		}
		k.day = k.day.UTC()
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read usage of session %s: %w", sessionID, err)
	}
	return out, nil
}

// usageRowsFrom unnests the arrays of usageRowArrays.args, $1 to $14.
const usageRowsFrom = ` FROM unnest($1::bigint[], $2::text[], $3::text[], $4::date[], $5::text[], $6::text[], $7::text[],
		$8::bigint[], $9::bigint[], $10::bigint[], $11::bigint[], $12::bigint[], $13::text[], $14::text[])
	 AS u(row_id, project_id, agent, usage_day, model, speed, effort, input_tokens, cache_write_5m_tokens,
	      cache_write_1h_tokens, cache_read_tokens, output_tokens, cost_amount, cost_currency)`

// insertUsageTx writes rows with one INSERT per table.
func insertUsageTx(ctx context.Context, tx *sql.Tx, sessionID string, rows map[usageRowKey]usageRowValue) error {
	var tasks, overhead usageRowArrays
	for k, v := range rows {
		if k.rowID == 0 {
			overhead.add(k, v)
		} else {
			tasks.add(k, v)
		}
	}
	const columns = `usage_day, model, speed, effort, ` + usageColumns + `, cost_amount, cost_currency`
	const values = `u.usage_day, u.model, u.speed, u.effort, u.input_tokens, u.cache_write_5m_tokens,
		u.cache_write_1h_tokens, u.cache_read_tokens, u.output_tokens, u.cost_amount::numeric, u.cost_currency`
	if len(tasks.days) > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_session_usage (agent_session_id, `+columns+`)
			 SELECT u.row_id, `+values+usageRowsFrom, tasks.args()...); err != nil {
			return fmt.Errorf("record usage of session %s: %w", sessionID, err)
		}
	}
	if len(overhead.days) > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO project_overhead_usage (project_id, agent, external_session_id, `+columns+`)
			 SELECT u.project_id, u.agent, $15::text, `+values+usageRowsFrom, append(overhead.args(), sessionID)...); err != nil {
			return fmt.Errorf("record overhead usage of session %s: %w", sessionID, err)
		}
	}
	return nil
}

// totalSessionsTx rolls the usage rows of each agent session up onto the
// session's own row. input_tokens is every token put into a prompt, cached or
// not: a headline volume, not a billing quantity. cost_amount stays NULL when
// no row is priced, or when the priced rows disagree on a currency, because
// one amount cannot carry two.
func totalSessionsTx(ctx context.Context, tx *sql.Tx, rowIDs []int64) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_sessions s
		    SET input_tokens  = t.input_tokens,
		        output_tokens = t.output_tokens,
		        cost_amount   = CASE WHEN t.currencies = 1 THEN t.cost_amount END,
		        cost_currency = CASE WHEN t.currencies = 1 THEN t.cost_currency ELSE s.cost_currency END
		   FROM (SELECT i.id,
		                COALESCE(SUM(u.input_tokens + u.cache_write_5m_tokens + u.cache_write_1h_tokens + u.cache_read_tokens), 0) AS input_tokens,
		                COALESCE(SUM(u.output_tokens), 0) AS output_tokens,
		                SUM(u.cost_amount) AS cost_amount,
		                COUNT(DISTINCT u.cost_currency) FILTER (WHERE u.cost_amount IS NOT NULL) AS currencies,
		                MIN(u.cost_currency) FILTER (WHERE u.cost_amount IS NOT NULL) AS cost_currency
		           FROM unnest($1::bigint[]) AS i(id)
		           LEFT JOIN agent_session_usage u ON u.agent_session_id = i.id
		          GROUP BY i.id) t
		  WHERE s.id = t.id`, rowIDs); err != nil {
		return fmt.Errorf("total the usage of %d agent sessions: %w", len(rowIDs), err)
	}
	return nil
}

// usageRowArrays is one INSERT's worth of usage rows, held column-wise so the
// whole set binds as arrays. An unpriced row's amount is nil, so it is stored
// as NULL.
type usageRowArrays struct {
	rowIDs                            []int64
	projects, agents                  []string
	days                              []time.Time
	models, speeds, efforts           []string
	input, cacheWrite5m, cacheWrite1h []int64
	cacheRead, output                 []int64
	amounts                           []*string
	currencies                        []string
}

func (w *usageRowArrays) add(k usageRowKey, v usageRowValue) {
	w.rowIDs = append(w.rowIDs, k.rowID)
	w.projects = append(w.projects, k.projectID)
	w.agents = append(w.agents, k.agent)
	w.days = append(w.days, k.day)
	w.models = append(w.models, k.model)
	w.speeds = append(w.speeds, k.speed)
	w.efforts = append(w.efforts, k.effort)
	w.input = append(w.input, v.tokens.Input)
	w.cacheWrite5m = append(w.cacheWrite5m, v.tokens.CacheWrite5m)
	w.cacheWrite1h = append(w.cacheWrite1h, v.tokens.CacheWrite1h)
	w.cacheRead = append(w.cacheRead, v.tokens.CacheRead)
	w.output = append(w.output, v.tokens.Output)
	w.amounts = append(w.amounts, nullTextPtr(v.cost))
	w.currencies = append(w.currencies, v.currency)
}

func (w *usageRowArrays) args() []any {
	return []any{w.rowIDs, w.projects, w.agents, w.days, w.models, w.speeds, w.efforts,
		w.input, w.cacheWrite5m, w.cacheWrite1h, w.cacheRead, w.output, w.amounts, w.currencies}
}

// LastUsageSync returns when the last completed usage read started, or the
// zero time before the first one.
func (s *Store) LastUsageSync(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := s.db.QueryRowContext(ctx, `SELECT last_success_at FROM usage_sync`).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read last usage sync: %w", err)
	}
	return at.UTC(), nil
}

// RecordUsageSync stores when a usage read that completed had started.
func (s *Store) RecordUsageSync(ctx context.Context, startedAt time.Time) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO usage_sync (last_success_at) VALUES ($1)
		 ON CONFLICT (only_row) DO UPDATE SET last_success_at = EXCLUDED.last_success_at`, startedAt); err != nil {
		return fmt.Errorf("record usage sync: %w", err)
	}
	return nil
}

// LockUsageSync lets one server at a time read usage. ok is false when another
// holds the lock; otherwise the caller calls unlock. The lock is held on its
// own connection for the whole read, as ExpireLeases does.
func (s *Store) LockUsageSync(ctx context.Context) (unlock func(), ok bool, err error) {
	return s.tryLock(ctx, "worklode-usage-sync")
}

// usageKey identifies one usage row within a session.
type usageKey struct {
	day    time.Time
	model  string
	speed  string
	effort string
}

// mergeUsageBuckets normalizes each bucket's day and speed, drops the ones
// with nothing billed, and folds duplicates together. The result is ordered
// deterministically so a replay writes rows in a stable sequence.
func mergeUsageBuckets(buckets []SessionUsageBucket) ([]SessionUsageBucket, error) {
	byKey := map[usageKey]*TokenCounts{}
	var order []usageKey
	for _, b := range buckets {
		if b.Model == "" {
			return nil, fmt.Errorf("usage bucket needs a model: %w", ErrInvalidInput)
		}
		if b.Tokens.Input < 0 || b.Tokens.CacheWrite5m < 0 || b.Tokens.CacheWrite1h < 0 ||
			b.Tokens.CacheRead < 0 || b.Tokens.Output < 0 {
			return nil, fmt.Errorf("usage bucket for %s has negative tokens: %w", b.Model, ErrInvalidInput)
		}
		if b.Tokens.Total() == 0 {
			continue // nothing billed; not worth a row
		}
		if b.Day.IsZero() {
			return nil, fmt.Errorf("usage bucket for %s needs a day: %w", b.Model, ErrInvalidInput)
		}
		k := usageKey{
			day:    b.Day.UTC().Truncate(24 * time.Hour),
			model:  b.Model,
			speed:  NormalizeSpeed(b.Speed),
			effort: b.Effort,
		}
		acc, ok := byKey[k]
		if !ok {
			acc = &TokenCounts{}
			byKey[k] = acc
			order = append(order, k)
		}
		acc.Add(b.Tokens)
	}

	sort.Slice(order, func(i, j int) bool {
		if !order[i].day.Equal(order[j].day) {
			return order[i].day.Before(order[j].day)
		}
		if order[i].model != order[j].model {
			return order[i].model < order[j].model
		}
		if order[i].speed != order[j].speed {
			return order[i].speed < order[j].speed
		}
		return order[i].effort < order[j].effort
	})

	out := make([]SessionUsageBucket, 0, len(order))
	for _, k := range order {
		out = append(out, SessionUsageBucket{
			Day: k.day, Model: k.model, Speed: k.speed, Effort: k.effort, Tokens: *byKey[k],
		})
	}
	return out, nil
}

// recomputeProjectOverheadDailyCostTx rebuilds project_daily_overhead_cost
// for projectID on the given days, from scratch -- mirrors
// recomputeProjectDailyCostTx, but its source (project_overhead_usage) is
// already keyed by project, so no lease/task join is needed.
func recomputeProjectOverheadDailyCostTx(ctx context.Context, tx *sql.Tx, projectID string, days []time.Time) error {
	if len(days) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM project_daily_overhead_cost WHERE project_id = $1 AND usage_day = ANY($2::date[])`,
		projectID, days); err != nil {
		return fmt.Errorf("clear overhead rollup for %s on %d day(s): %w", projectID, len(days), err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO project_daily_overhead_cost
		   (project_id, usage_day, cost_currency, `+usageColumns+`,
		    cost_amount, unpriced_tokens)
		 SELECT $1::text, u.usage_day, u.cost_currency,
		        SUM(u.input_tokens), SUM(u.cache_write_5m_tokens),
		        SUM(u.cache_write_1h_tokens), SUM(u.cache_read_tokens),
		        SUM(u.output_tokens),
		        SUM(COALESCE(u.cost_amount, 0)),
		        SUM(CASE WHEN u.cost_amount IS NULL
		                 THEN u.input_tokens + u.cache_write_5m_tokens +
		                      u.cache_write_1h_tokens + u.cache_read_tokens +
		                      u.output_tokens
		                 ELSE 0 END)
		   FROM project_overhead_usage u
		  WHERE u.project_id = $1 AND u.usage_day = ANY($2::date[])
		  GROUP BY u.usage_day, u.cost_currency`,
		projectID, days); err != nil {
		return fmt.Errorf("rebuild overhead rollup for %s on %d day(s): %w", projectID, len(days), err)
	}
	return nil
}

// recomputeProjectDailyCostTx rebuilds the rollup for one project on the given
// days, from scratch. Recomputing rather than adjusting is what keeps the
// rollup incapable of drifting away from the usage rows it summarizes: it can
// be rerun at any time, and a replaced session's old numbers cannot linger.
//
// Deliberately not filtered on tasks.deleted_at: the tokens were spent, and
// dropping a tombstoned task's usage would stop the rollup reconciling against
// agent_session_usage.
//
// Every affected day goes in one DELETE and one INSERT.
func recomputeProjectDailyCostTx(ctx context.Context, tx *sql.Tx, projectID string, days []time.Time) error {
	if len(days) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM project_daily_cost WHERE project_id = $1 AND usage_day = ANY($2::date[])`,
		projectID, days); err != nil {
		return fmt.Errorf("clear rollup for %s on %d day(s): %w", projectID, len(days), err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO project_daily_cost
		   (project_id, usage_day, cost_currency, `+usageColumns+`,
		    cost_amount, unpriced_tokens)
		 SELECT $1::text, u.usage_day, u.cost_currency,
		        SUM(u.input_tokens), SUM(u.cache_write_5m_tokens),
		        SUM(u.cache_write_1h_tokens), SUM(u.cache_read_tokens),
		        SUM(u.output_tokens),
		        SUM(COALESCE(u.cost_amount, 0)),
		        SUM(CASE WHEN u.cost_amount IS NULL
		                 THEN u.input_tokens + u.cache_write_5m_tokens +
		                      u.cache_write_1h_tokens + u.cache_read_tokens +
		                      u.output_tokens
		                 ELSE 0 END)
		   FROM agent_session_usage u
		   JOIN agent_sessions s ON s.id = u.agent_session_id
		   JOIN leases l ON l.id = s.lease_id
		   JOIN tasks  t ON t.id = l.task_id
		  WHERE t.project_id = $1 AND u.usage_day = ANY($2::date[])
		  GROUP BY u.usage_day, u.cost_currency`,
		projectID, days); err != nil {
		return fmt.Errorf("rebuild rollup for %s on %d day(s): %w", projectID, len(days), err)
	}
	return nil
}

// ProjectCost reports a project's usage and cost per day over [from, to],
// inclusive on both ends, plus per-currency totals. A zero from or to is
// unbounded on that side. Days with no recorded usage are omitted rather than
// returned as zeroes.
func (s *Store) ProjectCost(ctx context.Context, projectID string, from, to time.Time) (*CostReport, error) {
	where := "project_id = $1"
	args := []any{projectID}
	if !from.IsZero() {
		args = append(args, from.UTC().Truncate(24*time.Hour))
		where += fmt.Sprintf(" AND usage_day >= $%d", len(args))
	}
	if !to.IsZero() {
		args = append(args, to.UTC().Truncate(24*time.Hour))
		where += fmt.Sprintf(" AND usage_day <= $%d", len(args))
	}

	rows, err := s.db.QueryContext(ctx,
		`WITH t AS (
		   SELECT usage_day, cost_currency, `+usageColumns+`, cost_amount, unpriced_tokens
		     FROM project_daily_cost WHERE `+where+`
		 ), o AS (
		   SELECT usage_day, cost_currency, `+usageColumns+`, cost_amount, unpriced_tokens
		     FROM project_daily_overhead_cost WHERE `+where+`
		 )
		 SELECT COALESCE(t.usage_day, o.usage_day),
		        COALESCE(t.cost_currency, o.cost_currency),
		        COALESCE(t.input_tokens,0) + COALESCE(o.input_tokens,0),
		        COALESCE(t.cache_write_5m_tokens,0) + COALESCE(o.cache_write_5m_tokens,0),
		        COALESCE(t.cache_write_1h_tokens,0) + COALESCE(o.cache_write_1h_tokens,0),
		        COALESCE(t.cache_read_tokens,0) + COALESCE(o.cache_read_tokens,0),
		        COALESCE(t.output_tokens,0) + COALESCE(o.output_tokens,0),
		        (COALESCE(t.cost_amount,0) + COALESCE(o.cost_amount,0))::text,
		        COALESCE(t.unpriced_tokens,0) + COALESCE(o.unpriced_tokens,0),
		        COALESCE(o.input_tokens,0), COALESCE(o.cache_write_5m_tokens,0),
		        COALESCE(o.cache_write_1h_tokens,0), COALESCE(o.cache_read_tokens,0),
		        COALESCE(o.output_tokens,0),
		        COALESCE(o.cost_amount, 0)::numeric(14,6)::text,
		        COALESCE(o.unpriced_tokens,0)
		   FROM t FULL OUTER JOIN o
		     ON t.usage_day = o.usage_day AND t.cost_currency = o.cost_currency
		  ORDER BY 1, 2`, args...)
	if err != nil {
		return nil, fmt.Errorf("read cost for project %s: %w", projectID, err)
	}
	return scanProjectCostReport(rows, "project "+projectID)
}

// TaskCost reports a task's usage and cost per day over [from, to], inclusive
// on both ends, plus per-currency totals and the number of agent sessions
// that billed usage in the window. includeChildren widens the scope to the
// task's childOf descendants (WL-REQ-88) — a container task holds no
// lease itself, so without it a container's cost always reads as zero.
// Returns ErrNotFound when taskID does not exist, so a typo'd id reports as
// an error rather than a silent zero. The scope is deliberately not filtered on
// deleted_at: this is a fetch by id (WL-REQ-117), and a tombstoned descendant's
// tokens were still spent.
func (s *Store) TaskCost(ctx context.Context, taskID string, includeChildren bool,
	from, to time.Time) (*TaskCost, error) {

	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE id = $1`, taskID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("check task %s exists: %w", taskID, err)
	}

	scope := `WITH scope(task) AS (SELECT $1::text)`
	if includeChildren {
		scope = `WITH RECURSIVE scope(task) AS (
			SELECT $1::text
			UNION
			SELECT e.from_task FROM task_edges e JOIN scope sc ON e.to_task = sc.task AND e.type = 'childOf'
		)`
	}

	where := "l.task_id IN (SELECT task FROM scope)"
	args := []any{taskID}
	if !from.IsZero() {
		args = append(args, from.UTC().Truncate(24*time.Hour))
		where += fmt.Sprintf(" AND u.usage_day >= $%d", len(args))
	}
	if !to.IsZero() {
		args = append(args, to.UTC().Truncate(24*time.Hour))
		where += fmt.Sprintf(" AND u.usage_day <= $%d", len(args))
	}

	fromJoin := `FROM agent_session_usage u
		    JOIN agent_sessions s ON s.id = u.agent_session_id
		    JOIN leases l ON l.id = s.lease_id
		   WHERE ` + where

	rows, err := s.db.QueryContext(ctx,
		scope+`
		SELECT u.usage_day, u.cost_currency, `+usageSums+`
		  `+fromJoin+`
		 GROUP BY u.usage_day, u.cost_currency
		 ORDER BY u.usage_day, u.cost_currency`, args...)
	if err != nil {
		return nil, fmt.Errorf("read cost for task %s: %w", taskID, err)
	}
	report, err := scanCostReport(rows, "task "+taskID)
	if err != nil {
		return nil, err
	}

	var sessions int
	if err := s.db.QueryRowContext(ctx,
		scope+`
		SELECT COUNT(DISTINCT s.id) `+fromJoin, args...).Scan(&sessions); err != nil {
		return nil, fmt.Errorf("count sessions for task %s: %w", taskID, err)
	}

	rows, err = s.db.QueryContext(ctx,
		scope+`
		SELECT u.model, u.effort, u.speed, u.cost_currency, `+usageSums+`
		  `+fromJoin+`
		 GROUP BY u.model, u.effort, u.speed, u.cost_currency
		 ORDER BY SUM(COALESCE(u.cost_amount, 0)) DESC, u.model, u.effort, u.speed, u.cost_currency`, args...)
	if err != nil {
		return nil, fmt.Errorf("read models for task %s: %w", taskID, err)
	}
	models, err := collectRows(rows, "read models for task "+taskID, func(r rowScanner) (ModelCost, error) {
		var m ModelCost
		err := r.Scan(&m.Model, &m.Effort, &m.Speed, &m.Currency, &m.Tokens.Input, &m.Tokens.CacheWrite5m,
			&m.Tokens.CacheWrite1h, &m.Tokens.CacheRead, &m.Tokens.Output, &m.Cost, &m.UnpricedTokens)
		return m, err
	})
	if err != nil {
		return nil, err
	}

	return &TaskCost{CostReport: *report, Sessions: sessions, Models: models}, nil
}

// TaskCostsForTasks returns per-currency cost totals for each of the given
// tasks, keyed by task id. Same pricing join as TaskCost's window-less
// path — agent session usage on the task's leases, priced by model_prices
// — grouped by task and currency in SQL rather than fanned out per task.
// A task with no priced usage has no entry. Never hardcode a rate.
//
// Only Currency and Cost are populated on the returned CostTotals: the board
// this feeds renders no token breakdown, so Tokens/UnpricedTokens/Overhead*
// are left zero-valued rather than adding a slimmer type.
func (s *Store) TaskCostsForTasks(ctx context.Context, taskIDs []string) (map[string][]CostTotal, error) {
	if len(taskIDs) == 0 {
		return map[string][]CostTotal{}, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT l.task_id, u.cost_currency,
		        SUM(u.cost_amount)::numeric(14,6)::text
		   FROM agent_session_usage u
		   JOIN agent_sessions s ON s.id = u.agent_session_id
		   JOIN leases l ON l.id = s.lease_id
		  WHERE l.task_id = ANY($1) AND u.cost_amount IS NOT NULL
		  GROUP BY l.task_id, u.cost_currency
		  ORDER BY l.task_id, u.cost_currency`, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("read costs for %d tasks: %w", len(taskIDs), err)
	}
	return groupRows(rows, fmt.Sprintf("read costs for %d tasks", len(taskIDs)),
		func(r rowScanner) (string, CostTotal, error) {
			var taskID string
			var t CostTotal
			if err := r.Scan(&taskID, &t.Currency, &t.Cost); err != nil {
				return "", CostTotal{}, err
			}
			return taskID, t, nil
		})
}

// scanCostReport scans a usage_day/cost_currency query in the CostReport
// column shape — used by both ProjectCost (from the project_daily_cost
// rollup) and TaskCost (aggregated live from agent_session_usage) — into
// per-day rows plus per-currency totals. desc names the caller for error
// messages. Closes rows.
func scanCostReport(rows *sql.Rows, desc string) (*CostReport, error) {
	defer rows.Close()
	report := &CostReport{}
	totals := map[string]*costTotal{}
	var order []string
	for rows.Next() {
		var d CostDay
		if err := rows.Scan(&d.Day, &d.Currency, &d.Tokens.Input, &d.Tokens.CacheWrite5m,
			&d.Tokens.CacheWrite1h, &d.Tokens.CacheRead, &d.Tokens.Output,
			&d.Cost, &d.UnpricedTokens); err != nil {
			return nil, fmt.Errorf("scan cost row for %s: %w", desc, err)
		}
		d.Day = d.Day.UTC()
		d.OverheadCost = "0.000000" // TaskCost has no overhead concept (WL-REQ-40)
		report.Days = append(report.Days, d)

		t, ok := totals[d.Currency]
		if !ok {
			t = &costTotal{}
			totals[d.Currency] = t
			order = append(order, d.Currency)
		}
		t.tokens.Add(d.Tokens)
		if err := t.amount.add(d.Cost); err != nil {
			return nil, err
		}
		t.unpriced += d.UnpricedTokens
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cost for %s: %w", desc, err)
	}

	for _, c := range order {
		t := totals[c]
		report.Totals = append(report.Totals, CostTotal{
			Currency:       c,
			Tokens:         t.tokens,
			Cost:           t.amount.String(),
			UnpricedTokens: t.unpriced,
			OverheadCost:   "0.000000",
		})
	}
	return report, nil
}

// scanProjectCostReport scans ProjectCost's combined (task + overhead) query
// into per-day rows plus per-currency totals, each carrying overhead's own
// share alongside the combined figure. Closes rows.
func scanProjectCostReport(rows *sql.Rows, desc string) (*CostReport, error) {
	defer rows.Close()
	report := &CostReport{}
	totals := map[string]*costTotal{}
	var order []string
	for rows.Next() {
		var d CostDay
		if err := rows.Scan(&d.Day, &d.Currency,
			&d.Tokens.Input, &d.Tokens.CacheWrite5m, &d.Tokens.CacheWrite1h,
			&d.Tokens.CacheRead, &d.Tokens.Output, &d.Cost, &d.UnpricedTokens,
			&d.OverheadTokens.Input, &d.OverheadTokens.CacheWrite5m, &d.OverheadTokens.CacheWrite1h,
			&d.OverheadTokens.CacheRead, &d.OverheadTokens.Output,
			&d.OverheadCost, &d.OverheadUnpricedTokens); err != nil {
			return nil, fmt.Errorf("scan cost row for %s: %w", desc, err)
		}
		d.Day = d.Day.UTC()
		report.Days = append(report.Days, d)

		t, ok := totals[d.Currency]
		if !ok {
			t = &costTotal{}
			totals[d.Currency] = t
			order = append(order, d.Currency)
		}
		t.tokens.Add(d.Tokens)
		if err := t.amount.add(d.Cost); err != nil {
			return nil, err
		}
		t.unpriced += d.UnpricedTokens
		t.overheadTokens.Add(d.OverheadTokens)
		if err := t.overheadAmount.add(d.OverheadCost); err != nil {
			return nil, err
		}
		t.overheadUnpriced += d.OverheadUnpricedTokens
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cost for %s: %w", desc, err)
	}

	for _, c := range order {
		t := totals[c]
		report.Totals = append(report.Totals, CostTotal{
			Currency:               c,
			Tokens:                 t.tokens,
			Cost:                   t.amount.String(),
			UnpricedTokens:         t.unpriced,
			OverheadTokens:         t.overheadTokens,
			OverheadCost:           t.overheadAmount.String(),
			OverheadUnpricedTokens: t.overheadUnpriced,
		})
	}
	return report, nil
}

type costTotal struct {
	tokens   TokenCounts
	amount   microAmount
	unpriced int64

	overheadTokens   TokenCounts
	overheadAmount   microAmount
	overheadUnpriced int64
}
