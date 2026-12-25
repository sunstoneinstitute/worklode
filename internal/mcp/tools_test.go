package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	lodecmd "github.com/sunstoneinstitute/worklode/internal/cmd"
)

// wantTools is the WL-REQ-1824 tool table, transcribed, with the rename
// tool WL-REQ-1945 adds to it and the lode tool WL-REQ-1862 adds. A tool added or
// dropped without changing that rule fails TestToolsListMatchesTable.
var wantTools = []string{
	"project_list", "project_resolve", "project_use",
	"search", "show",
	"file",
	"task_list", "task_add", "task_update", "task_set_state",
	"doc_list", "doc_add", "doc_edit", "doc_transition",
	"rule_list", "rule_add", "rule_edit", "rule_link", "rule_supersede",
	"rename",
	"doc_reviewers", "approval_request", "approval_list", "approval_add", "approval_decide",
	"decision_list", "decision_show", "decision_add", "decision_resolve",
	"lode",
}

func TestToolsListMatchesTable(t *testing.T) {
	rr := post(t, New(Config{API: stubAPI, Lode: LodeCLI{Run: lodecmd.RunRemote, CommandPath: lodecmd.CommandPath}}), "wl_test", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	body := rr.Body.String()
	if i := strings.Index(body, "data: "); i >= 0 {
		body = body[i+len("data: "):]
	}
	var resp struct {
		Result struct {
			Tools []struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &resp); err != nil {
		t.Fatalf("tools/list = %d %s: %v", rr.Code, rr.Body, err)
	}
	var got []string
	for _, tl := range resp.Result.Tools {
		got = append(got, tl.Name)
	}
	want := slices.Clone(wantTools)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("tools/list = %v\nwant (WL-REQ-1824) %v", got, want)
	}
}

func toolsReq(t *testing.T, tools, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer wl_test")
	if tools != "" {
		req.Header.Set("Worklode-Tools", tools)
	}
	rr := httptest.NewRecorder()
	New(Config{API: stubAPI, Lode: LodeCLI{Run: lodecmd.RunRemote, CommandPath: lodecmd.CommandPath}}).ServeHTTP(rr, req)
	return rr
}

// TestToolSetHeader is WL-REQ-1864: no header lists every tool, cli lists
// four, anything else answers invalid, and show under cli answers invalid.
func TestToolSetHeader(t *testing.T) {
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	names := func(rr *httptest.ResponseRecorder) []string {
		var out []string
		for _, m := range regexp.MustCompile(`"name":"([a-z_]+)"`).FindAllStringSubmatch(rr.Body.String(), -1) {
			out = append(out, m[1])
		}
		slices.Sort(out)
		return out
	}
	if got := names(toolsReq(t, "", list)); len(got) != len(wantTools) {
		t.Errorf("no header lists %d tools, want %d: %v", len(got), len(wantTools), got)
	}
	want := []string{"lode", "project_list", "project_resolve", "project_use"}
	if got := names(toolsReq(t, "cli", list)); !slices.Equal(got, want) {
		t.Errorf("cli lists %v, want %v", got, want)
	}
	for _, body := range []string{list, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`} {
		if rr := toolsReq(t, "bogus", body); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid") {
			t.Errorf("bogus header = %d %s, want 400 invalid", rr.Code, rr.Body)
		}
	}
	rr := toolsReq(t, "cli", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"show","arguments":{"ref":"WL-1"}}}`)
	if b := rr.Body.String(); !strings.Contains(b, `"isError":true`) || !strings.Contains(b, "invalid") {
		t.Errorf("show under cli = %d %s, want an invalid error result", rr.Code, b)
	}
}
