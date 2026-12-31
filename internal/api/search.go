// search.go is the HTTP surface over the corpus index's hybrid search
// (WL-REQ-261). The retrieval and its metrics live in store.Search; this handler
// only parses the query, embeds it, and reports how it actually answered
// (WL-REQ-1718): a missing or failing embedding provider degrades every mode to
// lexical rather than erroring or returning nothing.
package api

import (
	"context"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/embed"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// defaultSearchLimit applies when the caller asks for no particular number
// of hits; maxSearchLimit clamps an over-large ask rather than falling back
// to the default, matching defaultSkillLimit/maxSkillLimit in skills.go.
const (
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	var p model.SearchParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	text := p.Q
	if text == "" {
		writeErr(w, http.StatusBadRequest, "q is required")
		return
	}

	limit := defaultSearchLimit
	if p.Limit > 0 {
		limit = p.Limit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	mode := p.Mode
	if mode == "" {
		mode = model.SearchHybrid
	}
	provider := "none"
	if s.queryEmbedder != nil {
		provider = "openai-compatible"
	}

	// needsVector is only true for the two modes a vector could affect. An
	// unrecognized mode is left alone here and rejected by the store's own
	// validation (422), not silently rewritten.
	needsVector := mode == model.SearchHybrid || mode == model.SearchDense
	degraded := s.queryEmbedder == nil
	var vec []float32
	if s.queryEmbedder != nil && needsVector {
		ectx, cancel := context.WithTimeout(r.Context(), recommendTimeout)
		vecs, err := s.queryEmbedder.Embed(ectx, embed.RoleQuery, []string{embed.Truncate(text, embed.ChunkRunes)})
		cancel()
		if err != nil {
			// A failing provider degrades exactly like no provider at all
			// (WL-REQ-1718): a 5xx here would turn a search into an outage.
			s.log.Error("search embedding failed", "err", err)
			degraded = true
		} else {
			vec = vecs[0]
		}
	}
	if degraded && needsVector {
		mode = model.SearchLexical
	}

	hidden, err := s.hiddenSkills(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	hits, err := s.st.Search(r.Context(), store.SearchQuery{
		Text: text, Vector: vec, Kinds: p.Kind, Project: p.Project,
		Limit: limit, Mode: mode, IncludeRetired: p.IncludeRetired,
		IncludePlans:  p.IncludePlans,
		IncludeDrafts: p.IncludeDrafts,
		WithoutSkills: hidden,
	})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if hits == nil {
		hits = []model.SearchHit{}
	}
	writeJSON(w, http.StatusOK, model.SearchResponse{Provider: provider, Mode: mode, Hits: hits})
}

// searchRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var searchRouteDocs = map[string]routeDoc{
	"GET /api/v1/search": {
		summary:   "Search the corpus of documents, tasks and skills",
		responses: map[int]any{http.StatusOK: model.SearchResponse{}},
		params:    model.SearchParams{},
	},
}
