package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Participant is one Crew member of a project, aggregated over their
// role-labelled rows (WL-REQ-123). One actor may hold several role
// labels, each its own project_participants row; ListParticipants folds
// those into one Participant per actor. IsDeputy is folded into Roles as the
// literal "acting-lead" entry (WL-REQ-123) rather than kept only as a
// flag, so every reader of Roles sees it with no further code.
type Participant struct {
	ProjectID   string
	ActorID     string
	DisplayName string
	Roles       []string // sorted
	IsLead      bool
	IsDeputy    bool
	AddedAt     time.Time // earliest role row for this actor
}

// ActorProject is one project an actor participates in, with the roles they
// hold on it. Plan D's Home project list consumes this. IsDeputy is folded
// into Roles as the literal "acting-lead" entry, the same as Participant.
type ActorProject struct {
	Project  Project
	Roles    []string // sorted
	IsLead   bool
	IsDeputy bool
}

// ListParticipants returns the Crew of a project: one Participant per actor
// holding at least one role-labelled row, ordered lead first, then by
// AddedAt (the actor's earliest role row), then actor id. Returns
// ErrNotFound if the project does not exist.
//
// projectID == "" is the repo's established "all" form (matching
// ListProjectWorkFacts): every row across every project,
// grouped by project id ascending and lead-first within each project — the
// one bulk read Home's card grid needs to avoid an N+1 per-project call.
// There is no single project to check existence of in that form, so the
// ErrNotFound guard below only runs for a specific projectID.
func (s *Store) ListParticipants(ctx context.Context, projectID string) ([]Participant, error) {
	if projectID != "" {
		if _, err := s.GetProject(ctx, projectID); err != nil {
			return nil, err
		}
	}

	// Used in error messages below so projectID == "" (the all-projects
	// form) reads as "all projects" instead of "project : ...".
	errDesc := "project " + projectID
	if projectID == "" {
		errDesc = "all projects"
	}

	query := `SELECT pp.project_id, pp.actor_id, a.display_name, pp.role, pp.is_lead, pp.is_deputy, pp.added_at
	            FROM project_participants pp
	            JOIN actors a ON a.id = pp.actor_id`
	args := []any{}
	if projectID != "" {
		query += ` WHERE pp.project_id = $1`
		args = append(args, projectID)
	}
	query += ` ORDER BY pp.project_id, pp.is_lead DESC, pp.is_deputy DESC, pp.added_at, pp.actor_id`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list participants for %s: %w", errDesc, err)
	}
	defer rows.Close()

	// Aggregate per (project id, actor id) — not actor id alone, or an
	// actor holding a role on two projects would have both projects' roles
	// folded into a single row — preserving the order each pair first
	// appears in (already project/lead/AddedAt/actor-id from the ORDER BY
	// above, since project_participants_one_lead guarantees at most one
	// lead per project).
	type key struct{ projectID, actorID string }
	var order []key
	byKey := map[key]*Participant{}
	for rows.Next() {
		var pID, actorID, role string
		var displayName sql.NullString
		var isLead, isDeputy bool
		var addedAt time.Time
		if err := rows.Scan(&pID, &actorID, &displayName, &role, &isLead, &isDeputy, &addedAt); err != nil {
			return nil, fmt.Errorf("list participants for %s: %w", errDesc, err)
		}
		k := key{pID, actorID}
		p, ok := byKey[k]
		if !ok {
			p = &Participant{ProjectID: pID, ActorID: actorID, DisplayName: displayName.String, AddedAt: addedAt}
			byKey[k] = p
			order = append(order, k)
		}
		p.Roles = append(p.Roles, role)
		if isLead {
			p.IsLead = true
		}
		if isDeputy {
			p.IsDeputy = true
		}
		if addedAt.Before(p.AddedAt) {
			p.AddedAt = addedAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list participants for %s: %w", errDesc, err)
	}

	out := make([]Participant, 0, len(order))
	for _, k := range order {
		p := byKey[k]
		if p.IsDeputy {
			p.Roles = append(p.Roles, "acting-lead")
		}
		slices.Sort(p.Roles)
		out = append(out, *p)
	}
	return out, nil
}

