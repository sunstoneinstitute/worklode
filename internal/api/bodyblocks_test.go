package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sourceBlock is a block outside Worklode Markdown, kept verbatim (WL-REQ-1871).
var sourceBlock = model.EditorBlock{Type: "source", Props: json.RawMessage(`{"markdown":"<div>raw</div>"}`)}

// TestRuleReadAsBlocks: ?as=blocks adds the body as blocks and the SHA-256 of
// the stored body; without it the response carries neither (WL-REQ-1867).
func TestRuleReadAsBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "R", Body: "## H\n\npara\n", Kind: "invariant"}); rr.Code != http.StatusCreated {
		t.Fatalf("add: %d %s", rr.Code, rr.Body)
	}
	rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-RULE-1", token, nil)
	if strings.Contains(rr.Body.String(), `"blocks"`) || strings.Contains(rr.Body.String(), "body_sha256") {
		t.Errorf("plain read carries blocks: %s", rr.Body)
	}
	var plain model.Rule
	decodeInto(t, rr, &plain)

	var got model.BlocksBody
	decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-RULE-1?as=blocks", token, nil), &got)
	if len(got.Blocks) != 2 || got.Blocks[0].Type != "heading" || got.Blocks[1].Type != "paragraph" {
		t.Fatalf("got %+v", got.Blocks)
	}
	// The hash is of the body as stored: a rule body is stored with a
	// leading newline, so it is not the input's hash.
	if got.BodySHA256 != sha(string(plain.Body)) {
		t.Errorf("body_sha256 = %q, want sha of %q", got.BodySHA256, plain.Body)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-RULE-1?as=html", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("as=html: %d, want 422", rr.Code)
	}
}

// TestRuleWriteBlocks: PUT /rules/{id} takes blocks in place of body.
func TestRuleWriteBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "R", Body: "x", Kind: "invariant"})

	rr := doReq(t, h, http.MethodPut, "/api/v1/rules/WL-RULE-1", token, model.EditRuleInput{Heading: "R", Blocks: []model.EditorBlock{{Type: "video"}}})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "video") {
		t.Errorf("video block: %d %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, http.MethodPut, "/api/v1/rules/WL-RULE-1", token, model.EditRuleInput{Heading: "R", Body: "y", Blocks: []model.EditorBlock{sourceBlock}})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body and blocks: %d, want 422", rr.Code)
	}
	rr = doReq(t, h, http.MethodPut, "/api/v1/rules/WL-RULE-1", token, model.EditRuleInput{Heading: "R", Blocks: []model.EditorBlock{sourceBlock}})
	var c model.Rule
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || strings.TrimSpace(string(c.Body)) != "<div>raw</div>" {
		t.Errorf("source block: %d body %q", rr.Code, c.Body)
	}
}

// TestTaskBlocks: GET /tasks/{id}?as=blocks and PATCH with blocks.
func TestTaskBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "medium", "kind": "chore", "body": "# H\n\npara\n"})
	path := "/api/v1/tasks/" + task["id"].(string)

	var got struct {
		model.BlocksBody
		Body string `json:"body"`
	}
	decodeInto(t, doReq(t, h, http.MethodGet, path+"?as=blocks", token, nil), &got)
	if len(got.Blocks) != 2 || got.BodySHA256 != sha(got.Body) {
		t.Errorf("read: %+v", got)
	}

	if rr := doReq(t, h, http.MethodPatch, path, token, map[string]any{"blocks": []model.EditorBlock{{Type: "video"}}}); rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "video") {
		t.Errorf("video block: %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodPatch, path, token, map[string]any{"body": "x", "blocks": []model.EditorBlock{sourceBlock}}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body and blocks: %d", rr.Code)
	}
	rr := doReq(t, h, http.MethodPatch, path, token, map[string]any{"blocks": []model.EditorBlock{sourceBlock}})
	var tk model.Task
	decodeInto(t, rr, &tk)
	if rr.Code != http.StatusOK || strings.TrimSpace(string(tk.Body)) != "<div>raw</div>" {
		t.Errorf("source block: %d body %q", rr.Code, tk.Body)
	}
}

