// runs.go keeps the record of unattended runs (WL-SPEC-86) and enforces their
// limits: starting one, the runner's heartbeat, ending it, and reading it
// back. runattempts.go holds what happens inside a run, runeligible.go which
// tasks it may take, runsweep.go what the server does when the runner is gone,
// and runreport.go the morning report.
//
// Every write locks the run's row first, then the attempt, then the task,
// then the lease. The money is checked by constraints on the run and attempt
// rows, so no order of calls can pass a limit.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

const (
	// maxRunTime is the longest a run may last.
	maxRunTime = 24 * time.Hour
	// runnerSilence is how long a runner may be silent before another may take
	// its run over, and before the sweeper may put its work away.
	runnerSilence = 30 * time.Minute
	// maxRunMicros is the largest budget accepted, 1,000,000 USD. More is a
	// mistake in the unit.
	maxRunMicros = 1_000_000_000_000
	// maxRunRetries caps the retry limits a person may set.
	maxRunRetries = 100
	// minLaunchMicros is the least a resume, repair or rebase is started with,
	// 1 USD: the first model call alone can hold 0.80 USD.
	minLaunchMicros = 1_000_000
)

// SandboxActor is the agent actor a sandboxed worker acts as. It is created
// when first needed, and is never an admin.
const (
	SandboxActor     = "sandbox"
	sandboxActorName = "Sandbox worker"
)

// EnsureSandboxActor creates SandboxActor if it does not exist.
func (s *Store) EnsureSandboxActor(ctx context.Context) error {
	return s.EnsureActor(ctx, SandboxActor, "agent", sandboxActorName)
}

// defaultRunKinds are the kinds a run takes when the person names none.
var defaultRunKinds = []string{ns.TaskKindBug, ns.TaskKindChore, ns.TaskKindFeature}

// neverRunKinds are the kinds no unattended run may take: each is a person's
// judgement, or has nothing to check out.
var neverRunKinds = []string{ns.TaskKindDecision, ns.TaskKindRally, ns.TaskKindReview, ns.TaskKindDesign}

// errRunUnchanged rolls a recorded event back when the write it was for turned
// out to change nothing, so a repeated call leaves no trace in the log.
var errRunUnchanged = errors.New("nothing to change")

// heldByRun is true when the lease in the row aliased l belongs to an open
// attempt of an unattended run.
const heldByRun = `EXISTS (SELECT 1 FROM run_attempts hra WHERE hra.lease_id = l.id AND hra.ended_at IS NULL)`

// runHoldsLease reports whether an unattended run's open attempt holds the
// lease. All runs claim as SandboxActor, so the actor cannot tell.
func runHoldsLease(tx *sql.Tx, leaseID int64) (bool, error) {
	var held bool
	if err := tx.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM leases l WHERE l.id = $1 AND `+heldByRun+`)`, leaseID,
	).Scan(&held); err != nil {
		return false, fmt.Errorf("run holding lease %d: %w", leaseID, err)
	}
	return held, nil
}

// RunHold is how an unattended run holds a task now.
type RunHold struct {
	RunID  int64
	Branch string
	Lease  Lease
}

// RunHoldOf returns the open attempt that holds taskID with an open lease, or
// ErrNotFound when no run holds it.
func (s *Store) RunHoldOf(ctx context.Context, taskID string) (*RunHold, error) {
	var h RunHold
	l, err := scanLease(appendScan{s.db.QueryRowContext(ctx,
		`SELECT `+qualifyColumns(leaseColumns, "l")+`, a.run_id, a.branch
		   FROM run_attempts a JOIN leases l ON l.id = a.lease_id
		  WHERE a.task_id = $1 AND a.ended_at IS NULL AND l.released_at IS NULL`, taskID),
		[]any{&h.RunID, &h.Branch}})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no run holds task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("run holding task %s: %w", taskID, err)
	}
	h.Lease = *l
	return &h, nil
}

// TokenRunProject returns the project of taskID when token, which is bound to
// that task, was given to an agent of an unattended run, or when a run holds
// the task now. It returns "" for every other token. The token alone decides
// for a run's own agent, so a request that is under way while the run lets go
// of the task is still that agent's.
func (s *Store) TokenRunProject(ctx context.Context, token, taskID string) (project string, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT t.project_id FROM tasks t
		  WHERE t.id = $2 AND (
		        EXISTS (SELECT 1 FROM run_agents g WHERE g.token_hash = $1)
		     OR EXISTS (SELECT 1 FROM leases l WHERE l.task_id = t.id AND l.released_at IS NULL AND `+heldByRun+`))`,
		tokenHashOf(token), taskID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("run of a token for %s: %w", taskID, err)
	}
	return project, nil
}

