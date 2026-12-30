package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// renameRef handles POST /api/v1/refs/rename (WL-REQ-1945): give a node a
// new ref, reserve the old one as an alias (WL-RULE-1946) and rewrite every
// citation of it (WL-REQ-1947), in one transaction under one ref.renamed
// event. A dry run builds the same report and rolls back.
func (s *server) renameRef(w http.ResponseWriter, r *http.Request) {
	var req model.RefRenameInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.From == "" || (req.To == "" && req.Project == "") {
		writeErr(w, http.StatusBadRequest, "from and one of to or project are required")
		return
	}
	switch req.Kind {
	case "", "doc", "rule", "task", "milestone", "deliverable":
	default:
		writeErr(w, http.StatusBadRequest, "kind must be doc, rule, task, milestone or deliverable")
		return
	}
	extID, err := randomExternalID()
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	payload, err := json.Marshal(map[string]any{"from": req.From, "to": req.To, "project": req.Project, "actor": actorIDFrom(r)})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	var res model.RefRenameResult
	now := s.st.Now()
	_, _, err = s.st.RecordEvent(r.Context(), docSource, extID, "ref.renamed", payload, func(tx *sql.Tx, eventID int64) error {
		var err error
		if res, err = store.RenameRef(tx, now, req, eventID); err != nil {
			return err
		}
		if err := requireRenameAuthority(tx, res.Renames, subjectFrom(r)); err != nil {
			return err
		}
		if req.DryRun {
			return errDeriveRollback
		}
		return recordRenameOutcome(tx, eventID, res)
	})
	if errors.Is(err, errDeriveRollback) {
		err = nil
	}
	kind := req.Kind
	if kind == "" && len(res.Renames) > 0 {
		kind = res.Renames[0].Kind
	}
	if err != nil {
		outcome := "error"
		if errors.Is(err, store.ErrInvalidInput) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrRefTaken) ||
			errors.Is(err, store.ErrProcess) || errors.Is(err, store.ErrForbidden) || errors.Is(err, store.ErrProjectClosed) {
			outcome = "refused"
		}
		s.observeRefRename(kind, outcome)
		s.mapStoreErr(w, err)
		return
	}
	if !req.DryRun {
		s.observeRefRename(kind, "renamed")
	}
	writeJSON(w, http.StatusOK, res)
}

// requireRenameAuthority holds a rename of a milestone or a deliverable to the
// rule for the plan it belongs to, in the project it leaves and the one it
// joins. It runs after the rename, which the refusal rolls back, because only
// the rename knows what an old ref stands for.
func requireRenameAuthority(tx *sql.Tx, renames []model.RefRename, sub Subject) error {
	for _, m := range renames {
		if m.Kind != "milestone" && m.Kind != "deliverable" {
			continue
		}
		for _, ref := range []string{m.From, m.To} {
			if err := requirePlanAuthority(tx, string(m.Kind), ref, sub); err != nil {
				return err
			}
		}
	}
	return nil
}

// recordRenameOutcome adds what the rename resolved to — every ref it moved
// — to its event's payload, so the event log says which refs changed even
// when the request named only a project.
func recordRenameOutcome(tx *sql.Tx, eventID int64, res model.RefRenameResult) error {
	renames, err := json.Marshal(res.Renames)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE events SET payload = payload || jsonb_build_object('renames', $2::jsonb) WHERE id = $1`,
		eventID, string(renames))
	return err
}

// renameRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var renameRouteDocs = map[string]routeDoc{
	"POST /api/v1/refs/rename": {
		summary: "Give a doc, rule, task, milestone or deliverable a new ref and rewrite every citation of the old one",
		request: model.RefRenameInput{},
		responses: map[int]any{
			http.StatusOK:                  model.RefRenameResult{},
			http.StatusNotFound:            model.ErrorResponse{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
}
