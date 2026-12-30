package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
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
	deep := sourceBlock
	for range model.MaxBlockNesting + 1 {
		deep = model.EditorBlock{Type: "callout", Children: []model.EditorBlock{deep}}
	}
	rr = doReq(t, h, http.MethodPut, "/api/v1/rules/WL-RULE-1", token, model.EditRuleInput{Heading: "R", Blocks: []model.EditorBlock{deep}})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "nested") {
		t.Errorf("deep nesting: %d %s", rr.Code, rr.Body)
	}
	long := model.EditorBlock{Type: "codeBlock", Content: []model.InlineContent{{Type: "text", Text: strings.Repeat("a\n", 50_000)}}}
	for range model.MaxBlockNesting {
		long = model.EditorBlock{Type: "bulletListItem", Children: []model.EditorBlock{long}}
	}
	rr = doReq(t, h, http.MethodPut, "/api/v1/rules/WL-RULE-1", token, model.EditRuleInput{Heading: "R", Blocks: []model.EditorBlock{long}})
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("blocks too long as Markdown: %d, want 413", rr.Code)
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

// TestBlocksWriteRefused: blocks Markdown cannot hold are refused by place, and
// nothing is stored (WL-1835).
func TestBlocksWriteRefused(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, admin, err := api.NewServer(st, api.Config{WebOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	createProject(t, st, "proj")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "medium", "kind": "chore", "body": "before\n"})
	path := "/api/v1/tasks/" + task["id"].(string)
	para := func(text string) model.EditorBlock {
		return model.EditorBlock{Type: "paragraph", Content: []model.InlineContent{{Type: "text", Text: text}}}
	}
	tab := para("one")
	tab.Children = []model.EditorBlock{para("two")}
	tab.Children[0].ID = "b2"
	rr := doReq(t, h, http.MethodPatch, path, token, map[string]any{"blocks": []model.EditorBlock{tab}})
	var got model.BodyRefusal
	decodeInto(t, rr, &got)
	if r := got.Refused; rr.Code != http.StatusUnprocessableEntity || r == nil || r.Reason != "nested" || r.BlockID != "b2" ||
		r.BlockType != "paragraph" || r.Excerpt != "two" || len(r.Path) != 2 || !strings.Contains(got.Error, r.Message) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, http.MethodPatch, path+"?as=html", token, map[string]any{"body": "x"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("as=html: %d", rr.Code)
	}
	var stored model.Task
	decodeInto(t, doReq(t, h, http.MethodGet, path, token, nil), &stored)
	if stored.Body != "before\n" {
		t.Errorf("stored %q", stored.Body)
	}

	counted := func(line string) {
		t.Helper()
		if metrics := doReq(t, admin, http.MethodGet, "/metrics", "", nil).Body.String(); !strings.Contains(metrics, line+"\n") {
			t.Errorf("metrics lack %s", line)
		}
	}
	counted(`worklode_body_editor_saves_total{kind="task",outcome="nested"} 1`)
	counted(`worklode_body_editor_saves_total{kind="task",outcome="stored"} 0`)

	// A stored write answers with the blocks it stored.
	rr = doReq(t, h, http.MethodPatch, path+"?as=blocks", token, map[string]any{"blocks": []model.EditorBlock{para("a*b*")}})
	var saved model.SavedTask
	decodeInto(t, rr, &saved)
	if rr.Code != http.StatusOK || saved.Body != "a\\*b\\*\n" || saved.BodySHA256 != sha(string(saved.Body)) ||
		len(saved.Blocks) != 1 || len(saved.Blocks[0].Content) == 0 {
		t.Errorf("%d %s", rr.Code, rr.Body)
	}
	counted(`worklode_body_editor_saves_total{kind="task",outcome="stored"} 1`)
}