// runColumns is the SELECT list scanRun expects, over runs aliased r.
const runColumns = `r.id, r.state, r.kinds, r.max_agents, r.budget_micros, r.task_micros, r.expires_at,
	r.max_restarts, r.max_repairs, r.may_merge, r.on_plan, r.authorized_by, r.policy_version, r.created_at,
	r.ended_at, coalesce(r.end_reason, ''), r.end_note, r.spent_micros, r.reserved_micros,
	r.overspent_micros, r.unconfirmed_micros, r.runner, r.epoch, r.runner_seen_at,
	(SELECT count(*) FROM run_attempts ra WHERE ra.run_id = r.id AND ra.ended_at IS NULL),
	ARRAY(SELECT rp.project_id FROM run_projects rp WHERE rp.run_id = r.id ORDER BY rp.project_id),
	ARRAY(SELECT rt.task_id FROM run_tasks rt WHERE rt.run_id = r.id ORDER BY rt.task_id)`

func scanRun(row rowScanner) (*model.Run, error) {
	var r model.Run
	var kinds, projects, tasks string
	var endedAt, seenAt sql.NullTime
	l := &r.Limits
	if err := row.Scan(&r.ID, &r.State, &kinds, &l.MaxAgents, &l.BudgetMicros, &l.TaskMicros, &l.ExpiresAt,
		&l.MaxRestarts, &l.MaxRepairs, &l.MayMerge, &l.OnPlan, &r.AuthorizedBy, &r.PolicyVersion, &r.CreatedAt,
		&endedAt, &r.EndReason, &r.EndNote, &r.SpentMicros, &r.ReservedMicros,
		&r.OverspentMicros, &r.UnconfirmedMicros, &r.Runner, &r.Epoch, &seenAt, &r.OpenAttempts, &projects, &tasks); err != nil {
		return nil, err
	}
	var err error
	if l.Kinds, err = scanTextArray(kinds); err != nil {
		return nil, err
	}
	if l.Projects, err = scanTextArray(projects); err != nil {
		return nil, err
	}
	if l.Tasks, err = scanTextArray(tasks); err != nil {
		return nil, err
	}
	l.ExpiresAt, r.CreatedAt = l.ExpiresAt.UTC(), r.CreatedAt.UTC()
	r.EndedAt, r.RunnerSeenAt = utcPtr(endedAt), utcPtr(seenAt)
	return &r, nil
}

// utcPtr is a nullable timestamp in the form the model carries it.
func utcPtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	u := t.Time.UTC()
	return &u
}

