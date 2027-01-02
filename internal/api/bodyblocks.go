package api

import (
	"context"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// The body editor's wire form (WL-REQ-1867): a GET with ?as=blocks adds the
// body as blocks, and a body write may carry blocks in place of Markdown.
//
// No dedicated metric: a refused ?as= or blocks write is
// http_requests_total's {route, code}, and the conversion a blocks write
// feeds is counted by the store's normalisation metric.

// asBlocks reports whether p asks for blocks. Any value of as but "blocks"
// is refused: it writes 422 and returns ok=false.
func asBlocks(w http.ResponseWriter, p model.BodyParams) (blocks, ok bool) {
	switch p.As {
	case "":
		return false, true
	case "blocks":
		return true, true
	}
	writeErr(w, http.StatusUnprocessableEntity, `as must be "blocks"`)
	return false, false
}

// bodyBlocks is body served as blocks; subject is "doc", "rule" or "task".
func bodyBlocks(subject string, body model.Markdown, opts ...mdblocks.Option) (model.BlocksBody, error) {
	blocks, err := mdblocks.Parse([]byte(body), append(opts, mdblocks.Subject(subject))...)
	if err != nil {
		return model.BlocksBody{}, err
	}
	return model.BlocksBody{Blocks: blocks, BodySHA256: store.TextSHA256(string(body))}, nil
}

// readingBlocks is bodyBlocks for a page that only shows the body: with
// ?reading=true its references are links, by the rules the body's HTML is
// linked with. project is the id of the project the body belongs to.
func (s *server) readingBlocks(ctx context.Context, p model.BodyParams, subject string, body model.Markdown, project string, inPage map[string]string) (model.BlocksBody, error) {
	if !p.Reading {
		bb, err := bodyBlocks(subject, body)
		bb.Blocks = s.mdcache.Coloured(bb.Blocks)
		return bb, err
	}
	bb, err := bodyBlocks(subject, body, mdblocks.Reading())
	if err != nil {
		return bb, err
	}
	keys := s.withFiles(ctx, s.projectKeys(ctx, project).InPage(inPage), string(body))
	bb.Blocks = s.mdcache.ReadingBlocks(keys, string(body), bb.Blocks, subject == "doc")
	return bb, nil
}

// projectKeys reads the live project-key set that mdrender's autolinker needs
// to tell a bare task id (WL-129) from an acronym that happens to share its
// shape (UTF-8, SHA-256) — see internal/mdrender/autolink.go for why the
// renderer cannot decide that on its own.
//
// Read per render rather than cached on the server. It is one indexed SELECT
// over a table with a row per project, on pages that already run several
// queries, and reading it live is what makes a newly created project's tasks
// link on the next page view instead of after a restart. mdrender's cache key
// carries the set's fingerprint, so the render cache stays correct across a
// change without any invalidation here.
//
// A failed read degrades to the empty set — no task links — rather than
// failing the page: the body still renders, and no link is better than a
// wrong one. Logged rather than counted, because the request it degrades is
// already counted by the HTTP metrics and this adds no outcome of its own.
//
// home is the id of the project the body belongs to, "" when there is none.
// The same read supplies its key, which scopes the body's bare corpus numbers
// (WL-723) — see mdrender.ProjectKeys.For.
func (s *server) projectKeys(ctx context.Context, home string) mdrender.ProjectKeys {
	projects, err := s.st.ListProjects(ctx)
	if err != nil {
		s.log.Warn("rendering without task-id links: project keys unreadable", "err", err)
		return mdrender.ProjectKeys{}
	}
	keys := make([]string, 0, len(projects))
	homeKey := ""
	for _, p := range projects {
		keys = append(keys, p.Key)
		if p.ID == home {
			homeKey = p.Key
		}
	}
	return mdrender.NewProjectKeys(keys).For(homeKey)
}

// withFiles is keys with the page of each Markdown file body links to: the live
// document whose slug is the file's name, in the body's own project first, else
// the only one that has it. A name no document has, or documents that cannot be
// read, leave the link as text.
func (s *server) withFiles(ctx context.Context, keys mdrender.ProjectKeys, body string) mdrender.ProjectKeys {
	names := mdrender.FileNames(body)
	if len(names) == 0 {
		return keys
	}
	docs, err := s.st.DocsBySlug(ctx, names)
	if err != nil {
		s.log.Warn("rendering without links to documents by file name: unreadable", "err", err)
		return keys
	}
	pages, elsewhere := map[string]string{}, map[string][]string{}
	for _, d := range s.withProjectKeys(ctx, docs) {
		if keys.Home() != "" && d.ProjectKey == keys.Home() {
			pages[d.Slug] = docPath(d)
		} else {
			elsewhere[d.Slug] = append(elsewhere[d.Slug], docPath(d))
		}
	}
	for slug, paths := range elsewhere {
		if pages[slug] == "" && len(paths) == 1 {
			pages[slug] = paths[0]
		}
	}
	return keys.Files(pages)
}

// blocksMarkdown converts a blocks write to the Markdown the write path
// takes. hasBody says the request also carried body, which is refused. On a
// refusal it writes 422 and returns ok=false.
func blocksMarkdown(w http.ResponseWriter, hasBody bool, blocks []model.EditorBlock) (model.Markdown, bool) {
	if hasBody {
		writeErr(w, http.StatusUnprocessableEntity, "send body or blocks, not both (WL-REQ-1867)")
		return "", false
	}
	for _, b := range blocks {
		if err := b.Validate(); err != nil {
			writeErr(w, http.StatusUnprocessableEntity, err.Error())
			return "", false
		}
	}
	md, err := mdblocks.Write(blocks)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return "", false
	}
	return model.Markdown(md), true
}

// previewBody handles POST /api/v1/projects/{id}/preview: Markdown a person is
// still writing, as the blocks a page would show once it is saved. It stores
// nothing.
func (s *server) previewBody(w http.ResponseWriter, r *http.Request) {
	var in model.PreviewBodyInput
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	project := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), project); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	bb, err := s.readingBlocks(r.Context(), model.BodyParams{As: "blocks", Reading: true}, "task", in.Body, project, nil)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, bb)
}

// bodyblocksRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var bodyblocksRouteDocs = map[string]routeDoc{
	"POST /api/v1/projects/{id}/preview": {
		summary: "Render Markdown as the blocks a page shows, storing nothing",
		request: model.PreviewBodyInput{},
		responses: map[int]any{
			http.StatusOK:       model.BlocksBody{},
			http.StatusNotFound: model.ErrorResponse{},
		},
	},
}