// TestPreviewBody: a draft renders as a saved body does, its references
// linked, and markup nobody may run stays out of it.
func TestPreviewBody(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "medium", "kind": "chore"})
	const path = "/api/v1/projects/proj/preview"

	var got model.BlocksBody
	rr := doReq(t, h, http.MethodPost, path, token, model.PreviewBodyInput{Body: "**Bold** and WL-1\n\n<script>x()</script>\n"})
	decodeInto(t, rr, &got)
	if rr.Code != http.StatusOK || len(got.Blocks) == 0 || got.Blocks[0].Type != "paragraph" {
		t.Fatalf("preview: %d %+v", rr.Code, got.Blocks)
	}
	if body := rr.Body.String(); !strings.Contains(body, `"href":"/tasks/WL-1"`) || strings.Contains(body, "script") {
		t.Errorf("preview = %s, want WL-1 linked and no script", body)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/projects/nope/preview", token, model.PreviewBodyInput{Body: "x"}); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project: %d, want 404", rr.Code)
	}
}

// TestDocBlocks: GET /docs/{id}?as=blocks serves any document, PUT
// /docs/{id}/body takes blocks for a plan and refuses them for a spec, whose
// text changes through its rules (WL-REQ-1300).
func TestDocBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "s", Body: ruleDocV1})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "plan", Slug: "p",
		Body: "---\nstatus: draft\n---\n# P\n\nText.\n"})

	for _, d := range []model.Doc{spec, plan} {
		var got struct {
			model.BlocksBody
			Body string `json:"body"`
		}
		decodeInto(t, doReq(t, h, http.MethodGet, docPath(d.ID, "?as=blocks"), token, nil), &got)
		if len(got.Blocks) == 0 || got.BodySHA256 != sha(got.Body) {
			t.Errorf("%s read: %+v", d.Kind, got)
		}
	}

	if rr := doReq(t, h, http.MethodPut, docPath(spec.ID, "/body"), token, model.UpdateDocBodyInput{Blocks: []model.EditorBlock{sourceBlock}}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("spec blocks write: %d, want 422", rr.Code)
	}
	if rr := doReq(t, h, http.MethodPut, docPath(plan.ID, "/body"), token, model.UpdateDocBodyInput{Body: "x", Blocks: []model.EditorBlock{sourceBlock}}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body and blocks: %d", rr.Code)
	}
	if rr := doReq(t, h, http.MethodPut, docPath(plan.ID, "/body"), token, model.UpdateDocBodyInput{Blocks: []model.EditorBlock{{Type: "video"}}}); rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "video") {
		t.Errorf("video block: %d %s", rr.Code, rr.Body)
	}
	heading := model.EditorBlock{Type: "heading", Props: json.RawMessage(`{"level":1}`), Content: []model.InlineContent{{Type: "text", Text: "P2"}}}
	rr := doReq(t, h, http.MethodPut, docPath(plan.ID, "/body"), token, model.UpdateDocBodyInput{Blocks: []model.EditorBlock{heading, sourceBlock}})
	var d model.Doc
	decodeInto(t, rr, &d)
	if rr.Code != http.StatusOK || !strings.Contains(string(d.Body), "# P2\n\n<div>raw</div>") {
		t.Errorf("plan blocks write: %d body %q", rr.Code, d.Body)
	}
}

// TestShortTableRowSaves: a body whose table has a row shorter than its header
// saves as a task, a rule and a plan, and reads back as blocks (WL-REQ-1867).
func TestShortTableRowSaves(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	const table = "| a | b |\n|---|---|\n| y |\n"
	const stored = "| a | b |\n|---|---|\n| y | |\n"
	for _, c := range []struct {
		path string
		in   any
	}{
		{"/api/v1/tasks", map[string]any{"project": projID, "title": "T", "priority": "medium", "kind": "chore", "body": table}},
		{"/api/v1/rules", model.AddRuleInput{Project: projID, Heading: "R", Kind: "invariant", Body: table}},
		{"/api/v1/docs", model.CreateDocInput{Project: projID, Kind: "plan", Slug: "p", Body: "---\nstatus: draft\n---\n# P\n\n" + table}},
	} {
		rr := doReq(t, h, http.MethodPost, c.path, token, c.in)
		if rr.Code != http.StatusCreated {
			t.Errorf("%s: %d %s", c.path, rr.Code, rr.Body)
			continue
		}
		var got struct{ Body string }
		decodeInto(t, rr, &got)
		if !strings.HasSuffix(got.Body, stored) {
			t.Errorf("%s: body %q, want it to end %q", c.path, got.Body, stored)
		}
	}

	var read model.BlocksBody
	decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/tasks/WL-1?as=blocks", token, nil), &read)
	if len(read.Blocks) != 1 || read.Blocks[0].Type != "table" {
		t.Fatalf("blocks = %+v, want one table", read.Blocks)
	}
}