// lockRun reads a run under its row lock, the first lock every run write
// takes.
func lockRun(tx *sql.Tx, id int64) (*model.Run, error) {
	r, err := scanRun(tx.QueryRow(`SELECT `+runColumns+` FROM runs r WHERE r.id = $1 FOR UPDATE OF r`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("run %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lock run %d: %w", id, err)
	}
	return r, nil
}

// lockRunFor is lockRun for a call by the runner: an epoch other than the
// run's own is refused, so a runner that has been replaced cannot act.
func lockRunFor(tx *sql.Tx, id, epoch int64) (*model.Run, error) {
	r, err := lockRun(tx, id)
	if err != nil {
		return nil, err
	}
	if epoch == 0 || epoch != r.Epoch {
		return nil, fmt.Errorf("run %d is driven under epoch %d, not %d: %w", id, r.Epoch, epoch, ErrNotRunner)
	}
	return r, nil
}

// runLeft is the money of a run nothing has claimed yet.
func runLeft(r *model.Run) int64 {
	return r.Limits.BudgetMicros - r.SpentMicros - r.ReservedMicros - r.OverspentMicros
}

// runNoStart is why the run may start nothing at now, or "".
func runNoStart(r *model.Run, now time.Time) model.NoAttemptReason {
	switch {
	case r.State != model.RunActive:
		return model.NoAttemptNotActive
	case !now.Before(r.Limits.ExpiresAt):
		return model.NoAttemptExpired
	}
	return ""
}

// recordRunEvent is RecordEvent with a random external id and a payload that
// names the run. An apply that returns errRunUnchanged leaves no event and is
// no error.
func (s *Store) recordRunEvent(ctx context.Context, source, typ string, runID int64, fields map[string]any,
	apply func(tx *sql.Tx, eventID int64) error) error {
	ext, err := randomExternalID()
	if err != nil {
		return err
	}
	payload := map[string]any{"run": runID}
	for k, v := range fields {
		payload[k] = v
	}
	b, err := EventPayload(payload)
	if err != nil {
		return err
	}
	_, _, err = s.RecordEvent(ctx, source, ext, typ, b, apply)
	if errors.Is(err, errRunUnchanged) {
		return nil
	}
	return err
}

// runEventProjects is what an event about a whole run says about projects.
// "project" attributes the event (WL-REQ-1916), and takes one.
func runEventProjects(projects []string) map[string]any {
	f := map[string]any{"projects": projects}
	if len(projects) == 1 {
		f["project"] = projects[0]
	}
	return f
}

// cleanList trims, drops blanks and duplicates, and sorts.
func cleanList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// runScope checks and cleans what a run may work on: the part of the limits a
// preview needs. Each refusal names its field.
func (s *Store) runScope(ctx context.Context, l model.RunLimits) (model.RunLimits, error) {
	l.Projects, l.Kinds, l.Tasks = cleanList(l.Projects), cleanList(l.Kinds), cleanList(l.Tasks)
	if len(l.Projects) == 0 {
		return l, &FieldError{"projects", "name at least one project"}
	}
	if len(l.Kinds) == 0 {
		l.Kinds = slices.Clone(defaultRunKinds)
	}
	for _, k := range l.Kinds {
		if p, err := taskKindPolicy(k); err != nil {
			return l, &FieldError{"kinds", fmt.Sprintf("unknown kind %q", k)}
		} else if !p.Claimable || slices.Contains(neverRunKinds, k) {
			return l, &FieldError{"kinds", fmt.Sprintf("an unattended run cannot take a task of kind %s", k)}
		}
	}
	missing, err := s.db.QueryContext(ctx,
		`SELECT p FROM unnest($1::text[]) p WHERE NOT EXISTS (SELECT 1 FROM projects WHERE id = p)`, l.Projects)
	if err != nil {
		return l, fmt.Errorf("check run projects: %w", err)
	}
	unknown, err := scanColumn[string](missing, "check run projects")
	if err != nil {
		return l, err
	}
	if len(unknown) > 0 {
		return l, &FieldError{"projects", "no such project: " + strings.Join(unknown, ", ")}
	}
	missing, err = s.db.QueryContext(ctx,
		`SELECT r FROM unnest($1::text[]) r WHERE NOT EXISTS
		   (SELECT 1 FROM tasks t WHERE t.id = r AND t.deleted_at IS NULL AND t.project_id = ANY($2))`,
		l.Tasks, l.Projects)
	if err != nil {
		return l, fmt.Errorf("check run tasks: %w", err)
	}
	if unknown, err = scanColumn[string](missing, "check run tasks"); err != nil {
		return l, err
	}
	if len(unknown) > 0 {
		return l, &FieldError{"tasks", "no such task in the run's projects: " + strings.Join(unknown, ", ")}
	}
	return l, nil
}

// checkRunLimits checks every number a person must set before a run starts.
// Nothing is defaulted: a missing budget is refused, not guessed.
func checkRunLimits(l *model.RunLimits, now time.Time) error {
	switch {
	case l.BudgetMicros <= 0:
		return &FieldError{"budget_micros", "a budget above zero is required"}
	case l.BudgetMicros > maxRunMicros:
		return &FieldError{"budget_micros", "the budget is above 1,000,000 USD; it is counted in millionths"}
	case l.TaskMicros <= 0:
		return &FieldError{"task_micros", "the most one task may cost must be above zero"}
	case l.TaskMicros > maxRunMicros || l.TaskMicros > 2*l.BudgetMicros:
		return &FieldError{"task_micros", "the budget must cover at least half of what one task may cost"}
	case l.MaxAgents < 1 || l.MaxAgents > 20:
		return &FieldError{"max_agents", "must be 1 to 20"}
	case l.MaxRestarts < 0 || l.MaxRestarts > maxRunRetries:
		return &FieldError{"max_restarts", fmt.Sprintf("must be 0 to %d", maxRunRetries)}
	case l.MaxRepairs < 0 || l.MaxRepairs > maxRunRetries:
		return &FieldError{"max_repairs", fmt.Sprintf("must be 0 to %d", maxRunRetries)}
	case l.ExpiresAt.IsZero():
		return &FieldError{"expires_at", "the time the run must end by is required"}
	case !l.ExpiresAt.After(now):
		return &FieldError{"expires_at", "is in the past"}
	}
	// The caller's clock may run ahead of this one, so a minute over is
	// cut back instead of refused.
	if latest := now.Add(maxRunTime); l.ExpiresAt.After(latest) {
		if l.ExpiresAt.Sub(latest) > time.Minute {
			return &FieldError{"expires_at", "a run may last at most 24 hours"}
		}
		l.ExpiresAt = latest
	}
	return nil
}

// oneRepository checks that each of the projects has one repository, and all
// the same one, because a runner serves one. The refusal says what each has.
func (s *Store) oneRepository(ctx context.Context, projects []string) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT p, coalesce(string_agg(r.repo, ' and ' ORDER BY r.repo), 'none'), count(r.repo) = 1
		   FROM unnest($1::text[]) p LEFT JOIN project_repos r ON r.project_id = p
		  GROUP BY p ORDER BY p`, projects)
	if err != nil {
		return fmt.Errorf("repositories of the run: %w", err)
	}
	type owned struct {
		project, repos string
		one            bool
	}
	all, err := collectRows(rows, "repositories of the run", func(r rowScanner) (owned, error) {
		var o owned
		err := r.Scan(&o.project, &o.repos, &o.one)
		return o, err
	})
	if err != nil {
		return err
	}
	shared, has := true, make([]string, len(all))
	for i, o := range all {
		shared = shared && o.one && o.repos == all[0].repos
		has[i] = o.project + " has " + o.repos
	}
	if !shared {
		return &FieldError{"projects", "a run works in one repository, and " + strings.Join(has, ", ")}
	}
	return nil
}

// StartRun starts an unattended run on the word of actorID, who must be a
// person: every automatic action in the run rests on their decision
// (WL-REQ-1343). A project has at most one run that has not ended. One that
// gives way (model.Run.GivesWay) ends, and the new one takes its place. Any
// other is in the way, with ErrRunExists.
func (s *Store) StartRun(ctx context.Context, actorID string, in model.StartRunInput) (run *model.Run, err error) {
	defer func() { s.metrics.runOp("start", err) }()
	now := s.nowFn().UTC().Truncate(time.Microsecond)
	l, err := s.runScope(ctx, in.Limits)
	if err != nil {
		return nil, err
	}
	if err := checkRunLimits(&l, now); err != nil {
		return nil, err
	}
	policy := strings.TrimSpace(in.PolicyVersion)
	if policy == "" {
		return nil, &FieldError{"policy_version", "the version of the runner's rules is required"}
	}
	if err := s.oneRepository(ctx, l.Projects); err != nil {
		return nil, err
	}

	fields := runEventProjects(l.Projects)
	fields["authorized_by"], fields["policy_version"], fields["limits"] = actorID, policy, l
	var id int64
	err = s.recordRunEvent(ctx, "cli", "run.started", 0, fields, func(tx *sql.Tx, eventID int64) error {
		var kind string
		err := tx.QueryRow(`SELECT kind FROM actors WHERE id = $1`, actorID).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) || err == nil && kind != "human" {
			return fmt.Errorf("only a person may start an unattended run: %w", ErrForbidden)
		}
		if err != nil {
			return fmt.Errorf("read actor %s: %w", actorID, err)
		}
		waiting, err := inTheWay(tx, l.Projects, actorID, now)
		if err != nil {
			return err
		}
		for _, r := range waiting {
			if err := s.replaceRun(tx, r, actorID); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(
			`INSERT INTO runs (kinds, max_agents, budget_micros, task_micros, expires_at, max_restarts,
			                   max_repairs, may_merge, authorized_by, policy_version, created_at, on_plan)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
			l.Kinds, l.MaxAgents, l.BudgetMicros, l.TaskMicros, l.ExpiresAt.UTC(), l.MaxRestarts,
			l.MaxRepairs, l.MayMerge, actorID, policy, now, l.OnPlan).Scan(&id); err != nil {
			return fmt.Errorf("insert run: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO run_projects (run_id, project_id) SELECT $1, unnest($2::text[])`,
			id, l.Projects); err != nil {
			if isUniqueViolationOn(err, "run_projects_one_live") {
				return fmt.Errorf("another run has just started for one of these projects: %w", ErrRunExists)
			}
			return fmt.Errorf("insert run projects: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO run_tasks (run_id, task_id) SELECT $1, unnest($2::text[])`,
			id, l.Tasks); err != nil {
			return fmt.Errorf("insert run tasks: %w", err)
		}
		return MergeEventPayload(tx, eventID, map[string]any{"run": id})
	})
	if err != nil {
		return nil, err
	}
	return s.GetRun(ctx, id)
}

