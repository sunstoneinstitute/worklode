package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// toBriefJSON fills every field except Skills.Matches: those come from
// skillMatches, which taskBrief calls once pins are known so a pinned skill
// is excluded from its own matches.
func toBriefJSON(b *store.Brief) model.Brief {
	out := model.Brief{
		Task:          b.Task,
		Body:          b.Body,
		Branch:        b.Branch,
		OpenBlockers:  append(make([]model.BriefBlocker, 0, len(b.OpenBlockers)), b.OpenBlockers...),
		BlockingPlans: append(make([]model.DocRef, 0, len(b.BlockingPlans)), b.BlockingPlans...),
		MergeHeldBy:   append(make([]model.BriefBlocker, 0, len(b.MergeHeldBy)), b.MergeHeldBy...),
		StalePlan:     b.StalePlan,
		Blobs:         make([]model.TaskBlob, 0, len(b.Blobs)),
		Skills: model.SkillRecommendation{
			Pinned:   make([]model.PinnedSkill, 0, len(b.PinnedSkills)),
			Matches:  []model.SkillMatch{},
			Warnings: append([]string{}, b.SkillWarnings...),
			Provider: "none",
		},
	}
	if b.Parent != nil {
		out.Parent = &model.TaskParent{ID: b.Parent.ID, Title: string(b.Parent.Title), State: b.Parent.State}
	}
	if b.Lease != nil {
		l := toLeaseJSON(b.Lease)
		out.Lease = &l
	}
	for _, sk := range b.PinnedSkills {
		out.Skills.Pinned = append(out.Skills.Pinned, toPinnedSkillJSON(sk))
	}
	out.Blobs = append(out.Blobs, b.Blobs...)
	return out
}

// taskBrief handles GET /api/v1/tasks/{id}/brief: the bounded start-of-work
// payload for a task (task row, branch, open blockers, active lease, and
// pinned/recommended skills). Pins are already resolved by store.Brief, so
// this calls skillMatches directly (excluding the pinned names) instead of
// recommendation, which would re-resolve the same pins.
func (s *server) taskBrief(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var p model.BriefParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	// skills=false is for callers that want the task row or the lease and
	// nothing else (lode work status, the pre-renew fetch in lode work
	// resume). It skips pin resolution, the inlined bodies, and the embedding
	// round trip.
	withSkills := p.Skills == nil || *p.Skills
	b, err := s.st.Brief(r.Context(), id, store.BriefOptions{Skills: withSkills})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	out := toBriefJSON(b)
	if out.GovernedBy, err = s.st.GovernedBy(r.Context(), id); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if b.Task.Kind == "review" {
		if out.Review, err = s.briefReview(r.Context(), id); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	// Absolute, not root-relative: an agent fetching a brief is not
	// same-origin with the server and has nothing to resolve /blob/ against.
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	for i := range out.Blobs {
		out.Blobs[i].URL = base + blobURL(out.Blobs[i].Hash, out.Blobs[i].Filename)
	}
	if !withSkills {
		writeJSON(w, http.StatusOK, out)
		return
	}

	if ns.TaskKindDescriptors[b.Task.Kind].Claimable {
		rec, err := s.st.SetupRecommendation(r.Context(), b.Task.Project, b.Task.Kind)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		// Best first, so this is the recommended setup's when that is not the
		// baseline. GET /projects/{id}/setups has the rest.
		rec.Evidence = rec.Evidence[:min(len(rec.Evidence), 1)]
		out.Setup = &rec
	}

	pinnedNames := make(map[string]bool, len(b.PinnedSkills))
	for _, sk := range b.PinnedSkills {
		pinnedNames[sk.QualifiedName()] = true
	}
	if s.queryEmbedder != nil && !s.cfg.DisableSkillMatching {
		out.Skills.Provider = "openai-compatible"
	}
	matches, warnings := s.skillMatches(r.Context(), string(b.Task.Title)+"\n\n"+b.Body, pinnedNames, 0)
	out.Skills.Matches = matches
	out.Skills.Warnings = append(out.Skills.Warnings, warnings...)

	writeJSON(w, http.StatusOK, out)
}

// briefReview finds the open review of the task that depends on this review
// task (WL-REQ-1778) and attaches its guide, unfocused, from the same store
// read GET /reviews/{id}/guide uses (WL-RULE-1321). Nil when there is none. The
// review edge is a buildDependsOn, or a dependsOn row stored before the kinds
// (WL-REQ-1901).
func (s *server) briefReview(ctx context.Context, id string) (*model.BriefReview, error) {
	_, in, err := s.st.ListEdges(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, e := range in {
		if e.Type != "buildDependsOn" && e.Type != "dependsOn" {
			continue
		}
		rev, err := s.st.ReviewForTask(ctx, e.FromTask)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out := &model.BriefReview{ID: rev.ID, Task: e.FromTask}
		g, err := s.st.GetReviewGuide(ctx, rev.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			for i := range g.Files {
				g.Files[i].Skims = nil
			}
			out.Guide = &g
		}
		return out, nil
	}
	return nil, nil
}

// rebindWorktree handles POST /api/v1/tasks/{id}/lease/worktree: move the
// caller's active lease to a new worktree. A non-holder gets 404 (same
// probe-resistant policy as renew/release); a worktree already holding another
// active lease gets 409. On success the updated lease is returned so the caller
// can confirm the new binding.
func (s *server) rebindWorktree(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.RebindWorktreeInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Worktree == "" {
		writeErr(w, http.StatusBadRequest, "worktree is required")
		return
	}
	actorID := actorIDFrom(r)

	lease, err := s.st.RebindLeaseWorktree(r.Context(), id, actorID, req.Worktree)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toLeaseJSON(lease))
}

// briefRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var briefRouteDocs = map[string]routeDoc{
	"GET /api/v1/tasks/{id}/brief": {
		summary:   "Get a task's bounded start-of-work brief; open_blockers has one entry per unsatisfied edge that blocks it, with its kind and source, and merge_held_by one per unsatisfied deployDependsOn edge, which holds only the merge",
		responses: map[int]any{http.StatusOK: model.Brief{}},
		params:    model.BriefParams{},
	},
	"POST /api/v1/tasks/{id}/lease/worktree": {
		summary:   "Move the caller's active lease to a new worktree",
		request:   model.RebindWorktreeInput{},
		responses: map[int]any{http.StatusOK: model.Lease{}},
	},
}