// ListContributors returns every human ever assigned a live task in
// projectID (WL-REQ-764), most tasks first, then actor id. It unions the
// current tasks.assignee with every assignee the state_log assignment history
// names, so a reassignment does not erase the earlier assignee and closed
// tasks still count. Agents are excluded: they execute delegated work and
// are not contributors. Returns ErrNotFound if the project does not exist.
//
// ponytail: the state_log scan has no expression index on change->>'field';
// add one only when the log's volume makes this reader measurably slow.
func (s *Store) ListContributors(ctx context.Context, projectID string) ([]model.Contributor, error) {
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`WITH assigned AS (
		     SELECT t.id AS task_id, t.assignee AS actor_id
		       FROM tasks t
		      WHERE t.project_id = $1 AND t.deleted_at IS NULL AND t.assignee IS NOT NULL
		     UNION
		     SELECT t.id, sl.change->>'new'
		       FROM state_log sl
		       JOIN tasks t ON t.id = sl.entity_id
		      WHERE sl.entity_kind = 'task' AND sl.change->>'field' = 'assignee'
		        AND COALESCE(sl.change->>'new', '') <> ''
		        AND t.project_id = $1 AND t.deleted_at IS NULL
		 )
		 SELECT a.id, COALESCE(a.display_name, ''), COUNT(DISTINCT x.task_id)
		   FROM assigned x
		   JOIN actors a ON a.id = x.actor_id AND a.kind = 'human'
		  GROUP BY a.id, a.display_name
		  ORDER BY COUNT(DISTINCT x.task_id) DESC, a.id`,
		projectID)
	if err != nil {
		return nil, fmt.Errorf("list contributors for project %s: %w", projectID, err)
	}
	defer rows.Close()

	out := []model.Contributor{}
	for rows.Next() {
		var c model.Contributor
		if err := rows.Scan(&c.Actor, &c.DisplayName, &c.Tasks); err != nil {
			return nil, fmt.Errorf("list contributors for project %s: %w", projectID, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list contributors for project %s: %w", projectID, err)
	}
	return out, nil
}

// ProjectsForActor returns one ActorProject per project the actor
// participates in, ordered by project id (deterministic; callers that want
// a different tiering re-sort). An actor on no projects returns an empty
// slice, not an error.
func (s *Store) ProjectsForActor(ctx context.Context, actorID string) ([]ActorProject, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+projectColumnsP+`, pp.role, pp.is_lead, pp.is_deputy
		   FROM project_participants pp
		   JOIN projects p ON p.id = pp.project_id
		  WHERE pp.actor_id = $1
		  ORDER BY p.id`,
		actorID)
	if err != nil {
		return nil, fmt.Errorf("list projects for actor %s: %w", actorID, err)
	}
	defer rows.Close()

	var order []string
	byProject := map[string]*ActorProject{}
	for rows.Next() {
		var role string
		var isLead, isDeputy bool
		p, err := scanProject(appendScan{rows, []any{&role, &isLead, &isDeputy}})
		if err != nil {
			return nil, fmt.Errorf("list projects for actor %s: %w", actorID, err)
		}
		ap, ok := byProject[p.ID]
		if !ok {
			ap = &ActorProject{Project: *p}
			byProject[p.ID] = ap
			order = append(order, p.ID)
		}
		ap.Roles = append(ap.Roles, role)
		if isLead {
			ap.IsLead = true
		}
		if isDeputy {
			ap.IsDeputy = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list projects for actor %s: %w", actorID, err)
	}

	out := make([]ActorProject, 0, len(order))
	for _, id := range order {
		ap := byProject[id]
		if ap.IsDeputy {
			ap.Roles = append(ap.Roles, "acting-lead")
		}
		slices.Sort(ap.Roles)
		out = append(out, *ap)
	}
	return out, nil
}

// OwnedWork is one open item a Crew member owns, blocking their removal
// (WL-REQ-1605). Kind is "task", "decision" (a decision-kind task), or
// "review" (an open sign-off naming the member as required actor; ID is then
// what waits for it: a PR's "repo#number", a deliverable, a task or a
// document's "doc:<id>").
type OwnedWork struct {
	Kind  string // "task", "decision" or "review"
	ID    string
	Title string
	State string
}

// rowQueryer is the multi-row read surface OpenWorkOwnedBy needs: both
// *sql.DB and *sql.Tx satisfy it, so the removal guard (task 7) can run the
// same query inside the transaction that reassigns or unassigns the work
// it finds.
type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// openWorkExcludedStates is the SQL "NOT IN (...)" literal list of every
// state in deliveredStateSet (internal/store/tasks.go), sorted. Building it
// from that set — rather than hand-listing states here — means a state
// added to or removed from deliveredStateSet changes what "open" means for
// the removal guard automatically; the two can never drift apart.
var openWorkExcludedStates = func() string {
	states := slices.Sorted(maps.Keys(deliveredStateSet))
	quoted := make([]string, len(states))
	for i, st := range states {
		quoted[i] = "'" + st + "'"
	}
	return strings.Join(quoted, ", ")
}()

// openWorkOwnedBy runs the OpenWorkOwnedBy query against any rowQueryer, so
// Task 7's removal guard can call it inside the same transaction that
// reassigns or unassigns the work it finds. "Open" means the task's state
// is not in deliveredStateSet (see openWorkExcludedStates).
func openWorkOwnedBy(ctx context.Context, q rowQueryer, projectID, actorID string) ([]OwnedWork, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, title, state, kind
		   FROM tasks
		  WHERE project_id = $1 AND assignee = $2 AND deleted_at IS NULL
		    AND state NOT IN (`+openWorkExcludedStates+`)
		  ORDER BY id`,
		projectID, actorID)
	if err != nil {
		return nil, fmt.Errorf("open work owned by %s in project %s: %w", actorID, projectID, err)
	}
	defer rows.Close()

	var out []OwnedWork
	for rows.Next() {
		var w OwnedWork
		var kind string
		if err := rows.Scan(&w.ID, &w.Title, &w.State, &kind); err != nil {
			return nil, fmt.Errorf("open work owned by %s in project %s: %w", actorID, projectID, err)
		}
		w.Kind = "task"
		if kind == "decision" {
			w.Kind = "decision"
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("open work owned by %s in project %s: %w", actorID, projectID, err)
	}
	rows.Close() // free the connection before the next query on a Tx

	// Open sign-offs naming the member, on anything of this project. A row
	// with only a required_role names no actor and is owned by nobody. A
	// document's older versions and a closed task wait for no one.
	rrows, err := q.QueryContext(ctx,
		`SELECT a.entity_id, s.title, a.state
		   FROM approvals a
		   JOIN (SELECT 'pr' AS kind, pr.repo || '#' || pr.number AS id, coalesce(pr.title, '') AS title, NULL AS revision
		           FROM github_pull_requests pr JOIN project_repos r ON r.repo = pr.repo
		          WHERE r.project_id = $1
		         UNION ALL
		         SELECT 'deliverable', id, name, NULL FROM deliverables WHERE project_id = $1
		         UNION ALL
		         SELECT 'task', id, title, NULL FROM tasks
		          WHERE project_id = $1 AND deleted_at IS NULL AND NOT `+taskClosed("tasks")+`
		         UNION ALL
		         SELECT 'doc', 'doc:' || id, title, version::text FROM docs
		          WHERE project_id = $1 AND deleted_at IS NULL) s
		     ON s.kind = a.entity_kind AND s.id = a.entity_id
		    AND (s.revision IS NULL OR s.revision = a.subject_revision)
		  WHERE a.required_actor = $2 AND a.state IN ('awaiting', 'changes_requested')
		  ORDER BY a.entity_id, a.id`,
		projectID, actorID)
	if err != nil {
		return nil, fmt.Errorf("open reviews owned by %s in project %s: %w", actorID, projectID, err)
	}
	defer rrows.Close()
	for rrows.Next() {
		w := OwnedWork{Kind: "review"}
		if err := rrows.Scan(&w.ID, &w.Title, &w.State); err != nil {
			return nil, fmt.Errorf("open reviews owned by %s in project %s: %w", actorID, projectID, err)
		}
		out = append(out, w)
	}
	if err := rrows.Err(); err != nil {
		return nil, fmt.Errorf("open reviews owned by %s in project %s: %w", actorID, projectID, err)
	}
	return out, nil
}

// OpenWorkOwnedBy returns every open item actorID owns in projectID — the
// removal guard's fact query (WL-REQ-123) and the basis for a member's
// responsibility listing (WL-REQ-343). An actor who owns nothing open returns
// an empty slice, not an error.
func (s *Store) OpenWorkOwnedBy(ctx context.Context, projectID, actorID string) ([]OwnedWork, error) {
	return openWorkOwnedBy(ctx, s.db, projectID, actorID)
}

// maxParticipantRole caps a role label — a backstop under the vocabulary
// check below, kept so a widened vocabulary cannot silently admit a runaway
// value.
const maxParticipantRole = 100

// validParticipantRoles is the fixed Crew role vocabulary (WL-297),
// mirrored by migration 0046's CHECK constraint and the cockpit form's
// dropdown — TestParticipantRolesMatchMigration holds the first pair
// together. member is the generic default; the rest are the story-project
// roles the corpus names (WL-REQ-123, the cockpit design brief). Widening
// means a new migration plus this map plus the form's option list.
var validParticipantRoles = map[string]bool{
	"member": true, "editor": true, "science-lead": true, "reporter": true,
	"domain-expert": true, "data-scientist": true, "engineer": true,
}

// ParticipantRoles is the vocabulary as an ordered list — the shape the
// cockpit's dropdown and error messages want. member first (the default),
// then alphabetical.
func ParticipantRoles() []string {
	return []string{"member", "data-scientist", "domain-expert", "editor",
		"engineer", "reporter", "science-lead"}
}

// AddParticipant adds one role-labelled Crew row inside the given ingest
// transaction (WL-REQ-123). Callers reach it through RecordEvent with
// event type "crew.member_added" (WL-REQ-126) — never directly, so the
// membership fact and the event that records it commit together.
//
// The project and the actor must exist (ErrNotFound); role is trimmed and
// must be non-empty and at most maxParticipantRole characters
// (ErrInvalidInput). One actor may hold several role labels, one row each,
// so only the same role twice is a conflict; a project may hold at most one
// lead and at most one deputy, and a member cannot hold both. All three
// conflicts are ErrInvalidInput, named by which one fired. An empty addedBy
// stores NULL — an open instance has no acting actor to attribute the row
// to, and inventing one would be a fabricated fact.
func AddParticipant(tx *sql.Tx, now time.Time, projectID, actorID, role string, isLead, isDeputy bool, addedBy string, eventID int64) error {
	role = strings.TrimSpace(role)
	switch {
	case role == "":
		return fmt.Errorf("role is required: %w", ErrInvalidInput)
	case utf8.RuneCountInString(role) > maxParticipantRole:
		return fmt.Errorf("role %q is too long (%d characters at most): %w",
			role, maxParticipantRole, ErrInvalidInput)
	case !validParticipantRoles[role]:
		return fmt.Errorf("unknown role %q; valid roles: %s: %w",
			role, strings.Join(ParticipantRoles(), ", "), ErrInvalidInput)
	}
	if isLead && isDeputy {
		return plainly(ErrInvalidInput, "one person cannot be both the lead and the deputy")
	}
	// The project row first: the Crew of a closed project stays as it was, and
	// a close or a stage act cannot pass this change.
	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	// isLead/isDeputy only guards this one row against itself; an actor can
	// hold several role rows, so a lead adding a second role as deputy (or
	// vice versa) would otherwise slip past it. Check the actor's other rows
	// on this project too, but only when this add claims one of the flags —
	// the common case (plain role add) skips the query entirely.
	if isLead || isDeputy {
		var conflict bool
		if err := tx.QueryRow(
			`SELECT EXISTS (
				SELECT 1 FROM project_participants
				 WHERE project_id = $1 AND actor_id = $2
				   AND ((is_deputy AND $3) OR (is_lead AND $4))
			)`,
			projectID, actorID, isLead, isDeputy,
		).Scan(&conflict); err != nil {
			return fmt.Errorf("check lead/deputy conflict for %s on project %s: %w", actorID, projectID, err)
		}
		if conflict {
			return plainly(ErrInvalidInput, "%s cannot be both the lead and the deputy", actorName(tx, actorID))
		}
	}

	// The actor is checked before the insert, as the project was above:
	// without this an unknown one surfaces as a raw foreign-key violation,
	// which poisons the caller's transaction instead of returning
	// ErrNotFound (the same reason requireActor exists for tasks.assignee).
	if err := requireActor(tx, actorID); err != nil {
		return err
	}
	var kind, name string
	if err := tx.QueryRow(`SELECT kind, coalesce(nullif(display_name, ''), id) FROM actors WHERE id = $1`,
		actorID).Scan(&kind, &name); err != nil {
		return fmt.Errorf("read kind of actor %s: %w", actorID, err)
	}
	if kind != "human" {
		return plainly(ErrInvalidInput, "%s is not a person: agents execute delegated work and cannot join the Crew", name)
	}
	var by sql.NullString
	if addedBy != "" {
		if err := requireActor(tx, addedBy); err != nil {
			return err
		}
		by = sql.NullString{String: addedBy, Valid: true}
	}

	if _, err := tx.Exec(
		`INSERT INTO project_participants (project_id, actor_id, role, is_lead, is_deputy, added_at, added_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		projectID, actorID, role, isLead, isDeputy, now.UTC(), by,
	); err != nil {
		if isUniqueViolationOn(err, "project_participants_pkey") {
			return plainly(ErrInvalidInput, "%s already holds the role %s on this project", name, strings.ReplaceAll(role, "-", " "))
		}
		if isUniqueViolationOn(err, "project_participants_one_lead") {
			return plainly(ErrInvalidInput, "this project already has a lead; the lead moves with a handoff")
		}
		if isUniqueViolationOn(err, "project_participants_one_deputy") {
			return plainly(ErrInvalidInput, "this project already has a deputy")
		}
		if isUniqueViolationOn(err, "project_participants_one_flag_per_actor") {
			return plainly(ErrInvalidInput, "%s cannot be both the lead and the deputy", name)
		}
		return fmt.Errorf("add participant %s to project %s: %w", actorID, projectID, err)
	}

	return LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "crew", "op": "add",
		"actor": actorID, "role": role, "lead": isLead, "deputy": isDeputy, "by": addedBy,
	})
}