// inTheWay locks the runs of the projects that have not ended, and returns them.
// One that does not give way to a run that actorID starts now is an error.
func inTheWay(tx *sql.Tx, projects []string, actorID string, now time.Time) ([]*model.Run, error) {
	rows, err := tx.Query(`SELECT DISTINCT run_id FROM run_projects WHERE live AND project_id = ANY($1) ORDER BY run_id`, projects)
	if err != nil {
		return nil, fmt.Errorf("find a run under way: %w", err)
	}
	ids, err := scanColumn[int64](rows, "find a run under way")
	if err != nil {
		return nil, err
	}
	var out []*model.Run
	for _, id := range ids {
		// A runner that takes it up now has the lock, or finds that it has ended.
		r, err := lockRun(tx, id)
		switch {
		case err != nil:
			return nil, err
		case r.State == model.RunEnded:
			continue
		case r.Epoch > 0:
			return nil, fmt.Errorf("run %d is still under way for project %s; stop it first: %w", id, strings.Join(r.Limits.Projects, ", "), ErrRunExists)
		case !r.GivesWay(actorID, now):
			age := now.Sub(r.CreatedAt).Truncate(time.Second)
			return nil, fmt.Errorf("run %d waits for a night machine, and %s started it only %s ago; in %s another person can start one in its place, or stop it first: %w",
				id, r.AuthorizedBy, age, model.RunReplaceWait-age, ErrRunExists)
		}
		out = append(out, r)
	}
	return out, nil
}

