package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Option configures Open.
type Option func(*Store)

// WithMetrics registers the store's Prometheus instruments on reg: claim and
// lease counters, the active-lease gauge, body normalisation counts, the inline reference classification
// counters, and database/sql pool stats.
// Without this option the store records nothing.
func WithMetrics(reg prometheus.Registerer) Option {
	return func(s *Store) {
		s.metrics = newStoreMetrics(reg)
		bodyNormMetrics.Store(mdblocks.NewMetrics(reg))
		termEdgeMetrics.Store(s.metrics)
		derivedEdgeMetrics.Store(s.metrics)
		s.db.m = s.metrics
		reg.MustRegister(collectors.NewDBStatsCollector(s.db.DB, "worklode"))
		reg.MustRegister(&leaseCollector{db: s.db.DB, now: s.Now})
		reg.MustRegister(&refClassificationCollector{db: s.db.DB})
	}
}

// storeMetrics holds the store's domain instruments. All methods are nil-safe
// so call sites need no guards on stores opened without WithMetrics.
type storeMetrics struct {
	claims                 *prometheus.CounterVec
	renewals               *prometheus.CounterVec
	releases               *prometheus.CounterVec
	expiries               prometheus.Counter
	sweeperRuns            *prometheus.CounterVec
	activityPurgeRuns      *prometheus.CounterVec
	projectWorkReads       *prometheus.CounterVec
	docOps                 *prometheus.CounterVec
	docTasksMinted         prometheus.Counter
	skillAmbiguous         prometheus.Counter
	instructions           *prometheus.CounterVec
	instructionsDelivered  prometheus.Counter
	decisions              *prometheus.CounterVec
	searchRequests         *prometheus.CounterVec
	searchSeconds          *prometheus.HistogramVec
	searchArmEmpties       *prometheus.CounterVec
	rallyReads             *prometheus.CounterVec
	escalations            *prometheus.CounterVec
	gaps                   *prometheus.CounterVec
	fixes                  *prometheus.CounterVec
	ruleSupersedes         *prometheus.CounterVec
	ruleClosureSize        prometheus.Histogram
	ruleLints              *prometheus.CounterVec
	ruleOps                *prometheus.CounterVec
	ruleTermEdges          *prometheus.CounterVec
	derivedDependencyEdges *prometheus.CounterVec
	termResolves           *prometheus.CounterVec
	queries                *prometheus.CounterVec
	querySeconds           *prometheus.CounterVec
	bodyLocksHeld          *prometheus.GaugeVec
	bodyLockEvents         *prometheus.CounterVec
	bodySaveConflicts      *prometheus.CounterVec
	runs                   *runMetrics
}