// RequireCrewAuthority refuses a Crew change on an investigation by somebody
// who has no say in it (WL-REQ-1605): its Crew change its ordinary members, and
// the lead or an administrator changes the deputy, who holds the lead's
// authority. target is whose membership changes, "" for a person who cannot
// sign in yet; deputy says the change makes them the deputy. Anyone may step
// down themselves. Every other project keeps its open Crew.
//
// It takes the project's row lock, so a handoff cannot pass the check.
func RequireCrewAuthority(tx *sql.Tx, projectID, target string, deputy bool, by string, admin bool) error {
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if err != nil || !f.HasStages() || admin || by == "" {
		return err
	}
	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	var member, lead, targetDeputy bool
	if err := tx.QueryRow(
		`SELECT coalesce(bool_or(actor_id = $2), false), coalesce(bool_or(actor_id = $2 AND is_lead), false),
		        coalesce(bool_or(actor_id = $3 AND is_deputy), false)
		   FROM project_participants WHERE project_id = $1`, projectID, by, target).Scan(&member, &lead, &targetDeputy); err != nil {
		return fmt.Errorf("read the standing of %s in project %s: %w", by, projectID, err)
	}
	switch {
	case !member:
		return plainly(ErrForbidden, "only somebody on this project's Crew can change it; ask one of them to add you")
	case (deputy || targetDeputy && target != by) && !lead:
		return plainly(ErrForbidden, "the deputy can do everything the lead can, so only the project lead or an administrator chooses who that is")
	}
	return nil
}