// replaceRun ends a locked run that no runner has taken up, for the one that
// actorID starts now.
func (s *Store) replaceRun(tx *sql.Tx, r *model.Run, actorID string) error {
	ext, err := randomExternalID()
	if err != nil {
		return err
	}
	payload, err := EventPayload(map[string]any{"run": r.ID, "by": actorID})
	if err != nil {
		return err
	}
	now := s.nowFn().UTC()
	var eventID int64
	if err := tx.QueryRow(
		`INSERT INTO events (source, external_id, type, payload, received_at)
		 VALUES ('cli', $1, 'run.ended', $2, $3) RETURNING id`, ext, payload, now).Scan(&eventID); err != nil {
		return fmt.Errorf("record the end of run %d: %w", r.ID, err)
	}
	return endRun(tx, now, r, model.RunEndReplaced,
		"No night machine had taken it up when "+actorID+" started the next one.", eventID)
}

// GetRun returns a run with its attempts and their agents.
func (s *Store) GetRun(ctx context.Context, id int64) (*model.Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs r WHERE r.id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("run %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get run %d: %w", id, err)
	}
	if r.Attempts, err = s.runAttempts(ctx, id); err != nil {
		return nil, err
	}
	attempts := make([]*model.RunAttempt, len(r.Attempts))
	for i := range r.Attempts {
		attempts[i] = &r.Attempts[i]
	}
	return r, s.withGates(ctx, attempts...)
}

// defaultRunListLimit is how many runs a list returns when the caller names
// no limit, maxRunListLimit the most it may ask for.
const (
	defaultRunListLimit = 20
	maxRunListLimit     = 200
)

