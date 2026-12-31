// deliverables.go serves WL-RULE-121's deliverable over the JSON API, for the
// CLI and the web app alike. The two differ only in the event source
// (writeSource) that records which of them wrote.
package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// Field bounds for a declared deliverable. They exist to keep a stray paste
// out of the database and out of a cockpit list row, not to express domain
// meaning — WL-RULE-121 puts no length on the three descriptive fields.
const (
	maxDeliverableName        = 200
	maxDeliverableDescription = 4000
	maxDeliverableURL         = 2000
	maxDeliverableArtifact    = 2000
)

// validateDeliverable trims and checks the declared fields. A refusal is a
// store.FieldError naming the one field to fix, so the web app's form shows it
// under that field and the CLI prints it (WL-REQ-1811). milestone is trimmed
// only: existence and same-project containment (WL-REQ-120) are a
// store.CreateDeliverable check, not a validator concern.
func validateDeliverable(projectID, createdBy string, req model.CreateDeliverableInput) (store.DeliverableInput, error) {
	in := store.DeliverableInput{
		ProjectID:   projectID,
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(string(req.Description)),
		URL:         strings.TrimSpace(req.URL),
		Artifact:    strings.TrimSpace(req.Artifact),
		Label:       req.Label,
		MilestoneID: strings.TrimSpace(req.Milestone),
		CreatedBy:   createdBy,
	}
	if in.Name == "" {
		return in, &store.FieldError{Field: "name", Msg: "A name is required."}
	}
	// Counted in runes, not bytes: a name in a non-Latin script gets as many
	// characters as any other.
	for _, f := range []struct {
		field, value string
		max          int
	}{
		{"name", in.Name, maxDeliverableName},
		{"description", in.Description, maxDeliverableDescription},
		{"url", in.URL, maxDeliverableURL},
		{"artifact", in.Artifact, maxDeliverableArtifact},
	} {
		if n := utf8.RuneCountInString(f.value); n > f.max {
			return in, &store.FieldError{Field: f.field, Msg: fmt.Sprintf("This is %d characters long, and at most %d fit.", n, f.max)}
		}
	}
	if in.Artifact != "" && in.Label {
		// The store refuses this too (CreateDeliverable), but naming it here
		// refuses it before an event is recorded.
		return in, &store.FieldError{Field: "artifact", Msg: "Declare an artifact address or a label, not both."}
	}
	if in.URL != "" {
		// An absolute http(s) URL only. The deliverable's URL is rendered as a
		// link on a page other people read, so a "javascript:" or "data:"
		// address is rejected at the write rather than neutralized at every
		// read.
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return in, &store.FieldError{Field: "url", Msg: "The URL must be an absolute http:// or https:// address."}
		}
	}
	// Artifact gets length only, deliberately: it is a catalog address the
	// ingest matches on, not a link anything renders. "bigquery://…",
	// "iceberg://…" and "gs://…" are all legal, and the comparison is exact
	// after this trim — no scheme or case normalisation, because dataset
	// identifiers are case-sensitive in the catalogs that report them.
	return in, nil
}

// validateArtifacts checks a list of catalog addresses to declare (PATCH
// /api/v1/tasks/{id} artifacts): each non-blank after trimming and within
// the same rune cap as a deliverable's artifact — length only, deliberately,
// for the reason validateDeliverable states. Returns "" when valid.
func validateArtifacts(artifacts []string) string {
	if len(artifacts) == 0 {
		return "artifacts must list at least one catalog address"
	}
	for _, a := range artifacts {
		a = strings.TrimSpace(a)
		switch {
		case a == "":
			return "artifacts must not contain a blank address"
		case utf8.RuneCountInString(a) > maxDeliverableArtifact:
			return "artifact is too long"
		}
	}
	return ""
}

// recordDeliverable writes one declared deliverable through RecordEvent, so
// the event log carries the fact and the source names the surface it came
// from (writeSource).
//
// It also materializes the review lanes the project's stamped approval flow
// demands of the new deliverable (WL-REQ-124), in the same transaction that
// records the creation. A project with no snapshot is untouched.
func (s *server) recordDeliverable(ctx context.Context, source string, in store.DeliverableInput, sub Subject) (*model.Deliverable, error) {
	now := s.st.Now()

	var created *model.Deliverable
	materialized := 0
	if err := s.recordEvent(ctx, source, "deliverable.created", map[string]string{
		"project":     in.ProjectID,
		"name":        in.Name,
		"description": in.Description,
		"url":         in.URL,
		"artifact":    in.Artifact,
		"label":       strconv.FormatBool(in.Label),
		"milestone":   in.MilestoneID,
		"created_by":  in.CreatedBy,
	}, func(tx *sql.Tx, _ int64) error {
		if err := requirePlanAuthority(tx, "project", in.ProjectID, sub); err != nil {
			return err
		}
		d, err := store.CreateDeliverable(tx, now, in)
		if err != nil {
			return err
		}
		created = d
		snap, err := store.ProjectApprovalFlow(tx, in.ProjectID)
		if err != nil {
			return err
		}
		if snap == nil {
			return nil
		}
		materialized, err = store.MaterializeForEntity(tx, now, *snap, "deliverable", d.ID, d.Name)
		return err
	}); err != nil {
		return nil, err
	}
	s.observeApprovalRequirements(originFlow, materialized)
	return created, nil
}