// requireLead refuses anyone but the project's lead, its deputy, who holds the
// lead's authority (WL-REQ-1605), and an administrator. act completes "can ...".
func requireLead(tx *sql.Tx, projectID, by string, admin bool, act string) error {
	if admin {
		return nil
	}
	rows, err := tx.Query(
		`SELECT pp.actor_id, coalesce(a.display_name, a.id) FROM project_participants pp JOIN actors a ON a.id = pp.actor_id
		  WHERE pp.project_id = $1 AND (pp.is_lead OR pp.is_deputy) ORDER BY pp.is_deputy`, projectID)
	if err != nil {
		return fmt.Errorf("read the lead of project %s: %w", projectID, err)
	}
	type person struct{ id, name string }
	leads, err := collectRows(rows, "lead of project "+projectID, func(r rowScanner) (p person, err error) {
		return p, r.Scan(&p.id, &p.name)
	})
	if err != nil {
		return err
	}
	if len(leads) == 0 {
		return plainly(ErrForbidden, "only the project's lead or an administrator can %s, and this project has no lead", act)
	}
	names := make([]string, len(leads))
	for i, p := range leads {
		if p.id == by {
			return nil
		}
		names[i] = p.name
	}
	return plainly(ErrForbidden, "only the project's lead or deputy or an administrator can %s; ask %s", act, strings.Join(names, " or "))
}