// ListRuns returns runs without their attempts, newest first.
func (s *Store) ListRuns(ctx context.Context, p model.RunListParams) ([]model.Run, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = defaultRunListLimit
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM runs r
		  WHERE ($1 = '' OR EXISTS (SELECT 1 FROM run_projects rp WHERE rp.run_id = r.id AND rp.project_id = $1))
		    AND (NOT $2 OR r.live)
		  ORDER BY r.id DESC LIMIT $3`, p.Project, p.Live, min(limit, maxRunListLimit))
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	runs, err := collectRows(rows, "list runs", byValue(scanRun))
	return nonNil(runs), err
}

// RunnerBeat is the runner's sign of life. Epoch 0 takes the run over: it
// succeeds when no runner has been seen for runnerSilence, or when the same
// runner asks again after a restart, and it raises the epoch so the last
// runner's calls are refused. Any other epoch must be the current one, and
// renews the lease and the task token of every open attempt. Both record what
// the runner says its open agents have spent (confirmSpend), and work on a
// run that has ended, whose open attempts still have to be put away. A run
// whose time is up is ended first.
//
// actorID is who the runner is. Only the person who started a run may take it
// up on their own login, or anybody could hold up everybody's night. A bot or a
// service account may take up every run. The runner also has to pay the way the
// run's starter said (RunLimits.OnPlan). One that is refused leaves no trace on
// the run.
func (s *Store) RunnerBeat(ctx context.Context, runID int64, actorID string, in model.RunnerInput) (run *model.Run, err error) {
	op := "beat"
	if in.Epoch == 0 {
		op = "takeover"
	}
	defer func() { s.metrics.runOp(op, err) }()
	runner := strings.TrimSpace(in.Runner)
	if runner == "" {
		return nil, &FieldError{"runner", "the runner's name is required"}
	}
	if err := s.expireRun(ctx, runID); err != nil {
		return nil, err
	}
	if in.Epoch == 0 {
		err = s.recordRunEvent(ctx, "cli", "run.runner_changed", runID, map[string]any{"runner": runner},
			func(tx *sql.Tx, eventID int64) error {
				r, err := lockRun(tx, runID)
				if err != nil {
					return err
				}
				if err := cmp.Or(mayTakeUp(tx, r, actorID), paysAs(r, runner, in.OnPlan)); err != nil {
					return err
				}
				now := s.nowFn().UTC()
				if r.Runner != runner && r.RunnerSeenAt != nil && now.Sub(*r.RunnerSeenAt) <= runnerSilence {
					return fmt.Errorf("runner %s drives run %d and was seen at %s: %w",
						r.Runner, runID, r.RunnerSeenAt.Format(time.RFC3339), ErrNotRunner)
				}
				if _, err := tx.Exec(`UPDATE runs SET runner = $2, epoch = epoch + 1 WHERE id = $1`,
					runID, runner); err != nil {
					return fmt.Errorf("take over run %d: %w", runID, err)
				}
				if err := MergeEventPayload(tx, eventID, map[string]any{"epoch": r.Epoch + 1}); err != nil {
					return err
				}
				return beatRun(tx, now, runID, in.Agents)
			})
	} else {
		err = s.Tx(ctx, func(tx *sql.Tx) error {
			r, err := lockRunFor(tx, runID, in.Epoch)
			if err != nil {
				return err
			}
			if r.Runner != runner {
				return fmt.Errorf("runner %s drives run %d, not %s: %w", r.Runner, runID, runner, ErrNotRunner)
			}
			if err := paysAs(r, runner, in.OnPlan); err != nil {
				return err
			}
			return beatRun(tx, s.nowFn().UTC(), runID, in.Agents)
		})
	}
	if err != nil {
		return nil, err
	}
	if in.Epoch != 0 {
		for _, m := range in.Merged {
			// The runner says it again, and a run must not end because one merge
			// cannot be recorded.
			if err := s.recordMergedByHand(ctx, runID, in.Epoch, m); err != nil {
				slog.Warn("the merge of a run's pull request is not recorded", "run", runID, "repo", m.Repo, "number", m.Number, "err", err)
			}
		}
	}
	if run, err = s.GetRun(ctx, runID); err != nil {
		return nil, err
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) (err error) {
		run.PullRequests, err = runPullRequests(ctx, tx, run)
		return err
	}); err != nil {
		return nil, err
	}
	pulls := make([]runPull, len(run.PullRequests))
	for i, p := range run.PullRequests {
		pulls[i] = runPull{prKey{p.Repo, p.Number}, p.Task}
	}
	gates, err := s.runGates(ctx, pulls)
	if err != nil {
		return nil, err
	}
	for i, k := range pulls {
		run.PullRequests[i].Gate = gates[k]
	}
	return run, nil
}

// mayTakeUp refuses a person who did not start the run.
func mayTakeUp(tx *sql.Tx, r *model.Run, actorID string) error {
	if actorID == r.AuthorizedBy {
		return nil
	}
	var kind string
	if err := tx.QueryRow(`SELECT kind FROM actors WHERE id = $1`, actorID).Scan(&kind); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read actor %s: %w", actorID, err)
	}
	if kind == "agent" || kind == "service" {
		return nil
	}
	return fmt.Errorf("%s started run %d: a machine on the login of somebody else may not take it up, and one with an account of its own may: %w",
		r.AuthorizedBy, r.ID, ErrForbidden)
}

// paysAs refuses a runner whose agents are not paid for as the run's starter
// said.
func paysAs(r *model.Run, runner string, onPlan bool) error {
	how := map[bool]string{true: "on the Claude plan of " + r.AuthorizedBy, false: "per token"}
	if r.Limits.OnPlan == onPlan {
		return nil
	}
	return fmt.Errorf("run %d was started to be paid %s, and runner %s would pay %s: %w",
		r.ID, how[r.Limits.OnPlan], runner, how[onPlan], ErrRunConflict)
}

// beatRun notes that the runner is alive, and renews what its open attempts
// hold: the leases, by id, and the tokens of the agents still running. A lease
// somebody ended stays ended. spends is what those agents have spent.
func beatRun(tx *sql.Tx, now time.Time, runID int64, spends []model.AgentSpend) error {
	now = now.Truncate(time.Second)
	expires := now.Add(DefaultLeaseTTL)
	for _, q := range []struct {
		what, sql string
		args      []any
	}{
		{"note runner", `UPDATE runs SET runner_seen_at = $2 WHERE id = $1`, []any{runID, now}},
		{"renew leases", `UPDATE leases SET renewed_at = $2, expires_at = $3
		   WHERE released_at IS NULL
		     AND id IN (SELECT lease_id FROM run_attempts WHERE run_id = $1 AND ended_at IS NULL)`,
			[]any{runID, now, expires}},
		{"extend task tokens", `UPDATE tokens SET expires_at = $2
		   WHERE revoked_at IS NULL AND expires_at < $2
		     AND token_hash IN (SELECT g.token_hash FROM run_agents g JOIN run_attempts a ON a.id = g.attempt_id
		                         WHERE a.run_id = $1 AND a.ended_at IS NULL AND g.ended_at IS NULL)`,
			[]any{runID, expires}},
	} {
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			return fmt.Errorf("%s of run %d: %w", q.what, runID, err)
		}
	}
	return confirmSpend(tx, runID, spends)
}

// EndRun ends a run. With an epoch the caller is its runner, which says why.
// Without one the caller is a person, who may stop any run at any time. After
// it commits, no agent can start and no attempt can go on to merge. Open
// attempts stay open until the runner has saved their work and parked them,
// or until SweepRuns does.
//
// Ending an ended run changes nothing: the first reason stands. The exception
// is a person's stop while attempts are still open. A run that ended by itself
// may land what was already merging; a stopped one may not, so the stop
// becomes the reason and the time, and its event names the earlier reason. The
// other exception is a note of the runner, see addEndNote.
func (s *Store) EndRun(ctx context.Context, runID int64, actorID string, in model.EndRunInput) (run *model.Run, err error) {
	defer func() { s.metrics.runOp("end", err) }()
	reason := in.Reason
	if in.Epoch == 0 {
		if reason != "" && reason != model.RunEndStopped {
			return nil, &FieldError{"reason", "a person's stop gives no reason; the runner's sends its epoch"}
		}
		reason = model.RunEndStopped
		// A run whose time ran out before the stop did expire, and the log
		// says so.
		if err := s.expireRun(ctx, runID); err != nil {
			return nil, err
		}
	}
	switch reason {
	case model.RunEndStopped, model.RunEndBudget, model.RunEndExpired, model.RunEndIdle:
	default:
		return nil, &FieldError{"reason", fmt.Sprintf("unknown reason %q", reason)}
	}
	note := strings.TrimSpace(in.Note)
	err = s.recordRunEvent(ctx, "cli", "run.ended", runID, map[string]any{"by": actorID},
		func(tx *sql.Tx, eventID int64) error {
			lock := lockRun
			if in.Epoch != 0 {
				lock = func(tx *sql.Tx, id int64) (*model.Run, error) { return lockRunFor(tx, id, in.Epoch) }
			}
			r, err := lock(tx, runID)
			if err != nil {
				return err
			}
			if in.Epoch == 0 && r.State == model.RunEnded {
				if err := mayStopEnded(tx, r); err != nil {
					return err
				}
				if err := MergeEventPayload(tx, eventID, map[string]any{"was": r.EndReason}); err != nil {
					return err
				}
				r.State, note = model.RunActive, joinNotes(note, r.EndNote)
			}
			return endRun(tx, s.nowFn(), r, reason, note, eventID)
		})
	if err == nil && in.Epoch != 0 && note != "" {
		err = s.addEndNote(ctx, runID, actorID, in.Epoch, note)
	}
	if err != nil {
		return nil, err
	}
	return s.GetRun(ctx, runID)
}

const (
	// endNoteWithin is how long after its end a run takes a note of its runner,
	// and maxEndNote how many characters its notes can then have together.
	endNoteWithin = time.Hour
	maxEndNote    = 4000
)

// addEndNote adds what the runner has to say of the whole run to an ended run,
// if it is not there yet. The runner says it with its end of the run, which
// comes too late where a person or the time has ended the run before. Why and
// when the run ended stays as it is.
func (s *Store) addEndNote(ctx context.Context, runID int64, actorID string, epoch int64, note string) error {
	return s.recordRunEvent(ctx, "cli", "run.end_note_added", runID, map[string]any{"by": actorID, "note": note},
		func(tx *sql.Tx, eventID int64) error {
			r, err := lockRunFor(tx, runID, epoch)
			if err != nil {
				return err
			}
			if r.State != model.RunEnded || strings.Contains(r.EndNote, note) {
				return errRunUnchanged
			}
			if s.nowFn().Sub(*r.EndedAt) > endNoteWithin {
				return fmt.Errorf("run %d ended at %s, too long ago to add a note: %w", runID, r.EndedAt.Format(time.RFC3339), ErrRunConflict)
			}
			all := joinNotes(r.EndNote, note)
			if n := utf8.RuneCountInString(all); n > maxEndNote {
				return fmt.Errorf("the notes on the end of run %d would have %d characters, and %d are allowed: %w", runID, n, maxEndNote, ErrRunConflict)
			}
			if _, err := tx.Exec(`UPDATE runs SET end_note = $2 WHERE id = $1`, runID, all); err != nil {
				return fmt.Errorf("add to the end note of run %d: %w", runID, err)
			}
			return MergeEventPayload(tx, eventID, runEventProjects(r.Limits.Projects))
		})
}

// joinNotes puts one note behind the other, each as a sentence of its own.
func joinNotes(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	if !strings.ContainsAny(a[len(a)-1:], ".!?") {
		a += "."
	}
	return a + " " + b
}

// mayStopEnded returns errRunUnchanged when a person's stop has nothing left to
// stop on the ended run: it was stopped before, or no attempt is open.
func mayStopEnded(tx *sql.Tx, r *model.Run) error {
	var open bool
	if err := tx.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM run_attempts WHERE run_id = $1 AND ended_at IS NULL)`, r.ID).Scan(&open); err != nil {
		return fmt.Errorf("open attempts of run %d: %w", r.ID, err)
	}
	if !open || r.EndReason == model.RunEndStopped {
		return errRunUnchanged
	}
	return nil
}