// getDeliverable handles GET /api/v1/deliverables/{id}.
func (s *server) getDeliverable(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetDeliverable(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	refs, err := s.st.InlineRefsOf(r.Context(), actorIDFrom(r), "deliverable", d.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.DeliverableDetail{Deliverable: *d, InlineRefs: refs})
}

// listProjectDeliverables handles GET /api/v1/projects/{id}/deliverables.
func (s *server) listProjectDeliverables(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	items, err := s.st.ListDeliverables(r.Context(), projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.DeliverableListResponse{Deliverables: items, ReportStates: model.ArtifactStates})
}

// createDeliverable handles POST /api/v1/projects/{id}/deliverables.
func (s *server) createDeliverable(w http.ResponseWriter, r *http.Request) {
	var req model.CreateDeliverableInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}

	in, err := validateDeliverable(projectID, actorIDFrom(r), req)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	created, err := s.recordDeliverable(r.Context(), writeSource(r), in, subjectFrom(r))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// reportDeliverableState files user-reported evidence (WL-RULE-121) through
// one recorded event, with the source naming the surface the person used. It
// counts the attempt on worklode_deliverable_reports_total. version is the
// version the report is about, "" for the newest.
func (s *server) reportDeliverableState(ctx context.Context, source, id, state, version, note string, sub Subject) error {
	err := s.recordEvent(ctx, source, "deliverable.reported", map[string]string{
		"deliverable": id,
		"state":       state,
		"version":     version,
		"actor":       sub.ActorID,
		"note":        note,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requirePlanAuthority(tx, "deliverable", id, sub); err != nil {
			return err
		}
		if err := store.ReportDeliverableState(tx, eventID, s.st.Now(), id, state, version, source, sub.ActorID, note); err != nil {
			return err
		}
		return store.AttributeEventToDeliverable(tx, eventID, id)
	})
	s.observeDeliverableReport(source, deliverableReportOutcome(err))
	return err
}

// validReportState reports whether state is one the artifact_evidence CHECK
// accepts, and the message naming the five when it is not. Checked before the
// event is recorded so a typo leaves nothing in the log.
func validReportState(state string) (bool, string) {
	if slices.Contains(model.ArtifactStates, state) {
		return true, ""
	}
	return false, "state must be one of " + strings.Join(model.ArtifactStates, ", ")
}

// reportDeliverable handles POST /api/v1/deliverables/{id}/report: a person
// filing the state they see (WL-RULE-121). It writes evidence, never a column on
// the deliverable, and the evidence is user_reported — so the read projection
// keeps saying that a person claimed this rather than that anything observed
// it. Where the project's review flow governs the deliverable, published and
// updated are refused with 409 and what is missing until the publish gate
// allows that version (WL-REQ-1608).
func (s *server) reportDeliverable(w http.ResponseWriter, r *http.Request) {
	id, source := r.PathValue("id"), writeSource(r)
	var req model.ReportDeliverableInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeDeliverableReport(source, "invalid")
		writeBodyErr(w, err)
		return
	}
	if ok, msg := validReportState(req.State); !ok {
		s.observeDeliverableReport(source, "invalid")
		writeErr(w, http.StatusUnprocessableEntity, msg)
		return
	}
	err := s.reportDeliverableState(r.Context(), source, id, req.State, strings.TrimSpace(req.Version),
		strings.TrimSpace(req.Note), subjectFrom(r))
	switch {
	case errors.Is(err, store.ErrNotFound):
		// The web app shows this beside the Report button
		writeErr(w, http.StatusNotFound, "There is no deliverable "+id+". It may have been deleted.")
		return
	case err != nil:
		s.mapStoreErr(w, err)
		return
	}
	d, err := s.st.GetDeliverable(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// patchDeliverable handles PATCH /api/v1/deliverables/{id}: reparents a
// deliverable to another milestone in its own project, or detaches it
// ("" clears). The three descriptive fields stay immutable in P1
// (WL-RULE-121), so milestone is the only field this route accepts.
func (s *server) patchDeliverable(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EditDeliverableInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Milestone == nil {
		writeErr(w, http.StatusUnprocessableEntity, "no fields to update")
		return
	}

	err := s.recordEvent(r.Context(), "cli", "deliverable.updated", map[string]string{
		"deliverable": id,
		"milestone":   *req.Milestone,
		"actor":       actorIDFrom(r),
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requirePlanAuthority(tx, "deliverable", id, subjectFrom(r)); err != nil {
			return err
		}
		if err := store.SetDeliverableMilestone(tx, s.st.Now(), id, *req.Milestone); err != nil {
			return err
		}
		if err := store.AttributeEventToDeliverable(tx, eventID, id); err != nil {
			return err
		}
		return store.LogChange(tx, "deliverable", id, eventID,
			map[string]string{"field": "milestone", "new": *req.Milestone})
	})
	s.observeMilestoneChange("deliverable_attach", err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	d, err := s.st.GetDeliverable(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// deliverableRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var deliverableRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/deliverables": {
		summary:   "List a project's deliverables",
		responses: map[int]any{http.StatusOK: model.DeliverableListResponse{}},
	},
	"POST /api/v1/projects/{id}/deliverables": {
		summary:   "Declare a deliverable on a project",
		request:   model.CreateDeliverableInput{},
		responses: map[int]any{http.StatusCreated: model.Deliverable{}},
	},
	"PATCH /api/v1/deliverables/{id}": {
		summary:   "Reparent a deliverable to another milestone",
		request:   model.EditDeliverableInput{},
		responses: map[int]any{http.StatusOK: model.Deliverable{}},
	},
	"POST /api/v1/deliverables/{id}/report": {
		summary:   "Report a deliverable's observed state",
		request:   model.ReportDeliverableInput{},
		responses: map[int]any{http.StatusOK: model.Deliverable{}, http.StatusConflict: model.ErrorResponse{}},
	},
	"GET /api/v1/deliverables/{id}": {
		summary:   "Get a deliverable, with the inline references it makes and receives",
		responses: map[int]any{http.StatusOK: model.DeliverableDetail{}},
	},
}