// RequirePlanAuthority refuses a change to an investigation's plan by somebody
// outside its Crew: its milestones and deliverables, a state reported by hand,
// and a sign-off asked for by hand (WL-REQ-1605). An administrator may make
// one too. kind and id name what changes: "project" and its id, or the kind and
// id an approval would carry. Every other project keeps its open plan, and an
// id that names nothing is left to the writer.
//
// It takes the project's row lock, so leaving the Crew cannot pass the check.
func RequirePlanAuthority(tx *sql.Tx, kind, id, by string, admin bool) error {
	if admin || by == "" {
		return nil
	}
	subject := eventSubject{"project", id}
	if kind != "project" {
		subject = approvalSubject(kind, id)
	}
	projectID, err := subjectProject(tx, subject)
	if err != nil || projectID == "" {
		return err
	}
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if err != nil || !f.HasStages() {
		return err
	}
	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	member, err := inCrew(tx, projectID, by)
	if err != nil {
		return err
	}
	return checkPlanAuthority(f, member, by, admin)
}

// checkPlanAuthority is the rule of RequirePlanAuthority on a project that is
// open; member says whether by is in its Crew.
func checkPlanAuthority(f *LifecycleFacts, member bool, by string, admin bool) error {
	if admin || by == "" || member || !f.HasStages() {
		return nil
	}
	return plainly(ErrForbidden, "only somebody on this project's Crew can change what it delivers and which sign-offs it needs; ask the project lead to add you")
}

