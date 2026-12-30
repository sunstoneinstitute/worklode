package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/blobref"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/repourl"
	"github.com/sunstoneinstitute/worklode/internal/secrets"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

var validPriorities = ns.Set(model.TaskPriorities)

// invalidPriorityMsg and invalidConcernMsg are shared by every handler that
// gates on validPriorities / store.ValidConcern, for invalidKindMsg's reason:
// the message cannot drift from the set it describes.
const (
	invalidPriorityMsg = "invalid priority: must be critical, high, medium, or low"
	invalidConcernMsg  = "invalid concern: must be completeness, performance, usability, or security"
)

// refuseNUL answers 422 when a field of req, a request body that is a JSON
// object, holds a NUL character, and reports whether it did. JSON can carry one
// and neither a text nor a jsonb column can hold it.
func refuseNUL(w http.ResponseWriter, req any) bool {
	raw, err := json.Marshal(req)
	if err != nil || !bytes.Contains(raw, []byte(`\u0000`)) {
		return false
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if holdsNUL(fields[name]) {
			writeErr(w, http.StatusUnprocessableEntity, name+" holds a NUL character (\\u0000), which cannot be stored; remove it")
			return true
		}
	}
	return false
}

func holdsNUL(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.ContainsRune(v, 0)
	case []any:
		return slices.ContainsFunc(v, holdsNUL)
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(v)), holdsNUL)
	}
	return false
}

// validSecretNames rejects the request early with a clean message; the store
// re-checks (defense in depth for non-HTTP callers).
func validSecretNames(names []string) bool {
	for _, n := range names {
		if !secrets.ValidName(n) {
			return false
		}
	}
	return true
}

// invalidSecretNameMsg is shared by every handler that gates on
// validSecretNames, so the message cannot drift from the grammar. It names
// both halves of the contract: a caller told only the pattern after
// submitting PATH would read the rejection as a bug (WL-REQ-68).
const invalidSecretNameMsg = "invalid secret name: must match ^[A-Z][A-Z0-9_]*$ " +
	"and must not be loader-sensitive (LD_*, DYLD_*, PATH, IFS, ENV, BASH_ENV, PYTHONPATH, ...)"

// validKinds mirrors the tasks.kind CHECK constraint (migration 0025) and
// wlc:TaskKind in ns/concept.ttl. The list is generated from the Turtle by
// scripts/nsgen.py, so adding a kind is one commit over ns/concept.ttl, the
// regenerated internal/ns/gen.go, and the migration (WL-REQ-178).
var validKinds = ns.Set(ns.TaskKinds)

// invalidKindMsg is shared by every handler that gates on validKinds, so the
// message cannot drift from the set when a kind is added.
var invalidKindMsg = "invalid kind: must be " + ns.OrList(ns.TaskKinds)

var validEdgeTypes = ns.Set(ns.DeclaredEdges("task_edges"))

var invalidEdgeTypeMsg = "invalid edge type: must be " + ns.OrList(ns.DeclaredEdges("task_edges"))

// legacyEdgeTypes maps the pre-WL-REQ-1655 stored names to the ontology
// names, so an older lode binary keeps working against this server. The old
// name blocks is handled in resolveEdge, because it also points the other way.
var legacyEdgeTypes = map[string]string{
	"child_of": "childOf", "follow_up_to": "followUpTo", "duplicate_of": "duplicateOf",
}