// TestEditorChecks: the editor's report is counted under bounded labels.
// TestBrokenTextRefused: decoding JSON turns half an emoji and bytes that are no
// UTF-8 into U+FFFD without an error, so every blocks write looks for them in
// what was sent. A U+FFFD that was sent is stored.
func TestBrokenTextRefused(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": projID, "title": "T", "priority": "medium", "kind": "chore"})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "plan", Slug: "p", Body: "---\nstatus: draft\n---\n# P\n"})
	doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "R", Body: "x", Kind: "invariant"})
	routes := map[string]string{"/api/v1/tasks/" + task["id"].(string): http.MethodPatch, docPath(plan.ID, "/body"): http.MethodPut, "/api/v1/rules/WL-RULE-1": http.MethodPut}
	send := func(method, path, blocks string) *httptest.ResponseRecorder {
		heading := ""
		if strings.Contains(path, "/rules/") {
			heading = `"heading":"R",`
		}
		req := httptest.NewRequest(method, path, strings.NewReader(`{`+heading+`"blocks":`+blocks+`}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	for path, method := range routes {
		for name, block := range map[string]string{
			"text":       `{"type":"paragraph","content":[{"type":"text","text":"a\ud83d"}]}`,
			"link":       `{"type":"paragraph","content":[{"type":"link","href":"u","content":[{"type":"text","text":"\ude00"}]}]}`,
			"code":       `{"type":"codeBlock","content":[{"type":"text","text":"\ud83d\n"}]}`,
			"cell":       `{"type":"table","content":{"type":"tableContent","rows":[{"cells":[[{"type":"text","text":"\ud83d"}]]}]}}`,
			"caption":    `{"type":"image","props":{"url":"/u","caption":"\ud83d"}}`,
			"source":     `{"type":"source","props":{"markdown":"\ud83d"}}`,
			"bytes":      "{\"type\":\"paragraph\",\"content\":[{\"type\":\"text\",\"text\":\"\xf0\x9f\"}]}",
			"no char":    `{"type":"paragraph","content":[{"type":"text","text":"a\u0000"}]}`,
			"in an item": `{"type":"bulletListItem","children":[{"type":"paragraph","content":[{"type":"text","text":"\ud83d"}]}]}`,
		} {
			rr := send(method, path, `[{"type":"paragraph","content":[{"type":"text","text":"x"}]},`+block+`]`)
			var got model.BodyRefusal
			decodeInto(t, rr, &got)
			if r := got.Refused; rr.Code != http.StatusUnprocessableEntity || r == nil || r.Reason != "character" || len(r.Path) == 0 || r.Path[0] != 1 {
				t.Errorf("%s %s: %d %s", path, name, rr.Code, rr.Body)
			}
		}
		if rr := send(method, path, `[{"type":"paragraph","content":[{"type":"text","text":"\ufffd \ud83d\ude00"}]}]`); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "\ufffd 😀") {
			t.Errorf("%s: %d %s", path, rr.Code, rr.Body)
		}
	}
}

func TestEditorChecks(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, admin, err := api.NewServer(st, api.Config{WebOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]int{
		`{"kind":"doc","result":"same"}`:                               http.StatusNoContent,
		`{"kind":"task","result":"different","block_type":"quote"}`:    http.StatusNoContent,
		`{"kind":"task","result":"different"}`:                         http.StatusUnprocessableEntity,
		`{"kind":"task","result":"different","block_type":"the text"}`: http.StatusUnprocessableEntity,
		`{"kind":"idea","result":"same"}`:                              http.StatusUnprocessableEntity,
		`{"kind":"doc","result":"nearly"}`:                             http.StatusUnprocessableEntity,
	} {
		if rr := doReq(t, h, http.MethodPost, "/api/v1/editor-checks", token, json.RawMessage(body)); rr.Code != want {
			t.Errorf("%s: %d %s, want %d", body, rr.Code, rr.Body, want)
		}
	}
	metrics := doReq(t, admin, http.MethodGet, "/metrics", "", nil).Body.String()
	for _, line := range []string{
		`worklode_body_editor_checks_total{block_type="quote",kind="task",result="different"} 1`,
		`worklode_body_editor_checks_total{block_type="",kind="doc",result="same"} 1`,
	} {
		if !strings.Contains(metrics, line+"\n") {
			t.Errorf("metrics lack %s", line)
		}
	}
}