// endRun ends the locked run, or returns errRunUnchanged when it has ended.
func endRun(tx *sql.Tx, now time.Time, r *model.Run, reason model.RunEndReason, note string, eventID int64) error {
	if r.State == model.RunEnded {
		return errRunUnchanged
	}
	if _, err := tx.Exec(
		`UPDATE runs SET state = 'ended', ended_at = $2, end_reason = $3, end_note = $4 WHERE id = $1`,
		r.ID, now.UTC(), reason, note); err != nil {
		return fmt.Errorf("end run %d: %w", r.ID, err)
	}
	fields := runEventProjects(r.Limits.Projects)
	fields["reason"], fields["note"] = reason, note
	return MergeEventPayload(tx, eventID, fields)
}

// expireRun ends the run if its time is up. A call that finds nothing to do
// takes no lock.
func (s *Store) expireRun(ctx context.Context, runID int64) error {
	var due bool
	err := s.db.QueryRowContext(ctx, `SELECT live AND expires_at <= $2 FROM runs WHERE id = $1`,
		runID, s.nowFn().UTC()).Scan(&due)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("run %d: %w", runID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("check the time of run %d: %w", runID, err)
	}
	if !due {
		return nil
	}
	return s.recordRunEvent(ctx, "system", "run.ended", runID, nil, func(tx *sql.Tx, eventID int64) error {
		r, err := lockRun(tx, runID)
		if err != nil {
			return err
		}
		return endRun(tx, s.nowFn(), r, model.RunEndExpired, "", eventID)
	})
}