// inCrew reports whether actorID is in the project's Crew.
func inCrew(q queryer, projectID, actorID string) (bool, error) {
	var member bool
	if err := q.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM project_participants WHERE project_id = $1 AND actor_id = $2)`,
		projectID, actorID).Scan(&member); err != nil {
		return false, fmt.Errorf("crew of project %s: %w", projectID, err)
	}
	return member, nil
}

// NotOnCrew refuses to act on a Crew member the project does not have, which is
// what a second person hears who removes somebody.
func (s *Store) NotOnCrew(actorID string) error { return notOnCrew(s.db, actorID) }

func notOnCrew(q queryer, actorID string) error {
	return plainly(ErrNotFound, "%s is not on this project's Crew; somebody may have removed them already", actorName(q, actorID))
}

// RemoveParticipant removes actorID from projectID's Crew — every role row
// the member holds, in one act — inside the given ingest transaction.
// Callers reach it through RecordEvent with event type
// "crew.member_removed" (WL-REQ-126), never directly, so the membership
// fact and the event that records it commit together.
//
// Removal is member-level on purpose: dropping a single role label is out of
// scope (remove, then re-add with the labels that still apply), because a
// per-role removal has no distinct meaning in WL-REQ-123 and would need
// its own event type to stay honest.
//
// The rules fire in this order, and the order is part of the contract: an
// actor who holds no row is ErrNotFound; the project lead cannot be removed
// until the lead is handed off (WL-REQ-1605, ErrInvalidInput); a member who still
// owns open work is refused with every item named, so the caller's message
// carries the responsibility list (WL-REQ-123, WL-REQ-343). removedBy is
// recorded in the change log only — it is not a stored column, so an empty
// one on an open instance is simply an empty attribution, not a fabricated
// actor. now is unused: a removal deletes rows rather than stamping one, and
// the parameter is kept so both halves of the Crew mutation pair share one
// shape at every call site.
func RemoveParticipant(tx *sql.Tx, now time.Time, projectID, actorID, removedBy string, eventID int64) error {
	// The signature carries no context, matching AddParticipant and
	// AssignTask; the transaction was already opened against the caller's
	// context by RecordEvent, so cancellation still reaches these queries.
	ctx := context.Background()

	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	// Then lock the member's rows: the guards below decide whether the
	// delete may happen, and a concurrent add of a second role (or of the
	// lead flag) between the check and the delete would otherwise slip past
	// them.
	rows, err := tx.QueryContext(ctx,
		`SELECT role, is_lead FROM project_participants
		  WHERE project_id = $1 AND actor_id = $2
		  ORDER BY role
		    FOR UPDATE`,
		projectID, actorID)
	if err != nil {
		return fmt.Errorf("read crew rows for %s in project %s: %w", actorID, projectID, err)
	}
	var roles []string
	var isLead bool
	for rows.Next() {
		var role string
		var lead bool
		if err := rows.Scan(&role, &lead); err != nil {
			rows.Close()
			return fmt.Errorf("read crew rows for %s in project %s: %w", actorID, projectID, err)
		}
		roles = append(roles, role)
		if lead {
			isLead = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read crew rows for %s in project %s: %w", actorID, projectID, err)
	}
	rows.Close()

	if len(roles) == 0 {
		return notOnCrew(tx, actorID)
	}
	if isLead {
		return plainly(ErrInvalidInput, "%s leads this project; hand the lead off first, then remove them", actorName(tx, actorID))
	}

	// The same query the responsibility listing reads (WL-REQ-343), run on
	// this transaction so the guard and the listing can never disagree.
	open, err := openWorkOwnedBy(ctx, tx, projectID, actorID)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		items := make([]string, len(open))
		for i, w := range open {
			items[i] = fmt.Sprintf("%s (%s, %s)", w.ID, w.Kind, w.State)
			if w.Kind == "review" && !strings.Contains(w.ID, "#") {
				// A PR's id says what it is; "doc:12" does not.
				items[i] = w.Title + " " + items[i]
			}
		}
		return plainly(ErrInvalidInput, "%s still owns open work on this project; give it to somebody else or finish it first: %s",
			actorName(tx, actorID), strings.Join(items, ", "))
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM project_participants WHERE project_id = $1 AND actor_id = $2`,
		projectID, actorID,
	); err != nil {
		return fmt.Errorf("remove participant %s from project %s: %w", actorID, projectID, err)
	}

	return LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "crew", "op": "remove",
		"actor": actorID, "roles": roles, "lead": isLead, "by": removedBy,
	})
}