// createTask handles POST /api/v1/tasks.
func (s *server) createTask(w http.ResponseWriter, r *http.Request) {
	var req model.CreateTaskInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if refuseNUL(w, req) {
		return
	}
	req.Parent = strings.TrimSpace(req.Parent)
	req.FollowUpTo = strings.TrimSpace(req.FollowUpTo)
	if strings.TrimSpace(string(req.Title)) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "title is required")
		return
	}
	if !validPriorities[req.Priority] {
		writeErr(w, http.StatusUnprocessableEntity, invalidPriorityMsg)
		return
	}
	req.Kind = s.normalizeTaskKind(req.Kind, "create")
	if !validKinds[req.Kind] {
		writeErr(w, http.StatusUnprocessableEntity, invalidKindMsg)
		return
	}
	if req.Concern != "" && !store.ValidConcern(req.Concern) {
		writeErr(w, http.StatusUnprocessableEntity, invalidConcernMsg)
		return
	}
	if !validSecretNames(req.Secrets) {
		writeErr(w, http.StatusUnprocessableEntity, invalidSecretNameMsg)
		return
	}
	if _, err := s.st.GetProject(r.Context(), req.Project); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if req.Parent != "" {
		// Named 404 here, ahead of the transaction: AddEdge's own lookup
		// inside RecordEvent stays the authority for everything else (same
		// project, no cycle, one parent per task, depth cap), but its
		// ErrNotFound would otherwise collide with GetProject's and be
		// reported as an anonymous 404.
		if _, err := s.st.GetTask(r.Context(), req.Parent); errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "parent not found: "+req.Parent)
			return
		}
	}
	if req.FollowUpTo != "" {
		// Named 404 for the same reason as Parent's: AddEdge's ErrNotFound
		// would otherwise be reported as an anonymous 404 indistinguishable
		// from the project lookup's.
		if _, err := s.st.GetTask(r.Context(), req.FollowUpTo); errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "follow_up_to not found: "+req.FollowUpTo)
			return
		}
	}
	type ruleKey struct {
		key    string
		number int64
	}
	governing := make([]ruleKey, 0, len(req.GovernedBy))
	for _, ref := range req.GovernedBy {
		cr, ok := designdoc.ParseRuleRef(ref)
		if !ok {
			writeErr(w, http.StatusBadRequest, "governed_by entries must look like WL-REQ-12, got "+ref)
			return
		}
		governing = append(governing, ruleKey{cr.Key, cr.Number})
	}

	if err := store.ValidDue(req.Due); err != nil {
		writeErr(w, http.StatusBadRequest, "due must be YYYY-MM-DD")
		return
	}

	actorID := actorIDFrom(r)
	now := s.st.Now()

	var created *model.Task
	err := s.recordEvent(r.Context(), "cli", "task.created", req,
		func(tx *sql.Tx, eventID int64) error {
			// Creating the task locks the project, and a parent comes before that.
			if req.Parent != "" {
				if err := store.LockTaskLines(tx, req.Parent); err != nil {
					return err
				}
			}
			t, err := store.CreateTask(tx, now, store.TaskInput{
				ProjectID: req.Project,
				Title:     string(req.Title),
				Body:      string(req.Body),
				Priority:  req.Priority,
				Kind:      req.Kind,
				Concern:   req.Concern,
				CreatedBy: actorID,
				Draft:     req.Draft,
				Skills:    req.Skills,
				Secrets:   req.Secrets,
				Due:       req.Due,
				Workflow:  req.Workflow,
			}, eventID)
			if err != nil {
				return err
			}
			created = t
			// The id is minted from the project counter here, after the
			// payload was marshalled, so the event names the task it created
			// from inside the same transaction (WL-RULE-179).
			if err := store.AttributeEventToTask(tx, eventID, t.ID); err != nil {
				return err
			}
			for _, g := range governing {
				ruleID, err := store.RuleIDByRef(tx, g.key, g.number)
				if err != nil {
					// A caller-supplied ref, not a missing task: RuleIDByRef's
					// bare ErrNotFound would otherwise map to the same 404 as
					// the task itself being missing (internal/store/AGENTS.md).
					if errors.Is(err, store.ErrNotFound) {
						return fmt.Errorf("governed_by names no rule %s: %w", designdoc.FormatRuleRef(g.key, g.number, ""), store.ErrInvalidInput)
					}
					return err
				}
				if err := store.RepairClassifications(tx, now, "task", t.ID, "rule", strconv.FormatInt(ruleID, 10),
					"governedBy", false, actorID, eventID); err != nil {
					return err
				}
				if err := store.Govern(tx, t.ID, ruleID, "manual", false, eventID); err != nil {
					return err
				}
			}
			if req.Parent != "" {
				// Same transaction as the insert: there is no window where
				// the child exists unparented.
				if err := s.addTaskEdge(tx, now, t.ID, req.Parent, "childOf", actorID, eventID); err != nil {
					return err
				}
			}
			if req.FollowUpTo != "" {
				if err := s.addTaskEdge(tx, now, t.ID, req.FollowUpTo, "followUpTo", actorID, eventID); err != nil {
					return err
				}
			}
			if err := store.ReconcileEmbedded(tx, now, t.ID,
				blobref.Extract(string(req.Body)), actorID); err != nil {
				return err
			}
			// Every kind may carry rows (WL-REQ-176), and a decision-kind
			// task with none is legal while its questions are still being
			// drafted. Same transaction as the insert: a task never exists
			// with half its questions posed.
			for _, d := range req.Decisions {
				if _, err := store.InsertDecision(tx, t.ID, d); err != nil {
					return err
				}
			}
			return nil
		})
	if err != nil {
		s.mapDecisionErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// edgesToJSON converts a task's outgoing and incoming store edges to their
// wire types, shared by getTask and listTasks' detail expansion so the two
// projections cannot drift. Always returns non-nil slices, even for nil
// input, so "edges" serializes as [] rather than null for an edgeless task.
func edgesToJSON(out, in []store.Edge) ([]model.TaskEdgeOut, []model.TaskEdgeIn) {
	outJSON := make([]model.TaskEdgeOut, 0, len(out))
	for _, e := range out {
		outJSON = append(outJSON, model.TaskEdgeOut{To: e.ToTask, Type: e.Type, Source: e.Source})
	}
	inJSON := make([]model.TaskEdgeIn, 0, len(in))
	for _, e := range in {
		inJSON = append(inJSON, model.TaskEdgeIn{From: e.FromTask, Type: e.Type, Source: e.Source})
	}
	return outJSON, inJSON
}

// getTask handles GET /api/v1/tasks/{id}. The response includes "lease" when
// the task has an active lease, so a CLI `show` can display the holder
// without a second request.
func (s *server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var p model.BodyParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wantBlocks, ok := asBlocks(w, p)
	if !ok {
		return
	}
	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	blocked, err := s.st.BlockedTaskIDs(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	out, in, err := s.st.ListEdges(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	decisions, err := s.st.ListDecisions(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	governed, err := s.st.GovernedBy(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	generated, err := s.st.GeneratedDocs(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	reviewers, err := s.st.TaskReviewers(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	entity, err := s.taskFieldEntity(r.Context(), subjectFrom(r), t)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.TaskDetail{Task: *t, Blocked: blocked[id], Decisions: decisions, GovernedBy: governed, Generated: generated, Reviewers: reviewers,
		FieldAccess: fieldAccess(subjectFrom(r), "task", entity)}
	if rev, err := s.st.ReviewForTask(r.Context(), id); err == nil {
		resp.Review = rev
	} else if !errors.Is(err, store.ErrNotFound) {
		s.mapStoreErr(w, err)
		return
	}
	resp.Edges.Out, resp.Edges.In = edgesToJSON(out, in)
	if resp.DeployWarnings, err = s.st.DeployWarnings(r.Context(), id); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if lease, err := s.st.ActiveLease(r.Context(), id); err == nil {
		l := toLeaseJSON(lease)
		resp.Lease = &l
		sessions, err := s.st.AgentSessionsForLease(r.Context(), lease.ID)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		resp.AgentSessions = sessions
	} else if !errors.Is(err, store.ErrNotFound) {
		s.mapStoreErr(w, err)
		return
	}

	parent, err := s.st.ParentOf(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	progress, err := s.st.ChildProgress(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp.Hierarchy.Progress = progress
	if resp.InlineRefs, err = s.st.InlineRefsOf(r.Context(), "task", id); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if parent != nil {
		resp.Hierarchy.Parent = &model.TaskParent{ID: parent.ID, Title: string(parent.Title), State: parent.State}
	}

	blobs, err := s.st.ListTaskBlobs(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp.Blobs = make([]model.TaskBlob, 0, len(blobs))
	for _, b := range blobs {
		b.URL = blobURL(b.Hash, b.Filename)
		resp.Blobs = append(resp.Blobs, b)
	}
	if wantBlocks {
		if resp.BlocksBody, err = bodyBlocks("task", t.Body); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// getTaskCost handles
// GET /api/v1/tasks/{id}/cost?from=&to=&children=: a task's accounted usage
// and cost (WL-RULE-179). children=true widens the scope to the
// task's childOf descendants, so a container task's own report is not
// always zero. No dedicated metric: this is an ordinary read with no derived
// outcome, so the generic http_requests_total / http_request_duration_seconds
// middleware (WL-REQ-32) is sufficient and WL-REQ-32's add-a-metric rule is
// deliberately not triggered.
func (s *server) getTaskCost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var p model.TaskCostParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	from, err := parseDay("from", p.From)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	to, err := parseDay("to", p.To)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	tc, err := s.st.TaskCost(r.Context(), id, p.Children, from, to)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.TaskCost{
		Task:             id,
		IncludesChildren: p.Children,
		Sessions:         tc.Sessions,
		Cost:             toCostReportJSON(&tc.CostReport),
	})
}

// listTasks handles
// GET /api/v1/tasks?project=&state=&priority=&kind=&parent=&assignee=&has_children=&repo=&updated_since=&plan_doc=&about_doc=&deleted=&detail=&tree=&root=.
// state is repeatable and/or comma-separated; has_children=true narrows to
// containers; updated_since is an RFC3339 instant that narrows to the tasks
// touched at or after it (the incremental fetch a polling mirror makes);
// plan_doc narrows to the tasks minted from that plan document — the query
// that is the plan's task set (WL-REQ-174, WL-RULE-162); about_doc narrows to the tasks
// that reference that document (WL-RULE-179); deleted=true switches the list
// from live tasks to tombstoned ones (WL-REQ-117); detail=true adds "blocked" and
// "edges" to each row (see model.TaskListDetail) at the cost of two extra
// bulk queries; tree=true answers with the hierarchy instead of a flat list
// (see listTaskTree), and root names the single container it covers.
func (s *server) listTasks(w http.ResponseWriter, r *http.Request) {
	var p model.TaskListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Normalised so `lode task list --kind spec` keeps returning the rows
	// migration 0025 rewrote to design, rather than an empty set.
	kind := s.normalizeTaskKind(p.Kind, "list")
	var states []string
	for _, v := range p.States {
		for _, part := range strings.Split(v, ",") {
			if pp := strings.TrimSpace(part); pp != "" {
				states = append(states, pp)
			}
		}
	}
	// The flat list leaves bodies out unless asked (WL-REQ-1846); an unknown
	// field is refused so a typo does not read as "this field is empty".
	withBody := false
	for _, v := range p.Include {
		for _, part := range strings.Split(v, ",") {
			switch f := strings.TrimSpace(part); f {
			case "":
			case "body":
				withBody = true
			default:
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("include: unknown field %q (known: body)", f))
				return
			}
		}
	}
	// tree=true answers with the hierarchy instead of a flat list, and is
	// checked before the remaining filters because it reads only project and
	// state (plus root); see listTaskTree.
	if p.Tree {
		s.listTaskTree(w, r, p, states)
		return
	}
	// The repo filter takes any remote URL form as well as owner/name, and is
	// normalized here rather than in the client for resolveProjectByRemote's
	// reason: a normalization fix must ship without a client upgrade.
	var repo string
	if p.Repo != "" {
		var err error
		if repo, err = repourl.Normalize(p.Repo); err != nil {
			writeErr(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	// A watermark that is not a timestamp is refused rather than dropped: an
	// ignored one looks like a working incremental sync while returning
	// everything, which the client would then take as "all of this changed".
	var updatedSince time.Time
	if p.UpdatedSince != "" {
		var err error
		if updatedSince, err = time.Parse(time.RFC3339, p.UpdatedSince); err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "updated_since must be an RFC3339 timestamp, e.g. 2026-08-18T09:30:00Z")
			return
		}
	}
	// A plan_doc that does not parse is refused rather than ignored, the same
	// stance updated_since takes: silently dropping it would read as "no
	// tasks minted" instead of "the query was malformed". PlanDoc is a
	// pointer so an explicit non-positive value (including 0) can be told
	// apart from the parameter being absent and refused the same way it was
	// before the params struct existed.
	var planDoc int64
	if p.PlanDoc != nil {
		if *p.PlanDoc <= 0 {
			writeErr(w, http.StatusBadRequest, "plan_doc must be a positive integer")
			return
		}
		planDoc = *p.PlanDoc
	}
	// Same stance as plan_doc.
	var aboutDoc int64
	if p.AboutDoc != nil {
		if *p.AboutDoc <= 0 {
			writeErr(w, http.StatusBadRequest, "about_doc must be a positive integer")
			return
		}
		aboutDoc = *p.AboutDoc
	}
	tasks, err := s.st.ListTasks(r.Context(), store.TaskFilter{
		Project:   p.Project,
		States:    states,
		Priority:  p.Priority,
		Kind:      kind,
		Parent:    p.Parent,
		Milestone: p.Milestone,
		Assignee:  p.Assignee,
		Repo:      repo,

		HasChildren:  p.HasChildren,
		UpdatedSince: updatedSince,
		PlanDoc:      planDoc,
		AboutDoc:     aboutDoc,
		Deleted:      p.Deleted,
		OmitBody:     !withBody,
	})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if !p.Detail {
		resp := model.TaskListResponse{Tasks: make([]model.Task, 0, len(tasks))}
		resp.Tasks = append(resp.Tasks, tasks...)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	s.observeListExpansion("tasks", "detail")

	ids := make([]string, 0, len(tasks))
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
	}
	blocked, err := s.st.BlockedTaskIDs(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	edges, err := s.st.ListEdgesForTasks(r.Context(), ids)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.TaskListDetailResponse{Tasks: make([]model.TaskListDetail, 0, len(tasks))}
	for i := range tasks {
		row := model.TaskListDetail{Task: tasks[i], Blocked: blocked[tasks[i].ID]}
		te := edges[tasks[i].ID]
		row.Edges.Out, row.Edges.In = edgesToJSON(te.Out, te.In)
		resp.Tasks = append(resp.Tasks, row)
	}
	writeJSON(w, http.StatusOK, resp)
}

// listTaskTree answers GET /api/v1/tasks?tree=true&project=&state=&root=
// with model.TaskTreeResponse: every container in scope, its derived
// progress, and its direct children, in one response. Without it a client
// rendering the hierarchy fetches the containers and then one child list per
// container — an N+1 against this endpoint (WL-169).
//
// project and state narrow which containers appear, exactly as they narrow
// the flat list; children come back whatever their state, so the progress
// counts and the listed children describe the same set. root reports that one
// task and its children instead, whatever its own parentage. The other list
// filters do not apply and are ignored.
func (s *server) listTaskTree(w http.ResponseWriter, r *http.Request, p model.TaskListParams, states []string) {
	s.observeListExpansion("tasks", "tree")
	nodes, err := s.st.TaskTree(r.Context(), store.TaskTreeFilter{
		Project: p.Project,
		States:  states,
		Root:    p.Root,
	})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.TaskTreeResponse{Nodes: make([]model.TaskTreeNode, 0, len(nodes))}
	for _, n := range nodes {
		// [] rather than null for a container whose children are all
		// tombstoned, so a client can range over the field unconditionally.
		if n.Children == nil {
			n.Children = []model.Task{}
		}
		resp.Nodes = append(resp.Nodes, n)
	}
	writeJSON(w, http.StatusOK, resp)
}

// patchStateFrom maps the states PATCH may move a task into to the required
// current state. Only lease-free transitions are allowed here: "ready"
// publishes a draft, "in_progress" reworks a task whose review requested
// changes, "in_review" is the human submit-for-review manual route (a task
// with no PR, moved by assign/start rather than claim). The GitHub PR webhook
// (internal/hooks/github.go) is the automatic route to in_review for
// PR-backed tasks. Every other transition has a dedicated endpoint (claim,
// release, state, abandon, reopen) that also manages the task's lease.
var patchStateFrom = map[string]string{
	"ready":       "draft",
	"in_progress": "in_review",
	"in_review":   "in_progress",
}

// taskFieldEntity is a task as field decisions read it (WL-REQ-1889).
func (s *server) taskFieldEntity(ctx context.Context, sub Subject, t *model.Task) (fieldEntity, error) {
	roles, err := s.projectRoles(ctx, sub, "task", t.Project)
	if err != nil {
		return fieldEntity{}, err
	}
	stored := map[string]string{"kind": t.Kind}
	if t.PlanDoc != 0 {
		stored["plan"] = strconv.FormatInt(t.PlanDoc, 10)
	}
	return fieldEntity{Status: t.State, Stored: stored, Roles: roles}, nil
}

// taskGuardedFields is the fieldGrants-listed part of a PATCH body, in the
// form taskFieldEntity stores it.
func taskGuardedFields(req model.EditTaskInput, planDoc int64) map[string]string {
	sent := map[string]string{}
	if req.Kind != nil {
		sent["kind"] = *req.Kind
	}
	if req.Plan != nil {
		sent["plan"] = strconv.FormatInt(planDoc, 10)
	}
	return sent
}

// patchTask handles PATCH /api/v1/tasks/{id}: updates only the sent fields.
// An optional "state" field requests a state transition in the same event;
// see patchStateFrom for the three transitions PATCH may perform.
func (s *server) patchTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EditTaskInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Blocks != nil {
		md, ok := blocksMarkdown(w, req.Body != nil, req.Blocks)
		if !ok {
			return
		}
		req.Body, req.Blocks = &md, nil
	}
	if refuseNUL(w, req) {
		return
	}
	if req.Title == nil && req.Body == nil && req.Priority == nil && req.Concern == nil &&
		req.NeedsDecomposition == nil && req.HumanOnly == nil && req.State == nil &&
		req.Secrets == nil && req.Artifacts == nil && req.Kind == nil && req.Milestone == nil &&
		req.Plan == nil && req.Due == nil && !req.Deliverables.Set && req.Workflow == nil {
		writeErr(w, http.StatusUnprocessableEntity, "no fields to update")
		return
	}
	// The workflow says which steps the task has to take, review among them, so
	// the agent working on the task does not get to choose it.
	if sub := subjectFrom(r); req.Workflow != nil && sub.TaskID != "" {
		d := Decision{Reason: "task_scope"}
		s.observeAuthz(permTaskWrite, d)
		s.logDenial(r, sub, permTaskWrite, d)
		writeErr(w, http.StatusForbidden, "token is scoped to task "+sub.TaskID+
			" and cannot change the workflow the task follows; ask a person to change it")
		return
	}
	if req.Due != nil {
		if err := store.ValidDue(*req.Due); err != nil {
			writeErr(w, http.StatusBadRequest, "due must be YYYY-MM-DD")
			return
		}
	}
	if req.Title != nil && strings.TrimSpace(string(*req.Title)) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "title must not be blank")
		return
	}
	if req.Kind != nil {
		normalized := s.normalizeTaskKind(*req.Kind, "edit")
		if !validKinds[normalized] {
			writeErr(w, http.StatusUnprocessableEntity, invalidKindMsg)
			return
		}
		// The store checks kind mutability under the task row lock.
		req.Kind = &normalized
	}
	if req.Priority != nil && !validPriorities[*req.Priority] {
		writeErr(w, http.StatusUnprocessableEntity, invalidPriorityMsg)
		return
	}
	if req.Concern != nil && *req.Concern != "" && *req.Concern != "none" && !store.ValidConcern(*req.Concern) {
		writeErr(w, http.StatusUnprocessableEntity, invalidConcernMsg)
		return
	}
	if req.Secrets != nil && !validSecretNames(*req.Secrets) {
		writeErr(w, http.StatusUnprocessableEntity, invalidSecretNameMsg)
		return
	}
	if req.Artifacts != nil {
		if msg := validateArtifacts(*req.Artifacts); msg != "" {
			writeErr(w, http.StatusUnprocessableEntity, msg)
			return
		}
	}
	if req.Milestone != nil && *req.Milestone == "none" {
		empty := ""
		req.Milestone = &empty
	}
	// planDoc is resolved outside the transaction the same way `--plan` on
	// `task list` resolves one (ref, id or slug, WL-REQ-174): store.ResolveDocRef.
	// SetTaskPlan re-checks kind and project once the id
	// is known, since a ref can resolve to a document that is not a plan.
	var planDoc int64
	if req.Plan != nil {
		ref := strings.TrimSpace(*req.Plan)
		if ref == "" {
			writeErr(w, http.StatusUnprocessableEntity, "plan must not be blank")
			return
		}
		d, err := s.resolveAnyDocRef(r.Context(), ref)
		if err != nil {
			s.mapDocRefErr(w, err)
			return
		}
		planDoc = d.ID
	}
	if sent := taskGuardedFields(req, planDoc); len(sent) > 0 {
		t, err := s.st.GetTask(r.Context(), id)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		entity, err := s.taskFieldEntity(r.Context(), subjectFrom(r), t)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		if s.refuseFields(w, r, permTaskWrite, refusedFields(subjectFrom(r), "task", entity, sent)) {
			return
		}
	}
	var stateFrom string
	if req.State != nil {
		var ok bool
		stateFrom, ok = patchStateFrom[*req.State]
		if !ok {
			writeErr(w, http.StatusUnprocessableEntity,
				`state must be "ready" (from draft), "in_progress" (from in_review), or "in_review" (from in_progress); use the claim, release, state, or abandon endpoints for other transitions`)
			return
		}
	}

	err := s.recordTaskEvent(r.Context(), "cli", "task.updated", id, req,
		func(tx *sql.Tx, eventID int64) error {
			if req.Workflow != nil {
				if err := store.SetTaskWorkflow(tx, s.st.Now(), id, *req.Workflow); err != nil {
					return err
				}
			}
			if err := store.CheckBodySave(tx, "task", id, req.LockSession, req.IfBodySHA256); err != nil {
				return err
			}
			// Ahead of the other fields, to lock the named deliverables before the
			// task, the order a rename takes them in.
			if req.Deliverables.Set {
				if err := store.SetTaskDeliverables(tx, s.st.Now(), id, req.Deliverables.Refs, eventID); err != nil {
					return err
				}
			}
			if err := store.UpdateTaskFields(tx, s.st.Now(), id, req.Title, req.Body, req.Priority, req.Concern, req.Secrets, req.NeedsDecomposition, req.HumanOnly, req.Kind, req.Milestone, req.Due); err != nil {
				return err
			}
			if req.Plan != nil {
				if err := store.SetTaskPlan(tx, s.st.Now(), id, planDoc, eventID); err != nil {
					return err
				}
			}
			for field, val := range map[string]*string{
				"title": (*string)(req.Title), "body": (*string)(req.Body), "priority": req.Priority, "concern": req.Concern,
				"kind": req.Kind, "milestone": req.Milestone, "due": req.Due,
				"workflow": req.Workflow,
			} {
				if val == nil {
					continue
				}
				if err := store.LogChange(tx, "task", id, eventID,
					map[string]string{"field": field, "new": *val}); err != nil {
					return err
				}
			}
			if req.Secrets != nil {
				if err := store.LogChange(tx, "task", id, eventID,
					map[string]any{"field": "secrets", "new": *req.Secrets}); err != nil {
					return err
				}
			}
			if req.Artifacts != nil {
				for _, a := range *req.Artifacts {
					if err := store.DeclareArtifact(tx, s.st.Now(), "task", id, "address", strings.TrimSpace(a)); err != nil {
						return err
					}
				}
				if err := store.LogChange(tx, "task", id, eventID,
					map[string]any{"field": "artifacts", "new": *req.Artifacts}); err != nil {
					return err
				}
			}
			if req.State != nil {
				// Transition reads the current state inside the tx and fails
				// with ErrBadTransition (422) unless it equals stateFrom. It
				// also writes the state_log row.
				if err := store.Transition(tx, s.st.Now(), id, stateFrom, *req.State, eventID); err != nil {
					return err
				}
			}
			// Reconcile against the body as stored, not as patched: a PATCH
			// that leaves the body alone must still reconcile against the
			// body that is actually there.
			body, err := store.TaskBody(tx, id)
			if err != nil {
				return err
			}
			if err := store.ReconcileEmbedded(tx, s.st.Now(), id,
				blobref.Extract(body), actorIDFrom(r)); err != nil {
				return err
			}
			return nil
		})
	if req.Milestone != nil {
		s.observeMilestoneChange("task_attach", err)
	}
	if err != nil {
		s.mapSaveErr(w, r, err)
		return
	}
	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// resolveEdge validates an edge request against the {id} path task and
// returns the (from, to) endpoints, rewriting a legacy type name in req.
// "A blocks B" from an older client reads as "B dependsOn A" (WL-REQ-1655). A
// written response means failure.
func resolveEdge(w http.ResponseWriter, id string, req *model.EdgeInput) (from, to string, ok bool) {
	if t, ok := legacyEdgeTypes[req.Type]; ok {
		req.Type = t
	}
	if (req.To == nil) == (req.From == nil) {
		writeErr(w, http.StatusUnprocessableEntity, "exactly one of to/from must be set")
		return "", "", false
	}
	blocks := req.Type == "blocks"
	if blocks {
		req.Type = "dependsOn"
	}
	if !validEdgeTypes[req.Type] {
		writeErr(w, http.StatusUnprocessableEntity, invalidEdgeTypeMsg)
		return "", "", false
	}
	if req.To != nil {
		from, to = id, *req.To
	} else {
		from, to = *req.From, id
	}
	if blocks {
		from, to = to, from
	}
	if from == to {
		writeErr(w, http.StatusUnprocessableEntity, "self-edge not allowed")
		return "", "", false
	}
	return from, to, true
}

// storedEdge returns the stored edge from -> to of the first of types that has
// one, store.ErrNotFound when none does.
func (s *server) storedEdge(ctx context.Context, from, to string, types ...string) (store.Edge, error) {
	out, _, err := s.st.ListEdges(ctx, from)
	if err != nil {
		return store.Edge{}, err
	}
	for _, typ := range types {
		for _, e := range out {
			if e.ToTask == to && e.Type == typ {
				return e, nil
			}
		}
	}
	return store.Edge{}, store.ErrNotFound
}

// otherKindsMsg says which dependency edges from has on to when it has none of
// kind typ, with the --stage that removes each. "" when the pair has none.
func (s *server) otherKindsMsg(ctx context.Context, from, to, typ string) (string, error) {
	out, _, err := s.st.ListEdges(ctx, from)
	if err != nil {
		return "", err
	}
	var has []string
	for _, e := range out {
		if e.ToTask != to || !ns.IsDependency(e.Type) {
			continue
		}
		has = append(has, fmt.Sprintf("%s (--stage %s)", e.Type, model.DependencyStage(e.Type)))
	}
	if has == nil {
		return "", nil
	}
	return fmt.Sprintf("%s has no %s edge to %s; it has %s", from, typ, to, strings.Join(has, ", ")), nil
}

// addEdge handles POST /api/v1/tasks/{id}/edges. dependsOn names no kind and is
// stored as buildDependsOn, the default kind (WL-REQ-1901); a pair that still
// holds a legacy dependsOn row already has that edge. WL-1555 removes this
// acceptance along with the type.
func (s *server) addEdge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EdgeInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	from, to, ok := resolveEdge(w, id, &req)
	if !ok {
		return
	}

	if req.Type == "dependsOn" {
		_, err := s.storedEdge(r.Context(), from, to, "dependsOn")
		if err == nil {
			err = fmt.Errorf("edge %s dependsOn %s: %w", from, to, store.ErrEdgeExists)
		}
		if !errors.Is(err, store.ErrNotFound) {
			s.mapStoreErr(w, err)
			return
		}
		req.Type = "buildDependsOn"
	}

	err := s.recordEvent(r.Context(), "cli", "task.edge_added",
		map[string]string{"from": from, "to": to, "type": req.Type, "source": "manual"},
		func(tx *sql.Tx, eventID int64) error {
			return s.addTaskEdge(tx, s.st.Now(), from, to, req.Type, actorIDFrom(r), eventID)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, model.Edge{From: from, To: to, Type: req.Type})
}

// addTaskEdge is a person's task edge write: it records the write's outcome on
// the classifier's verdicts for the pair, then writes the edge (WL-REQ-1858).
func (s *server) addTaskEdge(tx *sql.Tx, now time.Time, from, to, typ, actor string, eventID int64) error {
	if err := store.RepairClassifications(tx, now, "task", from, "task", to, typ, false, actor, eventID); err != nil {
		return err
	}
	return store.AddEdge(tx, now, from, to, typ, "manual", eventID)
}

// removeEdge handles DELETE /api/v1/tasks/{id}/edges. dependsOn names no
// kind and removes one row: the legacy dependsOn row, else the buildDependsOn
// row, else the specDependsOn row an escalation wrote. buildDependsOn removes its
// own row, else the legacy one. It never removes two: the data migration posts
// the new row and then deletes the old one (WL-REQ-1907).
func (s *server) removeEdge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EdgeInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	from, to, ok := resolveEdge(w, id, &req)
	if !ok {
		return
	}

	types := []string{req.Type}
	switch req.Type {
	case "dependsOn":
		types = append(types, "buildDependsOn", "specDependsOn")
	case "buildDependsOn":
		// A row stored before the kinds is a build dependency (WL-REQ-1901).
		types = append(types, "dependsOn")
	}
	edge, err := s.storedEdge(r.Context(), from, to, types...)
	if errors.Is(err, store.ErrNotFound) && ns.IsDependency(req.Type) {
		msg, lerr := s.otherKindsMsg(r.Context(), from, to, req.Type)
		if lerr != nil {
			s.mapStoreErr(w, lerr)
			return
		}
		if msg != "" {
			writeErr(w, http.StatusNotFound, msg)
			return
		}
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	err = s.recordEvent(r.Context(), "cli", "task.edge_removed",
		map[string]string{"from": from, "to": to, "type": edge.Type, "source": edge.Source},
		func(tx *sql.Tx, eventID int64) error {
			if err := store.RepairClassifications(tx, s.st.Now(), "task", from, "task", to, edge.Type,
				true, actorIDFrom(r), eventID); err != nil {
				return err
			}
			return store.RemoveEdge(tx, from, to, edge.Type, eventID)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setTaskSkills handles PUT /api/v1/tasks/{id}/skills: replaces the task's
// pinned skill names, always surfaced in a recommendation regardless of
// embedding similarity.
func (s *server) setTaskSkills(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.SetSkillsInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}

	err := s.recordTaskEvent(r.Context(), "cli", "task.skills_set", id, req,
		func(tx *sql.Tx, _ int64) error {
			return store.SetTaskSkills(tx, s.st.Now(), id, req.Skills)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// Read back the stored (cleaned: trimmed, deduped) list rather than
	// echoing the raw request, so the response never lies about what was
	// actually persisted.
	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.TaskSkills{Skills: t.Skills})
}

// setTaskReviewers handles POST /api/v1/tasks/{id}/reviewers: replaces the
// task's reviewer roster wholesale (WL-REQ-1323) and answers with the stored
// roster.
func (s *server) setTaskReviewers(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.SetTaskReviewersInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID := actorIDFrom(r)
	err := s.recordTaskEvent(r.Context(), "cli", "task.reviewers_set", id, req,
		func(tx *sql.Tx, eventID int64) error {
			return store.SetTaskReviewers(tx, s.st.Now(), id, actorID, req.Reviewers, eventID)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	reviewers, err := s.st.TaskReviewers(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.TaskReviewers{Reviewers: reviewers})
}

// publishTasksFromPage handles POST /projects/{id}/tasks/publish: the task
// page's and a plan page's Publish button, performing `lode task publish`
// (draft -> ready) through the page-script write gate (WL-REQ-1338). The body
// names one task, or a plan whose draft tasks are all published.
//
// The refusals mirror progressAccept's. A task or plan of another project is
// a 404, because the route is project-scoped. A task that is not draft, or a
// plan with no draft task, is a 409: the button is drawn only on a draft, so
// the request came from a stale page.
//
// Each task moves in its own event, so a bulk publish refused part way leaves
// the tasks before the refusal published and names how many.
func (s *server) publishTasksFromPage(w http.ResponseWriter, r *http.Request) {
	var body model.TaskPublishInput
	_, project, ok := s.beginJSONPost(w, r, "publish", &body)
	if !ok {
		return
	}
	ctx := r.Context()
	fail := func(err error) {
		s.observeProgressWrite("publish", progressWriteOutcome(err))
		s.mapStoreErr(w, err)
	}
	refuse := func(code int, outcome, msg string) {
		s.observeProgressWrite("publish", outcome)
		writeErr(w, code, msg)
	}

	var ids []string
	switch {
	case body.Task != "" && body.Plan == 0:
		t, err := s.st.GetTask(ctx, body.Task)
		if err != nil {
			fail(err)
			return
		}
		if t.Project != project.ID {
			refuse(http.StatusNotFound, "refused", "not found")
			return
		}
		if t.State != "draft" {
			refuse(http.StatusConflict, "conflict", fmt.Sprintf("%s is %s, not draft", t.ID, t.State))
			return
		}
		ids = []string{t.ID}
	case body.Plan != 0 && body.Task == "":
		doc, err := s.st.GetDoc(ctx, body.Plan)
		if err != nil {
			fail(err)
			return
		}
		if doc.Project != project.ID || doc.Kind != "plan" {
			refuse(http.StatusNotFound, "refused", "not found")
			return
		}
		tasks, err := s.st.ListTasks(ctx, store.TaskFilter{
			Project: project.ID, PlanDoc: doc.ID, States: []string{"draft"},
		})
		if err != nil {
			fail(err)
			return
		}
		if len(tasks) == 0 {
			refuse(http.StatusConflict, "conflict", fmt.Sprintf("plan %d has no draft tasks", doc.ID))
			return
		}
		for _, t := range tasks {
			ids = append(ids, t.ID)
		}
	default:
		refuse(http.StatusUnprocessableEntity, "refused", "name one task or one plan")
		return
	}

	for i, id := range ids {
		err := s.recordTaskEvent(ctx, "web", "task.transition", id,
			map[string]string{"from": "draft", "to": "ready", "route": "tasks/publish"},
			func(tx *sql.Tx, eventID int64) error {
				return store.Transition(tx, s.st.Now(), id, "draft", "ready", eventID)
			})
		switch {
		case err == nil:
			continue
		// The task left draft between the read above and the write.
		case errors.Is(err, store.ErrBadTransition), errors.Is(err, store.ErrInvalidInput):
			refuse(http.StatusConflict, "conflict", fmt.Sprintf("%s: %v (published %d before it)", id, err, i))
		default:
			fail(err)
		}
		return
	}
	s.observeProgressWrite("publish", "ok")
	writeJSON(w, http.StatusOK, model.TaskPublishResponse{Published: ids})
}

// taskRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var taskRouteDocs = map[string]routeDoc{
	"POST /api/v1/tasks": {
		summary:   "Create a task; due, when set, is YYYY-MM-DD",
		request:   model.CreateTaskInput{},
		responses: map[int]any{http.StatusCreated: model.Task{}},
	},
	// listTasks also answers tree=true with model.TaskTreeResponse (via
	// listTaskTree) and detail=true with model.TaskListDetailResponse; this
	// documents the flat, non-detail default response.
	"GET /api/v1/tasks": {
		summary:   "List tasks, optionally as a hierarchy or with detail",
		responses: map[int]any{http.StatusOK: model.TaskListResponse{}},
		params:    model.TaskListParams{},
	},
	"GET /api/v1/tasks/{id}": {
		summary:   "Get a task's full detail; ?as=blocks adds its body as editor blocks",
		responses: map[int]any{http.StatusOK: model.TaskDetail{}},
		params:    model.BodyParams{},
	},
	"GET /api/v1/tasks/{id}/cost": {
		summary:   "Get a task's accounted usage and cost",
		responses: map[int]any{http.StatusOK: model.TaskCost{}},
		params:    model.TaskCostParams{},
	},
	"PATCH /api/v1/tasks/{id}": {
		summary:   "Update a task's fields; due is YYYY-MM-DD, and \"\" clears it; deliverables is the task's done declaration, where null inherits the project's default and [] declares nothing; the body is Markdown or editor blocks",
		request:   model.EditTaskInput{},
		responses: map[int]any{http.StatusOK: model.Task{}, http.StatusForbidden: model.ErrorResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{}, http.StatusConflict: bodySaveConflict},
	},
	"PUT /api/v1/tasks/{id}/skills": {
		summary:   "Set a task's pinned skills",
		request:   model.SetSkillsInput{},
		responses: map[int]any{http.StatusOK: model.TaskSkills{}},
	},
	"POST /api/v1/tasks/{id}/reviewers": {
		summary:   "Replace a task's reviewer roster; every reviewer must be an existing actor and the task must not be closed",
		request:   model.SetTaskReviewersInput{},
		responses: map[int]any{http.StatusOK: model.TaskReviewers{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/tasks/{id}/edges": {
		summary:   "Add an edge from or to a task; a dependency is specDependsOn, buildDependsOn or deployDependsOn, and dependsOn is stored as buildDependsOn",
		request:   model.EdgeInput{},
		responses: map[int]any{http.StatusCreated: model.Edge{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"DELETE /api/v1/tasks/{id}/edges": {
		summary:   "Remove an edge from or to a task; dependsOn removes one specDependsOn or buildDependsOn dependency",
		request:   model.EdgeInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
}
