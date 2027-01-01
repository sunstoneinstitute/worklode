// decisions.go serves WL-REQ-176's posed question over the JSON API: reading
// the rows a task poses, adding one, editing an unanswered one, and recording
// the answer that closes it.
package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// listDecisions handles GET /api/v1/tasks/{id}/decisions: the questions the
// task poses, in authored order, empty while none are posed. An unknown task
// is a 404 rather than an empty list, so a mistyped id is visible.
func (s *server) listDecisions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.st.GetTask(r.Context(), id); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	rows, err := s.st.ListDecisions(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if rows == nil {
		rows = []model.Decision{}
	}
	writeJSON(w, http.StatusOK, rows)
}

// listProjectDecisions handles GET /api/v1/projects/{id}/decisions: every
// question the project's tasks pose, open ones first, each with whether the
// caller may answer it and why not.
func (s *server) listProjectDecisions(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("id")
	sub := subjectFrom(r)
	rows, err := s.st.ListProjectDecisions(r.Context(), project, sub.ActorID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	keys := s.projectKeys(r.Context(), project)
	out := make([]model.ProjectDecision, 0, len(rows))
	for _, row := range rows {
		d := row.ProjectDecision
		d.SHA256 = store.DecisionSHA256(d.Decision)
		if d.Decide != nil && !d.Decide.Allowed {
			d.Decide.Reason = answerRefusal(row, sub)
		}
		if doc := row.Accepting; doc != nil {
			d.Accepts = &model.SentencePart{Text: doc.FormatRef(), URL: docPath(*doc)}
		}
		for _, field := range []struct {
			body   model.Markdown
			blocks *[]model.EditorBlock
		}{{d.Question, &d.QuestionBlocks}, {d.Context, &d.ContextBlocks}} {
			if field.body == "" {
				continue
			}
			bb, err := bodyBlocks("task", field.body, mdblocks.Reading())
			if err != nil {
				s.mapStoreErr(w, fmt.Errorf("read decision %s/%s: %w", d.Task, d.Key, err))
				return
			}
			*field.blocks = s.mdcache.ReadingBlocks(s.withFiles(r.Context(), keys, string(field.body)), string(field.body), bb.Blocks, false)
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

// answerRefusal is why sub may not answer row's question, for a person to read.
func answerRefusal(row store.ProjectDecisionRow, sub Subject) string {
	// Signing in changes nothing about a task that takes no answer
	switch row.Bar {
	case store.AnswerDraft:
		return row.Task + " is still a draft"
	case store.AnswerBlocked:
		return row.Task + " waits for other work first"
	case store.AnswerClosed:
		return row.Task + " is closed"
	}
	switch {
	case sub.ActorID == "":
		return "sign in to answer"
	case row.Bar == store.AnswerAssigned:
		return row.Task + " is assigned to " + cmp.Or(row.DeciderName, row.Decider) + ", who decides"
	}
	return "only the project's crew can answer"
}

// getDecision handles GET /api/v1/tasks/{id}/decisions/{key}: one row in
// full, with its answer and decider once it has been answered.
func (s *server) getDecision(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetDecision(r.Context(), r.PathValue("id"), r.PathValue("key"))
	if err != nil {
		s.mapDecisionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// poseDecision handles POST /api/v1/tasks/{id}/decisions.
func (s *server) poseDecision(w http.ResponseWriter, r *http.Request) {
	var req model.DecisionInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Task != "" {
		writeErr(w, http.StatusUnprocessableEntity, "task is not settable when posing; the path names the task")
		return
	}
	d, err := s.st.AddDecision(r.Context(), r.PathValue("id"), actorIDFrom(r), req)
	if err != nil {
		s.mapDecisionErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// editDecision handles PATCH /api/v1/tasks/{id}/decisions/{key}. "task" in
// the body re-parents the row to another task.
func (s *server) editDecision(w http.ResponseWriter, r *http.Request) {
	var req model.DecisionInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	d, err := s.st.EditDecision(r.Context(), r.PathValue("id"), r.PathValue("key"), actorIDFrom(r), req)
	if err != nil {
		s.mapDecisionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// decideDecision handles POST /api/v1/tasks/{id}/decisions/{key}/decide: the
// answer to one posed question. On a decision-kind task whose last open row
// this was, the same write closes the task.
func (s *server) decideDecision(w http.ResponseWriter, r *http.Request) {
	var req model.AnswerDecisionInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	d, err := s.st.RecordDecision(r.Context(), r.PathValue("id"), r.PathValue("key"), actorIDFrom(r), req)
	if err != nil {
		s.mapDecisionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// mapDecisionErr is mapStoreErr with the two refusals this feature reports
// as conflicts rather than as unprocessable input: a key already used on the
// task, and an edit of an answered row. Both name a row that is already
// there and cannot be written over, which is what 409 says.
func (s *server) mapDecisionErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrDecisionExists), errors.Is(err, store.ErrBadTransition):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.mapStoreErr(w, err)
	}
}

// decisionRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var decisionRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/decisions": {
		summary:   "List the questions a project's tasks pose, open ones first, with whether the caller may answer",
		responses: map[int]any{http.StatusOK: []model.ProjectDecision{}, http.StatusNotFound: model.ErrorResponse{}},
	},
	"GET /api/v1/tasks/{id}/decisions": {
		summary:   "List the questions a task poses",
		responses: map[int]any{http.StatusOK: []model.Decision{}},
	},
	"GET /api/v1/tasks/{id}/decisions/{key}": {
		summary:   "Get one posed question and its answer",
		responses: map[int]any{http.StatusOK: model.Decision{}},
	},
	"POST /api/v1/tasks/{id}/decisions": {
		summary:   "Pose a question against a task",
		request:   model.DecisionInput{},
		responses: map[int]any{http.StatusCreated: model.Decision{}},
	},
	"PATCH /api/v1/tasks/{id}/decisions/{key}": {
		summary:   "Edit an unanswered posed question",
		request:   model.DecisionInput{},
		responses: map[int]any{http.StatusOK: model.Decision{}},
	},
	"POST /api/v1/tasks/{id}/decisions/{key}/decide": {
		summary:   "Answer a posed question; refused when it is no longer the question the caller names",
		request:   model.AnswerDecisionInput{},
		responses: map[int]any{http.StatusOK: model.Decision{}, http.StatusConflict: model.ErrorResponse{}},
	},
}