func newStoreMetrics(reg prometheus.Registerer) *storeMetrics {
	m := &storeMetrics{
		runs: newRunMetrics(reg),
		claims: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_claims_total",
			Help: "Claim attempts by op and outcome. claim-next's internal claim attempts also count under op=claim.",
		}, []string{"op", "outcome"}),
		renewals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_lease_renewals_total",
			Help: "Lease renewals by outcome.",
		}, []string{"outcome"}),
		releases: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_lease_releases_total",
			Help: "Lease releases by outcome.",
		}, []string{"outcome"}),
		expiries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_lease_expiries_total",
			Help: "Leases closed by the expiry sweeper.",
		}),
		sweeperRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_lease_sweeper_runs_total",
			Help: "Lease sweeper runs by result.",
		}, []string{"result"}),
		activityPurgeRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_activity_purge_runs_total",
			Help: "Task activity purge sweeper runs by outcome.",
		}, []string{"outcome"}),
		projectWorkReads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_project_work_reads_total",
			Help: "ListProjectWorkFacts reads by outcome.",
		}, []string{"outcome"}),
		docOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_doc_operations_total",
			Help: "Design-document operations by op (create|update|patch|stale|executed|accept|submit|revise|discard|withdraw|edges|resolve|note|delete|undelete|list-versions|get-version|arrange|unarrange) and outcome (ok|error, or refused-reviewers for accept's reviewer gate (WL-REQ-170), or refused-mechanical|no-reviewers for patch's gate (WL-REQ-171)).",
		}, []string{"op", "outcome"}),
		docTasksMinted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_doc_plan_tasks_minted_total",
			Help: "Tasks minted across all plan-document accepts (WL-REQ-174).",
		}),
		skillAmbiguous: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_skill_name_ambiguous_total",
			Help: "Bare skill-name lookups matching more than one qualified skill (WL-REQ-321).",
		}),
		instructions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_task_instructions_total",
			Help: "Task instruction operations by op (enqueue|claim) and outcome.",
		}, []string{"op", "outcome"}),
		instructionsDelivered: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_task_instructions_delivered_total",
			Help: "Instructions handed to a session by a claim.",
		}),
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_decisions_total",
			Help: "Decision-row operations by op (pose|edit|answer) and outcome (ok|refused).",
		}, []string{"op", "outcome"}),
		searchRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_search_requests_total",
			Help: "Corpus searches by mode (hybrid|dense|lexical|invalid) and outcome (ok|error|empty).",
		}, []string{"mode", "outcome"}),
		// WL-REQ-261 asks for worklode_search_arm_duration_seconds{arm}. WL-REQ-259
		// mandates one statement for both arms, so no arm has a duration of
		// its own to report; this times the statement and labels it by mode,
		// which is the arm in the two single-arm modes and honestly not one
		// in hybrid.
		searchSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "worklode_search_duration_seconds",
			Help:    "Corpus search query duration by mode.",
			Buckets: prometheus.DefBuckets,
		}, []string{"mode"}),
		searchArmEmpties: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_search_arm_empty_total",
			Help: "Searches where an arm that ran offered no candidates, by arm (dense|lexical).",
		}, []string{"arm"}),
		rallyReads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_rally_reads_total",
			Help: "Active-rally reads by outcome (ok|none|error).",
		}, []string{"outcome"}),
		escalations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_task_escalations_total",
			Help: "Task escalations by outcome (minted|joined|error) — the escalation ladder (WL-REQ-171).",
		}, []string{"outcome"}),
		gaps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_task_gaps_total",
			Help: "task.gap_found calls by outcome (recorded|replayed|error) — the ladder's non-escalating rung (WL-REQ-108).",
		}, []string{"outcome"}),
		fixes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_task_fixes_total",
			Help: "fix.started/fix.finished calls by phase (started|finished) and outcome (recorded|replayed|error) (WL-REQ-108).",
		}, []string{"phase", "outcome"}),
		termResolves: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_term_resolutions_total",
			Help: "Term resolutions (WL-REQ-1368) by outcome (project|instance|not_found|error).",
		}, []string{"outcome"}),
		ruleSupersedes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_rule_supersede_total",
			Help: "Refactor maps (lode rule supersede, S24) by outcome (applied|dry_run|invalid|not_found|error).",
		}, []string{"outcome"}),
		ruleClosureSize: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "worklode_rule_closure_size",
			Help:    "Rules in a context closure read (WL-REQ-1367), the rule itself included.",
			Buckets: []float64{1, 2, 4, 8, 16, 32, 64, 128},
		}),
		ruleLints: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_rule_lint_total",
			Help: "Corpus lint runs (lode rule lint, WL-REQ-1367) by outcome (clean|findings|error).",
		}, []string{"outcome"}),
		derivedDependencyEdges: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_derived_dependency_edges_total",
			Help: "Derived task dependency edges written by type (buildDependsOn|deployDependsOn) and op (add|remove) (WL-REQ-1901).",
		}, []string{"type", "op"}),
		ruleTermEdges: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_rule_term_edges_total",
			Help: "Term edges derived from marked terms (WL-REQ-1640) by op (add|remove).",
		}, []string{"op"}),
		ruleOps: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_rule_ops_total",
			Help: "Standalone rule writes (WL-REQ-1296) by op (add|edit|accept) and outcome (ok|invalid|not_found|forbidden|conflict|error).",
		}, []string{"op", "outcome"}),
		// Query counters rather than a histogram: the question these answer
		// is which store function the database time is going to, and
		// rate(seconds_total) by func ranks that directly. Distribution
		// shape is already served by http_request_duration_seconds at the
		// edge. Two series per function instead of a histogram's thirteen.
		queries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_store_queries_total",
			Help: "Database queries by the store package and function that issued them. Labels come from the binary's own symbols, so the set is bounded by the code. Queries issued inside a transaction are not counted.",
		}, []string{"pkg", "func"}),
		querySeconds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_store_query_seconds_total",
			Help: "Seconds spent in database queries, by the same pkg and func labels as worklode_store_queries_total. rate() of this ranks store functions by the database time they consume.",
		}, []string{"pkg", "func"}),
		bodyLocksHeld: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_body_locks_held",
			Help: "Body locks currently held by kind (doc|rule|task) (WL-REQ-1868). Set at the end of each lock sweep.",
		}, []string{"kind"}),
		bodyLockEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_body_lock_events_total",
			Help: "Body lock session events by kind (doc|rule|task) and event (take|release|unlock|inactive|expired) (WL-REQ-1868).",
		}, []string{"kind", "event"}),
		bodySaveConflicts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_body_save_conflicts_total",
			Help: "Refused body saves by kind (doc|rule|task) and reason (moved|lock) (WL-REQ-1868).",
		}, []string{"kind", "reason"}),
	}
	reg.MustRegister(m.ruleTermEdges, m.derivedDependencyEdges)
	for _, typ := range []string{"buildDependsOn", "deployDependsOn"} {
		for _, op := range []string{"add", "remove"} {
			m.derivedDependencyEdges.WithLabelValues(typ, op)
		}
	}
	reg.MustRegister(m.bodyLocksHeld, m.bodyLockEvents, m.bodySaveConflicts)
	for _, kind := range lockKinds {
		m.bodyLocksHeld.WithLabelValues(kind)
		for _, ev := range []string{"take", "release", "unlock", "inactive", "expired"} {
			m.bodyLockEvents.WithLabelValues(kind, ev)
		}
		for _, r := range []string{"moved", "lock"} {
			m.bodySaveConflicts.WithLabelValues(kind, r)
		}
	}
	reg.MustRegister(m.claims, m.renewals, m.releases, m.expiries, m.sweeperRuns, m.activityPurgeRuns, m.projectWorkReads, m.docOps, m.docTasksMinted, m.skillAmbiguous, m.instructions, m.instructionsDelivered, m.decisions, m.searchRequests, m.searchSeconds, m.searchArmEmpties, m.rallyReads, m.escalations, m.gaps, m.fixes, m.ruleSupersedes, m.ruleClosureSize, m.ruleLints, m.ruleOps, m.termResolves, m.queries, m.querySeconds)
	// Pre-initialise both arms: a lexical arm that has never gone empty and
	// one nobody has searched with look identical otherwise, and the alert in
	// WL-REQ-261 is about the first of those becoming the second.
	m.searchArmEmpties.WithLabelValues("dense")
	m.searchArmEmpties.WithLabelValues("lexical")
	// Pre-initialise both sweeper series so alert expressions see 0, not
	// no-data, on a server whose sweeper has not ticked yet.
	m.sweeperRuns.WithLabelValues("ok")
	m.sweeperRuns.WithLabelValues("error")
	m.activityPurgeRuns.WithLabelValues("ok")
	m.activityPurgeRuns.WithLabelValues("error")
	return m
}

