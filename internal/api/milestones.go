// milestones.go serves WL-REQ-120's milestone over the JSON API: one
// ordered container in a project, holding tasks and deliverables. The
// promotion transaction mints a project's default set in bulk.
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// recordMilestone writes one milestone through RecordEvent, so the event log
// carries the fact and the source names the surface it came from ("cli" for
// the JSON API), matching deliverables.go's recordDeliverable.
//
// The payload spelling is pinned by the milestones plan:
// {project, id, title, position, created_by}. Three of those are only known
// once the transaction has run — the minted id, the trimmed title, and a
// position 0 resolved against the project's existing milestones — so they are
// merged in from apply the way task.created merges its task id.
func (s *server) recordMilestone(ctx context.Context, source, projectID, title string, position int, sub Subject) (*model.Milestone, error) {
	now := s.st.Now()

	var created *model.Milestone
	if err := s.recordEvent(ctx, source, "milestone.created", map[string]string{
		"project":    projectID,
		"created_by": sub.ActorID,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requirePlanAuthority(tx, "project", projectID, sub); err != nil {
			return err
		}
		m, err := store.CreateMilestone(tx, now, projectID, title, position, sub.ActorID)
		if err != nil {
			return err
		}
		if err := store.MergeEventPayload(tx, eventID, map[string]any{
			"id":       m.ID,
			"title":    m.Title,
			"position": strconv.Itoa(m.Position),
		}); err != nil {
			return err
		}
		created = m
		return nil
	}); err != nil {
		return nil, err
	}
	return created, nil
}

// listProjectMilestones handles GET
// /api/v1/projects/{id}/milestones[?children=true]. It loads the project
// first, so an unknown project 404s the way listProjectDeliverables' does
// rather than returning an empty list for a project that was never there.
func (s *server) listProjectMilestones(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var p model.MilestoneListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	items, err := s.st.ListMilestones(r.Context(), projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.MilestoneListResponse{Milestones: items}
	if p.Children {
		if err := s.addMilestoneChildren(r.Context(), projectID, items); err != nil {
			s.mapStoreErr(w, err)
			return
		}
		resp.ReportStates = model.ArtifactStates
	}
	writeJSON(w, http.StatusOK, resp)
}

// addMilestoneChildren sets each milestone's children, read the way its
// progress was derived.
func (s *server) addMilestoneChildren(ctx context.Context, projectID string, milestones []model.Milestone) error {
	tasks, deliverables, err := s.st.ListMilestoneChildren(ctx, projectID)
	if err != nil {
		return err
	}
	for i, m := range milestones {
		// One read per milestone: references cross project boundaries
		// (WL-REQ-122), so they are not in ListMilestoneChildren's
		// project-scoped result.
		// ponytail: a project holds a handful of milestones; batch it if that
		// stops being true.
		refs, err := s.st.MilestoneDeliverableRefs(ctx, m.ID)
		if err != nil {
			return err
		}
		children := model.MilestoneChildren{
			Tasks:        append([]model.Task{}, tasks[m.ID]...),
			Deliverables: append([]model.Deliverable{}, deliverables[m.ID]...),
			References:   refs,
		}
		for j := range children.Tasks {
			children.Tasks[j].Body = ""
		}
		milestones[i].Children = &children
	}
	return nil
}

// getMilestone handles GET /api/v1/milestones/{id}.
func (s *server) getMilestone(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetMilestone(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	refs, err := s.st.InlineRefsOf(r.Context(), actorIDFrom(r), "milestone", d.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	d.InlineRefs = refs
	writeJSON(w, http.StatusOK, d)
}

// createMilestone handles POST /api/v1/projects/{id}/milestones. Validation
// lives in store.CreateMilestone so no caller can drift into accepting a
// different milestone; mapStoreErr turns its refusals into 422 (bad title or
// position) and 404 (unknown project).
func (s *server) createMilestone(w http.ResponseWriter, r *http.Request) {
	var req model.CreateMilestoneInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	created, err := s.recordMilestone(r.Context(), "cli", r.PathValue("id"),
		string(req.Title), req.Position, subjectFrom(r))
	s.observeMilestoneChange("create", err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// recordMilestoneDelete removes one milestone through RecordEvent under
// "milestone.deleted", the mirror of recordMilestone. The payload names the
// row that went and everything the delete let go of — the tasks it detached,
// the deliverables it deleted under cascade, the references it dropped. After
// the commit the log is the only record of a grouping that is not derivable
// from anything else.
func (s *server) recordMilestoneDelete(ctx context.Context, source, id string, cascade bool, sub Subject) (*model.MilestoneDeletion, error) {
	var out *model.MilestoneDeletion
	if err := s.recordEvent(ctx, source, "milestone.deleted", map[string]any{
		"id": id, "deleted_by": sub.ActorID, "cascade": cascade,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requirePlanAuthority(tx, "milestone", id, sub); err != nil {
			return err
		}
		got, err := store.DeleteMilestone(tx, id, cascade)
		if err != nil {
			return err
		}
		if err := store.MergeEventPayload(tx, eventID, map[string]any{
			"project":              got.Milestone.Project,
			"title":                got.Milestone.Title,
			"position":             strconv.Itoa(got.Milestone.Position),
			"tasks_detached":       got.Tasks,
			"deliverables_deleted": got.Deleted,
			"references_dropped":   got.References,
		}); err != nil {
			return err
		}
		out = got
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// deleteMilestone handles DELETE /api/v1/milestones/{id}[?cascade=true]. The
// 200 body is the record of what the delete let go of, because the grouping
// survives nowhere else. A milestone that still holds children without
// cascade, and a cascade refused by a deliverable's approvals, both come back
// as 422 naming what to do about it, and nothing is committed.
func (s *server) deleteMilestone(w http.ResponseWriter, r *http.Request) {
	var p model.MilestoneDeleteParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	deleted, err := s.recordMilestoneDelete(r.Context(), "cli", r.PathValue("id"), p.Cascade, subjectFrom(r))
	s.observeMilestoneChange(milestoneDeleteAction(p.Cascade), err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deleted)
}

// milestoneDeleteAction splits the delete counter by whether the cascade ran,
// so an operator can see how often a milestone took its deliverables with it.
func milestoneDeleteAction(cascade bool) string {
	if cascade {
		return "delete_cascade"
	}
	return "delete"
}

// milestoneRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var milestoneRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/milestones": {
		summary:   "List a project's milestones",
		responses: map[int]any{http.StatusOK: model.MilestoneListResponse{}},
		params:    model.MilestoneListParams{},
	},
	"POST /api/v1/projects/{id}/milestones": {
		summary:   "Create a milestone on a project",
		request:   model.CreateMilestoneInput{},
		responses: map[int]any{http.StatusCreated: model.Milestone{}},
	},
	"GET /api/v1/milestones/{id}": {
		summary:   "Get a milestone and its children",
		responses: map[int]any{http.StatusOK: model.MilestoneDetail{}},
	},
	"DELETE /api/v1/milestones/{id}": {
		summary:   "Delete a milestone",
		responses: map[int]any{http.StatusOK: model.MilestoneDeletion{}},
		params:    model.MilestoneDeleteParams{},
	},
}
