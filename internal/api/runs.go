package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The routes of an unattended run (WL-SPEC-86). A person starts and stops one
// and reads its report. Everything else is the runner's: the server keeps the
// record and enforces the limits, and never starts an agent (WL-REQ-31). What
// each write allows is decided in internal/store/runs.go.

// personOnly refuses everyone but a person on their own credential, for the
// acts a run rests on (WL-REQ-1346).
func (s *server) personOnly(w http.ResponseWriter, r *http.Request, perm Permission, msg string) bool {
	sub := subjectFrom(r)
	if sub.humanSession() {
		return true
	}
	d := Decision{Reason: "not_a_person"}
	s.observeAuthz(perm, d)
	s.logDenial(r, sub, perm, d)
	writeErr(w, http.StatusForbidden, msg)
	return false
}

// runCall reads what every call of the runner has: the run's id and a JSON
// body. The caller must have an identity of its own; the open subject of an
// instance without a login provider has none.
func runCall[In any](s *server, w http.ResponseWriter, r *http.Request) (runID int64, in In, ok bool) {
	if runID, ok = pathInt64(w, r, "id"); !ok {
		return 0, in, false
	}
	if !subjectFrom(r).Authenticated() {
		writeErr(w, http.StatusForbidden, "driving a run needs a signed-in actor")
		return 0, in, false
	}
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return 0, in, false
	}
	return runID, in, true
}

// answer writes what a store call returned.
func answer[Out any](s *server, w http.ResponseWriter, status int, out Out, err error) {
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, status, out)
}

// startRun handles POST /api/v1/runs.
func (s *server) startRun(w http.ResponseWriter, r *http.Request) {
	if !s.personOnly(w, r, permRunStart, "only a signed-in person may start an unattended run") {
		return
	}
	var in model.StartRunInput
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	run, err := s.st.StartRun(r.Context(), actorIDFrom(r), in)
	answer(s, w, http.StatusCreated, run, err)
}

// listRuns handles GET /api/v1/runs.
func (s *server) listRuns(w http.ResponseWriter, r *http.Request) {
	var p model.RunListParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	runs, err := s.st.ListRuns(r.Context(), p)
	answer(s, w, http.StatusOK, model.RunListResponse{Runs: runs}, err)
}

// previewRun handles GET /api/v1/runs/preview.
func (s *server) previewRun(w http.ResponseWriter, r *http.Request) {
	var p model.RunPreviewParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	preview, err := s.st.PreviewRun(r.Context(), actorIDFrom(r), model.RunLimits{Projects: p.Projects, Kinds: p.Kinds, Tasks: p.Tasks, OnPlan: p.OnPlan})
	answer(s, w, http.StatusOK, preview, err)
}

// getRun handles GET /api/v1/runs/{id}.
func (s *server) getRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	run, err := s.st.GetRun(r.Context(), id)
	answer(s, w, http.StatusOK, run, err)
}

// runReport handles GET /api/v1/runs/{id}/report.
func (s *server) runReport(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	report, err := s.st.RunReport(r.Context(), id)
	answer(s, w, http.StatusOK, report, err)
}

// endRun handles POST /api/v1/runs/{id}/stop. The body may be empty. A call
// without the runner's epoch is a person's stop, which works at any time and
// whoever drives the run.
func (s *server) endRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	var in model.EndRunInput
	if err := readOptionalJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	if in.Epoch == 0 && !s.personOnly(w, r, permRunDrive,
		"only a signed-in person may stop a run; its runner must send its epoch") {
		return
	}
	run, err := s.st.EndRun(r.Context(), id, actorIDFrom(r), in)
	answer(s, w, http.StatusOK, run, err)
}

// runnerBeat handles POST /api/v1/runs/{id}/runner.
func (s *server) runnerBeat(w http.ResponseWriter, r *http.Request) {
	id, in, ok := runCall[model.RunnerInput](s, w, r)
	if !ok {
		return
	}
	run, err := s.st.RunnerBeat(r.Context(), id, actorIDFrom(r), in)
	answer(s, w, http.StatusOK, run, err)
}

// nextAttempt handles POST /api/v1/runs/{id}/attempts. Having nothing to hand
// out is a 200 with the reason.
func (s *server) nextAttempt(w http.ResponseWriter, r *http.Request) {
	id, in, ok := runCall[model.NextAttemptInput](s, w, r)
	if !ok {
		return
	}
	next, err := s.st.NextAttempt(r.Context(), id, in)
	answer(s, w, http.StatusOK, next, err)
}