func (m *storeMetrics) claim(op, outcome string) {
	if m == nil {
		return
	}
	m.claims.WithLabelValues(op, outcome).Inc()
}

func (m *storeMetrics) renew(outcome string) {
	if m == nil {
		return
	}
	m.renewals.WithLabelValues(outcome).Inc()
}

func (m *storeMetrics) release(outcome string) {
	if m == nil {
		return
	}
	m.releases.WithLabelValues(outcome).Inc()
}

// escalation records one EscalateTask call by what it did: minted a design
// task, joined an open one, or failed. Three fixed labels, no document or task
// id — WL-RULE-179 wants the ladder's funnel, not its subjects.
func (m *storeMetrics) escalation(outcome string) {
	if m == nil {
		return
	}
	m.escalations.WithLabelValues(outcome).Inc()
}

// gap records one RecordGap call by outcome: recorded (new event), replayed
// (matched an existing external id, nothing written), or error (invalid
// input) — WL-RULE-179's non-escalating rung.
func (m *storeMetrics) gap(outcome string) {
	if m == nil {
		return
	}
	m.gaps.WithLabelValues(outcome).Inc()
}

// fix records one RecordFixStarted or RecordFixFinished call by phase and
// outcome, the same three-way split as gap.
func (m *storeMetrics) fix(phase, outcome string) {
	if m == nil {
		return
	}
	m.fixes.WithLabelValues(phase, outcome).Inc()
}