// linked is runs as text, with each link as [text](address).
func linked(runs []model.InlineContent) string {
	var b strings.Builder
	for _, r := range runs {
		if r.Type == "link" {
			b.WriteString("[" + linked(r.Content) + "](" + r.Href + ")")
		} else {
			b.WriteString(r.Text)
		}
	}
	return b.String()
}

// TestFileLinksGoToDocuments: on each page that shows a body, a link to a
// Markdown file goes to the document with that name: the one in the body's own
// project, or else the only one. Any other is text.
func TestFileLinksGoToDocuments(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedProjectWithKey(t, st, "OTH")
	seedProjectWithKey(t, st, "THI")
	for _, d := range []struct{ project, slug string }{
		{"proj", "both"}, {"oth", "both"}, {"oth", "elsewhere"}, {"oth", "twice"}, {"thi", "twice"},
	} {
		createDocViaAPI(t, h, token, model.CreateDocInput{Project: d.project, Kind: "plan", Slug: d.slug, Body: "# P\n\nText.\n"})
	}
	const (
		body = "[a](../both.md) [b](elsewhere.md#sec-1) [c](twice.md) [d](nowhere.md)\n"
		want = "[a](/projects/proj/plan/1) [b](/projects/oth/plan/2#sec-1) c (twice.md) d (nowhere.md)"
	)
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "plan", Slug: "links", Body: "# Links\n\n" + body})
	page := readDocPage(t, h, token, "/projects/proj/plan/2")
	if got := linked(page.Text.Preamble[0].Content); got != want {
		t.Errorf("a plan shows %s, want %s", got, want)
	}

	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "medium", "kind": "chore", "body": body})
	rule := doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: "proj", Heading: "R", Body: body, Kind: "invariant"})
	var r model.Rule
	decodeInto(t, rule, &r)
	for _, path := range []string{"/api/v1/tasks/" + task["id"].(string), "/api/v1/rules/" + r.Ref} {
		var got model.BlocksBody
		decodeInto(t, doReq(t, h, http.MethodGet, path+"?as=blocks&reading=true", token, nil), &got)
		if len(got.Blocks) != 1 || linked(got.Blocks[0].Content) != want {
			t.Errorf("%s shows %+v, want %s", path, got.Blocks, want)
		}
		// An editor gets the address as it is written
		var edit model.BlocksBody
		decodeInto(t, doReq(t, h, http.MethodGet, path+"?as=blocks", token, nil), &edit)
		if got := edit.Blocks[0].Content[0].Href; got != "../both.md" {
			t.Errorf("%s gives an editor the address %s", path, got)
		}
	}
}

// TestCodeHasColours: a page and the editor get the syntax colours of a code
// block, and blocks saved with them store the Markdown they were read from.
func TestCodeHasColours(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	const body = "A list:\n\n- One\n\n  ```go\n  return 12\n  ```\n\n```\nreturn 12\n```\n"
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "medium", "kind": "chore", "body": body})
	path := "/api/v1/tasks/" + task["id"].(string)
	want := []model.CodeColour{{Class: "k", Start: 0, End: 6}, {Class: "mi", Start: 7, End: 9}}
	var got struct {
		model.BlocksBody
		Body string `json:"body"`
	}
	for _, query := range []string{"?as=blocks&reading=true", "?as=blocks"} {
		decodeInto(t, doReq(t, h, http.MethodGet, path+query, token, nil), &got)
		if code := got.Blocks[1].Children[0]; !slices.Equal(code.Colours, want) {
			t.Errorf("%s: the colours are %+v, want %+v", query, code.Colours, want)
		}
		if got.Blocks[2].Colours != nil {
			t.Errorf("%s: code with no language has the colours %+v", query, got.Blocks[2].Colours)
		}
	}
	rec := doReq(t, h, http.MethodPatch, path, token, map[string]any{"blocks": got.Blocks})
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	decodeInto(t, doReq(t, h, http.MethodGet, path, token, nil), &got)
	if got.Body != body {
		t.Errorf("saving the blocks as they came stores %q, want %q", got.Body, body)
	}
}
