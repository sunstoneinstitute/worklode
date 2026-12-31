package api

import (
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// programName matches what programs call themselves, their sessions and their
// models. It has no room for a sentence.
var programName = regexp.MustCompile(`^[A-Za-z0-9._:/@+\[\]-]{0,200}$`)

// mayReport holds what an agent of an unattended run says of its session to
// names, because the task's record is read by other agents (WL-SPEC-86). It
// writes the refusal.
func (s *server) mayReport(w http.ResponseWriter, r *http.Request, usage []model.SessionUsageBucket, names ...string) bool {
	if !subjectFrom(r).inRun() {
		return true
	}
	for _, b := range usage {
		names = append(names, b.Model, b.Speed)
	}
	for _, name := range names {
		if !programName.MatchString(name) {
			s.refuseInRun(w, r, permTaskClaim, "so its agent may report its session, its version and its models by name only,"+
				" without spaces and in at most 200 characters")
			return false
		}
	}
	return true
}

// touchAgentSession handles POST /api/v1/tasks/{id}/agent-session: record
// that an agent session is working the task, or heartbeat an existing one.
// Only the lease holder may report; a non-holder gets 404, the same
// probe-resistant answer as renew.
func (s *server) touchAgentSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.AgentSessionInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if !s.mayReport(w, r, req.Usage, req.Agent, req.AgentVersion, req.SessionID) {
		return
	}
	buckets, err := toUsageBuckets(req.Usage)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	actorID := actorIDFrom(r)

	sess, err := s.st.TouchAgentSession(r.Context(), id, actorID,
		req.Agent, req.AgentVersion, req.SessionID, buckets)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

// toUsageBuckets converts reported buckets to their store form, preserving
// nil (leave usage untouched) against empty (clear it).
//
// The day and the model are checked here so a client that garbles either gets
// a 400 naming the field, rather than the 422 the store's own validation
// would report from inside the write.
func toUsageBuckets(in []model.SessionUsageBucket) ([]store.SessionUsageBucket, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]store.SessionUsageBucket, 0, len(in))
	for _, b := range in {
		day, err := time.Parse(time.DateOnly, b.Day)
		if err != nil {
			return nil, fmt.Errorf("usage day %q: want YYYY-MM-DD", b.Day)
		}
		if b.Model == "" {
			return nil, fmt.Errorf("usage bucket for %s is missing model", b.Day)
		}
		out = append(out, store.SessionUsageBucket{
			Day:   day,
			Model: b.Model,
			Speed: b.Speed,
			Tokens: store.TokenCounts{
				Input:        b.InputTokens,
				CacheWrite5m: b.CacheWrite5mTokens,
				CacheWrite1h: b.CacheWrite1hTokens,
				CacheRead:    b.CacheReadTokens,
				Output:       b.OutputTokens,
			},
		})
	}
	return out, nil
}

// reportProjectSessionUsage handles POST /api/v1/projects/{id}/session-usage:
// record one session's complete usage across the project, task rows and
// overhead together (WL-REQ-40). Each group is validated by the same
// toUsageBuckets the task-scoped endpoints use.
func (s *server) reportProjectSessionUsage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.ProjectSessionUsageInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	byTask := make(map[string][]store.SessionUsageBucket, len(req.ByTask))
	for taskID, usage := range req.ByTask {
		buckets, err := toUsageBuckets(usage)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		byTask[taskID] = buckets
	}
	if err := s.st.ReportProjectSessionUsage(r.Context(), id, req.Agent, req.ExternalSessionID, byTask); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// endAgentSession handles POST /api/v1/tasks/{id}/agent-session/end: close
// the caller's open session and record whatever usage it reports. Same
// holder policy as touchAgentSession (404 for a non-holder or an unknown
// task); all usage fields are optional, and an already-closed or unknown
// session is also a 404. A reported usage breakdown is priced by the store,
// which also rebuilds the project's daily rollup from it.
func (s *server) endAgentSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.EndAgentSessionInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if !s.mayReport(w, r, req.Usage, req.Agent, req.SessionID, req.CostCurrency) {
		return
	}
	buckets, err := toUsageBuckets(req.Usage)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	actorID := actorIDFrom(r)

	err = s.st.EndAgentSession(r.Context(), id, actorID, req.Agent, req.SessionID,
		store.SessionUsage{
			InputTokens:  req.InputTokens,
			OutputTokens: req.OutputTokens,
			CostAmount:   req.CostAmount,
			CostCurrency: req.CostCurrency,
			Buckets:      buckets,
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentsessionRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var agentsessionRouteDocs = map[string]routeDoc{
	"POST /api/v1/tasks/{id}/agent-session": {
		summary:   "Report or heartbeat the lease holder's agent session",
		request:   model.AgentSessionInput{},
		responses: map[int]any{http.StatusOK: model.AgentSession{}},
	},
	"POST /api/v1/tasks/{id}/agent-session/end": {
		summary:   "Close the caller's agent session on a task",
		request:   model.EndAgentSessionInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/projects/{id}/session-usage": {
		summary:   "Record one agent session's usage across a project",
		request:   model.ProjectSessionUsageInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
}