// ruleSupersede records one SupersedeRules call by outcome, the five
// labels supersedeOutcome returns.
func (m *storeMetrics) ruleSupersede(outcome string) {
	if m == nil {
		return
	}
	m.ruleSupersedes.WithLabelValues(outcome).Inc()
}

// ruleClosure records the size of one closure read.
func (m *storeMetrics) ruleClosure(n int) {
	if m == nil {
		return
	}
	m.ruleClosureSize.Observe(float64(n))
}

// ruleLint counts one corpus lint run by outcome.
func (m *storeMetrics) ruleLint(outcome string) {
	if m == nil {
		return
	}
	m.ruleLints.WithLabelValues(outcome).Inc()
}

// termResolve records one ResolveTerm call by outcome: project (the
// project's own definition), instance (the instance glossary's), not_found
// or error.
func (m *storeMetrics) termResolve(outcome string) {
	if m == nil {
		return
	}
	m.termResolves.WithLabelValues(outcome).Inc()
}

func (m *storeMetrics) expire(n int) {
	if m == nil || n <= 0 {
		return
	}
	m.expiries.Add(float64(n))
}

// sweeperRun records one lease-sweeper tick by result. The label key is
// "result", not "outcome": this is plain operational success/failure, not a
// domain sentinel (WL-REQ-32).
func (m *storeMetrics) sweeperRun(err error) {
	if m == nil {
		return
	}
	m.sweeperRuns.WithLabelValues(outcome(err)).Inc()
}

// activityPurgeRun records one task-activity purge sweep tick by outcome.
// Like sweeperRun, this is plain operational success/failure.
func (m *storeMetrics) activityPurgeRun(err error) {
	if m == nil {
		return
	}
	m.activityPurgeRuns.WithLabelValues(outcome(err)).Inc()
}

// termEdges records the term edges one recompute added and removed.
func (m *storeMetrics) termEdges(added, removed int) {
	if m == nil {
		return
	}
	m.ruleTermEdges.WithLabelValues("add").Add(float64(added))
	m.ruleTermEdges.WithLabelValues("remove").Add(float64(removed))
}

// derivedDependency records one derived edge write (op add or remove).
func (m *storeMetrics) derivedDependency(typ, op string) {
	if m == nil {
		return
	}
	m.derivedDependencyEdges.WithLabelValues(typ, op).Inc()
}

// ruleOp records one AddRule, EditRule or AcceptRule call by op and outcome.
func (m *storeMetrics) ruleOp(op string, err error) {
	if m == nil {
		return
	}
	o := outcome(err)
	switch {
	case errors.Is(err, ErrInvalidInput):
		o = "invalid"
	case errors.Is(err, ErrNotFound):
		o = "not_found"
	case errors.Is(err, ErrForbidden):
		o = "forbidden"
	case errors.Is(err, ErrBadTransition):
		o = "conflict"
	}
	m.ruleOps.WithLabelValues(op, o).Inc()
}

// projectWorkRead records one ListProjectWorkFacts call by outcome. Never
// labeled by project or task id — those are unbounded, and this metric only
// needs to answer "is the bulk reader healthy," not "for which project."
func (m *storeMetrics) projectWorkRead(err error) {
	if m == nil {
		return
	}
	m.projectWorkReads.WithLabelValues(outcome(err)).Inc()
}

// docOp records one document operation by op and outcome. op is the caller's
// fixed verb — create|update|patch|stale|accept|submit|revise|discard|withdraw|
// edges|resolve|delete|undelete|list-versions|get-version|arrange|unarrange, the enumeration the Help string above
// is the contract for (WL-REQ-32) — never a doc id or project, which are
// unbounded. Adding a verb means adding it there too.
func (m *storeMetrics) docOp(op string, err error) {
	if m == nil {
		return
	}
	m.docOps.WithLabelValues(op, docOpOutcome(op, err)).Inc()
}

