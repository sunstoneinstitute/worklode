// references.go serves WL-REQ-122's entity_edges over the JSON API: typed
// references between entities of different kinds, the only edges allowed to
// cross a project boundary. It follows deliverables.go's shape — a
// record*/create* pair, RecordEvent wrapping the store write so the event log
// and the row commit together.
package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// recordReference writes one declared reference through RecordEvent, so the
// event log carries the fact and the source names the surface it came from,
// matching deliverables.go's recordDeliverable. The rel vocabulary and shape
// check live in store.CreateEntityEdge; this only wires the transaction.
func (s *server) recordReference(ctx context.Context, source string, in store.CreateEntityEdgeInput, sub Subject) (*model.EntityEdge, error) {
	now := s.st.Now()
	in.CreatedBy = sub.ActorID

	var created *model.EntityEdge
	err := s.recordEvent(ctx, source, "reference.created", map[string]string{
		"from_kind":  in.FromKind,
		"from":       in.From,
		"to_kind":    in.ToKind,
		"to":         in.To,
		"rel":        in.Rel,
		"created_by": in.CreatedBy,
	}, func(tx *sql.Tx, _ int64) error {
		if err := requirePlanAuthority(tx, in.FromKind, in.From, sub); err != nil {
			return err
		}
		if err := store.CheckDeclaredSeed(tx, in); err != nil {
			return err
		}
		e, err := store.CreateEntityEdge(tx, now, in)
		if err != nil {
			return err
		}
		created = e
		return nil
	})
	s.observeReferenceWrite(in.Rel, err)
	if err != nil {
		return nil, err
	}
	return created, nil
}

// createReference handles POST /api/v1/references. The body is a
// model.EntityEdge, of which only the five identity fields are read;
// created_by is always the authenticated actor, never a caller-supplied
// value.
func (s *server) createReference(w http.ResponseWriter, r *http.Request) {
	var req model.EntityEdge
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	in := store.CreateEntityEdgeInput{
		FromKind: req.FromKind,
		From:     strings.TrimSpace(req.From),
		ToKind:   req.ToKind,
		To:       strings.TrimSpace(req.To),
		Rel:      req.Rel,
	}
	created, err := s.recordReference(r.Context(), writeSource(r), in, subjectFrom(r))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// listReferences handles GET /api/v1/references?kind=<k>&id=<id>: every
// reference touching the named entity, from either end. Both query
// parameters are required.
func (s *server) listReferences(w http.ResponseWriter, r *http.Request) {
	var p model.ReferenceListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Kind == "" || p.ID == "" {
		writeErr(w, http.StatusUnprocessableEntity, "kind and id are required")
		return
	}
	items, err := s.st.ReferencesFor(r.Context(), p.Kind, p.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ReferenceListResponse{References: items})
}

// referenceRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var referenceRouteDocs = map[string]routeDoc{
	"POST /api/v1/references": {
		summary:   "Create a reference between two entities",
		request:   model.EntityEdge{},
		responses: map[int]any{http.StatusCreated: model.EntityEdge{}},
	},
	"GET /api/v1/references": {
		summary:   "List the references touching an entity",
		responses: map[int]any{http.StatusOK: model.ReferenceListResponse{}},
		params:    model.ReferenceListParams{},
	},
}
