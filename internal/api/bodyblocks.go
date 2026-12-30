package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The body editor's wire form (WL-REQ-1867): a GET with ?as=blocks adds the
// body as blocks, and a body write may carry blocks in place of Markdown.
//
// A blocks write is stored only when its Markdown reads back as the blocks
// sent; otherwise it is refused, naming the block (model.BodyRefusal).
// worklode_body_editor_saves_total counts both, by reason, and
// worklode_body_editor_checks_total what the editor found after a save.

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
func bodyBlocks(subject string, body model.Markdown) (model.BlocksBody, error) {
	blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject(subject))
	if err != nil {
		return model.BlocksBody{}, err
	}
	sum := sha256.Sum256([]byte(body))
	return model.BlocksBody{Blocks: blocks, BodySHA256: hex.EncodeToString(sum[:])}, nil
}

// blocksMarkdown converts a blocks write to the Markdown to store for a kind
// ("doc", "rule" or "task"). hasBody says the request also carried body, which
// is refused. On a refusal it writes 422, or 413 for blocks too long as
// Markdown, and returns ok=false.
func (s *server) blocksMarkdown(w http.ResponseWriter, kind string, hasBody bool, blocks []model.EditorBlock) (model.Markdown, bool) {
	if hasBody {
		writeErr(w, http.StatusUnprocessableEntity, "send body or blocks, not both (WL-REQ-1867)")
		return "", false
	}
	md, err := mdblocks.Save(kind, blocks)
	var refused *model.BlockRefusal
	switch {
	case errors.As(err, &refused):
		s.countEditorSave(kind, refused.Reason)
		writeJSON(w, http.StatusUnprocessableEntity, model.BodyRefusal{
			Error: "The save was refused and nothing was stored: " + refused.Message, Refused: refused,
		})
	case errors.Is(err, mdblocks.ErrTooLong): // as for the same body sent as Markdown
		s.countEditorSave(kind, "too_long")
		writeErr(w, http.StatusRequestEntityTooLarge, err.Error())
	case err != nil:
		s.countEditorSave(kind, "changed")
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
	}
	return model.Markdown(md), err == nil
}

// savedBlocks is the stored body of a write as blocks, when it asked for them.
func savedBlocks(kind string, want bool, body model.Markdown) (model.BlocksBody, error) {
	if !want {
		return model.BlocksBody{}, nil
	}
	return bodyBlocks(kind, body)
}

// editorSaveOutcomes bounds the outcome label of worklode_body_editor_saves_total.
var editorSaveOutcomes = append([]string{"stored", "too_long"}, model.RefusalReasons...)

// editorKinds bounds the kind label of both editor metrics.
var editorKinds = []string{"doc", "rule", "task"}

func (s *server) countEditorSave(kind, outcome string) {
	if s.editorSaves != nil && slices.Contains(editorSaveOutcomes, outcome) {
		s.editorSaves.WithLabelValues(kind, outcome).Inc()
	}
}

// addEditorCheck handles POST /api/v1/editor-checks: the editor compared the
// body a save stored with what it shows. The report is counted, not kept.
func (s *server) addEditorCheck(w http.ResponseWriter, r *http.Request) {
	var in model.EditorCheckInput
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	switch {
	case !slices.Contains(editorKinds, in.Kind):
		writeErr(w, http.StatusUnprocessableEntity, "kind must be doc, rule or task")
		return
	case in.Result != "same" && in.Result != "different":
		writeErr(w, http.StatusUnprocessableEntity, "result must be same or different")
		return
	case in.Result == "different" && !slices.Contains(model.EditorBlockTypes(), in.BlockType),
		in.Result == "same" && in.BlockType != "":
		writeErr(w, http.StatusUnprocessableEntity, "block_type must be the type of the block that differs, and absent when none does")
		return
	}
	if in.Kind == "task" {
		if d := Decide(Request{Subject: subjectFrom(r), Permission: permTaskWrite}); !d.Allowed {
			writeErr(w, http.StatusForbidden, denialMessage(d))
			return
		}
	}
	if s.editorChecks != nil {
		s.editorChecks.WithLabelValues(in.Kind, in.Result, in.BlockType).Inc()
	}
	w.WriteHeader(http.StatusNoContent)
}

// bodyblocksRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var bodyblocksRouteDocs = map[string]routeDoc{
	"POST /api/v1/editor-checks": {
		summary:   "Report whether the body a save stored shows what the editor shows; only counted",
		request:   model.EditorCheckInput{},
		responses: map[int]any{http.StatusNoContent: nil, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
}