// docOpOutcome maps one document operation's error to its metric label.
// accept and patch are the two ops with a third outcome: refused-reviewers
// picks out AcceptDoc's mechanical multi-approval gate (WL-REQ-170,
// ErrMissingApprovals); PatchRule picks out PatchDoc's own refusals
// (WL-REQ-171) — refused-mechanical for a rule that fired, no-reviewers for a
// substantive patch with no one to re-approve it. Both come from a single op
// each, so no other op's errors can land on these labels.
func docOpOutcome(op string, err error) string {
	if op == "accept" && errors.Is(err, ErrMissingApprovals) {
		return "refused-reviewers"
	}
	switch rule := PatchRule(err); {
	case rule == "no-reviewers":
		return "no-reviewers"
	case rule != "":
		return "refused-mechanical"
	default:
		return outcome(err)
	}
}

// planTasksMinted adds n to worklode_doc_plan_tasks_minted_total, the tasks
// minted by one plan accept. n <= 0 records nothing; a successful plan accept
// always mints at least one task (PlanTasks refuses an empty set).
func (m *storeMetrics) planTasksMinted(n int) {
	if m == nil || n <= 0 {
		return
	}
	m.docTasksMinted.Add(float64(n))
}

// skillNameAmbiguous records one bare skill-name lookup that matched more than
// one qualified skill. Unlabeled: the name would be unbounded, and this only
// needs to answer "are pins silently degrading", not "which pin".
func (m *storeMetrics) skillNameAmbiguous() {
	if m == nil {
		return
	}
	m.skillAmbiguous.Inc()
}

// instruction records one task-instruction operation (enqueue|claim) by
// outcome.
func (m *storeMetrics) instruction(op, outcome string) {
	if m == nil {
		return
	}
	m.instructions.WithLabelValues(op, outcome).Inc()
}

// decision records one decision-row operation (WL-REQ-176) by op and
// outcome. Every caller passes an op literal, so the label stays bounded.
func (m *storeMetrics) decision(op, outcome string) {
	if m == nil {
		return
	}
	m.decisions.WithLabelValues(op, outcome).Inc()
}

// decisionOutcome maps a decision mutation's error to ok/refused. Every
// failure the store returns here is a refusal about the row or the task, so
// there is no third value to report.
func decisionOutcome(err error) string {
	if err != nil {
		return "refused"
	}
	return "ok"
}

// deliverInstructions adds n to worklode_task_instructions_delivered_total,
// the instructions handed to a session by one successful claim. n <= 0
// records nothing — enqueue{outcome="ok"} minus this counter answers "is the
// relay dead" in PromQL, so a zero-length claim must not move it.
func (m *storeMetrics) deliverInstructions(n int) {
	if m == nil || n <= 0 {
		return
	}
	m.instructionsDelivered.Add(float64(n))
}

// searchRequest records one Search by mode and outcome. An unrecognised mode
// is folded to "invalid": the mode is caller input, and 022 wants bounded
// label values.
func (m *storeMetrics) searchRequest(mode, outcome string) {
	if m == nil {
		return
	}
	if !validSearchMode(mode) {
		mode = "invalid"
	}
	m.searchRequests.WithLabelValues(mode, outcome).Inc()
}

// searchDuration records how long one search statement took.
func (m *storeMetrics) searchDuration(mode string, d time.Duration) {
	if m == nil {
		return
	}
	m.searchSeconds.WithLabelValues(mode).Observe(d.Seconds())
}

// searchArmEmpty records one search where arm ran and returned no candidates.
func (m *storeMetrics) searchArmEmpty(arm string) {
	if m == nil {
		return
	}
	m.searchArmEmpties.WithLabelValues(arm).Inc()
}

// rallyRead records one ActiveRally call by outcome. "none" — the project
// has no active rally — is the ordinary case, not an error, so it gets its
// own label rather than folding into either of the other two.
func (m *storeMetrics) rallyRead(outcome string) {
	if m == nil {
		return
	}
	m.rallyReads.WithLabelValues(outcome).Inc()
}