// startAgent handles POST /api/v1/runs/{id}/attempts/{attempt}/agents.
func (s *server) startAgent(w http.ResponseWriter, r *http.Request) {
	id, in, ok := runCall[model.StartAgentInput](s, w, r)
	if !ok {
		return
	}
	attempt, ok := pathInt64(w, r, "attempt")
	if !ok {
		return
	}
	started, err := s.st.StartAgent(r.Context(), id, attempt, in)
	answer(s, w, http.StatusOK, started, err)
}

// reportAgent handles PATCH /api/v1/runs/{id}/agents/{agent}.
func (s *server) reportAgent(w http.ResponseWriter, r *http.Request) {
	id, in, ok := runCall[model.ReportAgentInput](s, w, r)
	if !ok {
		return
	}
	agent, ok := pathInt64(w, r, "agent")
	if !ok {
		return
	}
	reported, err := s.st.ReportAgent(r.Context(), id, agent, in)
	answer(s, w, http.StatusOK, reported, err)
}

// updateAttempt handles PATCH /api/v1/runs/{id}/attempts/{attempt}.
func (s *server) updateAttempt(w http.ResponseWriter, r *http.Request) {
	id, in, ok := runCall[model.UpdateAttemptInput](s, w, r)
	if !ok {
		return
	}
	attempt, ok := pathInt64(w, r, "attempt")
	if !ok {
		return
	}
	updated, err := s.st.UpdateAttempt(r.Context(), id, attempt, in)
	answer(s, w, http.StatusOK, updated, err)
}

// runRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var runRouteDocs = map[string]routeDoc{
	"GET /api/v1/runs": {
		summary:   "List unattended runs, newest first",
		responses: map[int]any{http.StatusOK: model.RunListResponse{}},
		params:    model.RunListParams{},
	},
	"POST /api/v1/runs": {
		summary:   "Start an unattended run; only a signed-in person may",
		request:   model.StartRunInput{},
		responses: map[int]any{http.StatusCreated: model.Run{}},
	},
	"GET /api/v1/runs/preview": {
		summary:   "Say which tasks a run would take, and why each other ready task is left out",
		responses: map[int]any{http.StatusOK: model.RunPreview{}},
		params:    model.RunPreviewParams{},
	},
	"GET /api/v1/runs/{id}": {
		summary:   "Get an unattended run with its attempts and agents, and what the review gate says of each attempt's pull request where the project has one",
		responses: map[int]any{http.StatusOK: model.Run{}},
	},
	"GET /api/v1/runs/{id}/report": {
		summary:   "Get a run's report: what needs a person, what landed, what is left",
		responses: map[int]any{http.StatusOK: model.RunReport{}},
	},
	"POST /api/v1/runs/{id}/stop": {
		summary:   "End a run, as a person at any time or as its runner with the epoch; no agent starts and nothing merges after it. A person's stop also counts on a run that ended by itself and still holds a task, and the runner's adds its note to a run that ended within the last hour",
		request:   model.EndRunInput{},
		responses: map[int]any{http.StatusOK: model.Run{}},
	},
	"POST /api/v1/runs/{id}/runner": {
		summary:   "Take a run over as its runner, which of all people only its starter may, or report that the runner is alive, which renews the run's leases",
		request:   model.RunnerInput{},
		responses: map[int]any{http.StatusOK: model.Run{}},
	},
	"POST /api/v1/runs/{id}/attempts": {
		summary:   "Claim the best eligible task for a run and reserve money for its first agent, or say why there is none. A task whose pull request Worklode is landing at this moment is passed over",
		request:   model.NextAttemptInput{},
		responses: map[int]any{http.StatusOK: model.NextAttemptResponse{}},
	},
	"PATCH /api/v1/runs/{id}/attempts/{attempt}": {
		summary:   "Record what a run's runner found or did about one task. State merging is leave to merge: it is refused with 409 when the run may not merge now, when another task holds the merge, and, where the project enforces a review gate, when that has not approved the attempt's commit",
		request:   model.UpdateAttemptInput{},
		responses: map[int]any{http.StatusOK: model.RunAttempt{}},
	},
	"POST /api/v1/runs/{id}/attempts/{attempt}/agents": {
		summary:   "Reserve money for one more agent on a task the run holds",
		request:   model.StartAgentInput{},
		responses: map[int]any{http.StatusOK: model.StartAgentResponse{}},
	},
	"PATCH /api/v1/runs/{id}/agents/{agent}": {
		summary:   "Report what an agent has spent, and how it ended",
		request:   model.ReportAgentInput{},
		responses: map[int]any{http.StatusOK: model.RunAgent{}},
	},
}