// claimOutcome maps a Claim error to its metric label. Everything outside the
// spec'd sentinel set (including ErrBadTransition) is "error".
func claimOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrLeased):
		return "leased"
	case errors.Is(err, ErrBlocked):
		return "blocked"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	default:
		return "error"
	}
}

// outcome maps any error to ok/error, for renewals and releases.
func outcome(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// meteredDB wraps the connection pool so every query issued outside a
// transaction is timed and attributed to the store function that issued it.
// Embedding keeps the rest of the *sql.DB surface — BeginTx, the pool setters,
// the stats collector — reachable unchanged, so the wrapper costs no call site
// a rewrite: s.db.QueryContext still resolves, now through here.
//
// Queries on a *sql.Tx are not counted. Covering them means threading a
// wrapper through the helpers typed on *sql.Tx, and they are writes, while
// this metric exists to rank read paths.
type meteredDB struct {
	*sql.DB
	// m is nil until WithMetrics sets it, and stays nil for the CLI and for
	// tests, which then pay neither the clock nor the stack walk.
	m *storeMetrics
}

func (d *meteredDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if d.m == nil {
		return d.DB.QueryContext(ctx, query, args...)
	}
	start := time.Now()
	rows, err := d.DB.QueryContext(ctx, query, args...)
	d.m.observeQuery(start)
	return rows, err
}

func (d *meteredDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if d.m == nil {
		return d.DB.QueryRowContext(ctx, query, args...)
	}
	start := time.Now()
	row := d.DB.QueryRowContext(ctx, query, args...)
	d.m.observeQuery(start)
	return row
}

func (d *meteredDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if d.m == nil {
		return d.DB.ExecContext(ctx, query, args...)
	}
	start := time.Now()
	res, err := d.DB.ExecContext(ctx, query, args...)
	d.m.observeQuery(start)
	return res, err
}

// queryCallerSkip is the runtime.Callers skip that lands on the store function
// that issued the query: 1 is callerLabels, 2 is observeQuery, 3 is the
// meteredDB method, 4 is the caller of interest. TestQueryMetricsLabelCaller
// fails if this drifts.
const queryCallerSkip = 4

// observeQuery records one query's duration against the function that issued
// it. A failed query still spent its time, so it is counted like any other.
func (m *storeMetrics) observeQuery(start time.Time) {
	if m == nil {
		return
	}
	pkg, fn := callerLabels(queryCallerSkip)
	m.queries.WithLabelValues(pkg, fn).Inc()
	m.querySeconds.WithLabelValues(pkg, fn).Add(time.Since(start).Seconds())
}

// modulePrefix is this module's path with its trailing slash, so a package
// path can be trimmed to the repo-relative form ("internal/store"). Derived
// from a package path the compiler already knows rather than a build flag.
var modulePrefix = strings.TrimSuffix(
	reflect.TypeOf((*Store)(nil)).Elem().PkgPath(), "internal/store")

// callerLabels names the function skip frames up as a package and a bare
// function name: a receiver is dropped, so (*Store).ListProjectWorkFacts
// reports as ListProjectWorkFacts, and a closure reports as the function that
// declared it. Both values come from the binary's symbol table, so no input
// can widen the label set.
func callerLabels(skip int) (pkg, fn string) {
	var pcs [1]uintptr
	if runtime.Callers(skip, pcs[:]) == 0 {
		return "unknown", "unknown"
	}
	frame, _ := runtime.CallersFrames(pcs[:]).Next()
	return splitSymbol(frame.Function)
}

// splitSymbol cuts a linker symbol into its repo-relative package and its bare
// function name. The package path holds dots of its own (github.com/...), so
// the function starts at the first dot after the last slash; a method's
// receiver and a closure's .funcN tail are both dropped.
func splitSymbol(name string) (pkg, fn string) {
	slash := strings.LastIndexByte(name, '/')
	dot := strings.IndexByte(name[slash+1:], '.')
	if dot < 0 {
		return "unknown", "unknown"
	}
	cut := slash + 1 + dot
	pkg, fn = strings.TrimPrefix(name[:cut], modulePrefix), name[cut+1:]
	if i := strings.Index(fn, ")."); i >= 0 {
		fn = fn[i+2:]
	}
	return pkg, trimClosureSuffix(fn)
}

// trimClosureSuffix drops the tail the compiler appends to a closure's
// symbol, so every closure inside a function reports as that function instead
// of minting a label value per literal. A closure is ".funcN"; one nested
// inside it adds a bare ".N", so both shapes are dropped. No Go identifier is
// all digits, and a method merely named "funcs" is not a closure, so neither
// test can eat a real function name.
func trimClosureSuffix(fn string) string {
	for {
		i := strings.LastIndexByte(fn, '.')
		if i < 0 {
			return fn
		}
		seg := fn[i+1:]
		if !allDigits(seg) && !allDigits(strings.TrimPrefix(seg, "func")) {
			return fn
		}
		fn = fn[:i]
	}
}

// allDigits reports whether s is one or more decimal digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

var leasesActiveDesc = prometheus.NewDesc(
	"worklode_leases_active",
	"Active (unreleased, unexpired) leases, counted at scrape time.",
	nil, nil)

// leaseCollector counts active leases at scrape time, against the store's
// clock. On query failure it emits an invalid metric (surfacing a scrape
// error) rather than a stale zero.
type leaseCollector struct {
	db  *sql.DB
	now func() time.Time
}

func (c *leaseCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- leasesActiveDesc
}

func (c *leaseCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var n float64
	err := c.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM leases WHERE released_at IS NULL AND expires_at > $1`,
		c.now().UTC(),
	).Scan(&n)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(leasesActiveDesc, err)
		return
	}
	ch <- prometheus.MustNewConstMetric(leasesActiveDesc, prometheus.GaugeValue, n)
}

var (
	refClassificationsDesc = prometheus.NewDesc(
		"worklode_ref_classifications_total",
		"Inline reference classifications recorded (WL-REQ-1861), by classifier (cue, jev) and predicate, counted from ref_classifications at scrape time.",
		[]string{"classifier", "predicate"}, nil)
	refOutcomesDesc = prometheus.NewDesc(
		"worklode_ref_outcomes_total",
		"Inline reference classification outcomes (WL-REQ-1861), by classifier and outcome, counted from ref_classifications at scrape time. "+
			"Every classification starts kept, so kept counts all of them; adjusted, rejected and missed are final and count the rows that reached them.",
		[]string{"classifier", "outcome"}, nil)
)

// refClassificationCollector counts ref_classifications at scrape time. Rows
// are never deleted and a repaired outcome never changes again
// (WL-REQ-1856), so both series only grow, as counters must, and survive a
// restart.
type refClassificationCollector struct{ db *sql.DB }

func (c *refClassificationCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- refClassificationsDesc
	ch <- refOutcomesDesc
}

func (c *refClassificationCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := c.db.QueryContext(ctx,
		`SELECT classifier, predicate, outcome, count(*) FROM ref_classifications GROUP BY 1, 2, 3`)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(refClassificationsDesc, err)
		return
	}
	defer rows.Close()
	byPredicate := map[[2]string]float64{}
	byOutcome := map[[2]string]float64{}
	for rows.Next() {
		var classifier, predicate, outcome string
		var n float64
		if err := rows.Scan(&classifier, &predicate, &outcome, &n); err != nil {
			ch <- prometheus.NewInvalidMetric(refClassificationsDesc, err)
			return
		}
		byPredicate[[2]string{classifier, predicate}] += n
		byOutcome[[2]string{classifier, "kept"}] += n
		if outcome != "kept" {
			byOutcome[[2]string{classifier, outcome}] += n
		}
	}
	if err := rows.Err(); err != nil {
		ch <- prometheus.NewInvalidMetric(refClassificationsDesc, err)
		return
	}
	for k, n := range byPredicate {
		ch <- prometheus.MustNewConstMetric(refClassificationsDesc, prometheus.CounterValue, n, k[0], k[1])
	}
	for k, n := range byOutcome {
		ch <- prometheus.MustNewConstMetric(refOutcomesDesc, prometheus.CounterValue, n, k[0], k[1])
	}
}

// lockKinds are the body kinds that carry a lock; they bound the kind label.
var lockKinds = []string{"doc", "rule", "task"}

// lockEvent adds n body lock events of kind. n <= 0 records nothing.
func (m *storeMetrics) lockEvent(kind, event string, n int) {
	if m == nil || n <= 0 {
		return
	}
	m.bodyLockEvents.WithLabelValues(kind, event).Add(float64(n))
}

// BodySaveConflict counts one refused body save (reason moved|lock). The save
// path calls it; nothing here does.
func (s *Store) BodySaveConflict(kind, reason string) {
	if s.metrics == nil {
		return
	}
	s.metrics.bodySaveConflicts.WithLabelValues(kind, reason).Inc()
}

// runMetrics counts what happens in unattended runs (WL-SPEC-86).
type runMetrics struct {
	ops           *prometheus.CounterVec
	attemptsEnded *prometheus.CounterVec
	agentsEnded   *prometheus.CounterVec
	spentMicros   prometheus.Counter
	overspends    prometheus.Counter
	gateRefusals  *prometheus.CounterVec
}

func newRunMetrics(reg prometheus.Registerer) *runMetrics {
	m := &runMetrics{
		ops: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_run_operations_total",
			Help: "Unattended-run writes by op (start|takeover|beat|next|agent|report|attempt|merged_by_hand|end|sweep) and outcome (ok|none|finished|refused|error). none is an answer that started nothing, finished a change that needed no agent.",
		}, []string{"op", "outcome"}),
		attemptsEnded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_run_attempts_ended_total",
			Help: "Tasks an unattended run has finished with, by result: landed, or the reason it was parked.",
		}, []string{"result"}),
		agentsEnded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_run_agents_ended_total",
			Help: "Agent launches ended, by purpose (build|resume|repair|rebase) and outcome (done|blocked|crashed|hung|budget|killed).",
		}, []string{"purpose", "outcome"}),
		spentMicros: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_run_spent_micros_total",
			Help: "Money settled on unattended runs, in millionths of a USD.",
		}),
		overspends: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_run_overspends_total",
			Help: "Agent launches that reported more than their reservation. Anything above zero means the runner's meter is wrong.",
		}),
		gateRefusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_run_gate_refusals_total",
			Help: "Merges of unattended runs that an enforced review gate did not let through, by the gate's state (rejected|needs_person|outdated|missing), or unknown when Worklode does not know the pull request at the run's commit.",
		}, []string{"state"}),
	}
	reg.MustRegister(m.ops, m.attemptsEnded, m.agentsEnded, m.spentMicros, m.overspends, m.gateRefusals)
	return m
}

// runOutcome separates a refusal by the rules of a run from a failure.
func runOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	for _, refusal := range []error{ErrRunExists, ErrNotRunner, ErrRunConflict, ErrOverReservation,
		ErrLeased, ErrForbidden, ErrInvalidInput, ErrNotFound} {
		if errors.Is(err, refusal) {
			return "refused"
		}
	}
	return "error"
}

func (m *storeMetrics) runOp(op string, err error) {
	if m != nil {
		m.runs.ops.WithLabelValues(op, runOutcome(err)).Inc()
	}
}

// runStart counts an ask for a paid agent: when err is nil, outcome says whether
// one started, or was not needed.
func (m *storeMetrics) runStart(op, outcome string, err error) {
	if m == nil {
		return
	}
	if err != nil {
		outcome = runOutcome(err)
	}
	m.runs.ops.WithLabelValues(op, outcome).Inc()
}

func (m *storeMetrics) runGateRefused(state string) {
	if m != nil {
		m.runs.gateRefusals.WithLabelValues(state).Inc()
	}
}

func (m *storeMetrics) runAttemptEnded(result string) {
	if m != nil {
		m.runs.attemptsEnded.WithLabelValues(result).Inc()
	}
}

func (m *storeMetrics) runAgentEnded(purpose model.AgentPurpose, outcome model.AgentOutcome, spent int64) {
	if m != nil {
		m.runs.agentsEnded.WithLabelValues(string(purpose), string(outcome)).Inc()
		m.runs.spentMicros.Add(float64(spent))
	}
}

func (m *storeMetrics) runOverspend() {
	if m != nil {
		m.runs.overspends.Inc()
	}
}
