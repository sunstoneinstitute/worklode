package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	lodecmd "github.com/sunstoneinstitute/worklode/internal/cmd"
)

// TestLodeToolResultClass: the lode tool's last block and structuredContent
// carry the WL-REQ-1965 exit code and class.
func TestLodeToolResultClass(t *testing.T) {
	s := &server{cfg: Config{API: stubAPI, Lode: LodeCLI{Run: lodecmd.RunRemote, CommandPath: lodecmd.CommandPath}}}
	for _, tc := range []struct {
		name, token string
		args        []string
		last        string
		code        int
		class       string
	}{
		{"401", "wl_other", []string{"task", "show", "WL-1"}, "exit code 3 (unauthenticated)", 3, "unauthenticated"},
		{"RemoteError", "wl_test", []string{"work", "next"}, "exit code 2 (usage)", 2, "usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, _ := json.Marshal(map[string]any{"args": tc.args})
			req := &mcp.CallToolRequest{
				Params: &mcp.CallToolParamsRaw{Name: "lode", Arguments: args},
				Extra:  &mcp.RequestExtra{Header: http.Header{"Authorization": {"Bearer " + tc.token}}},
			}
			res, err := s.tool("lode", s.lode)(context.Background(), req)
			if err != nil || !res.IsError || len(res.Content) != 3 {
				t.Fatalf("res = %+v, err = %v", res, err)
			}
			if got := res.Content[2].(*mcp.TextContent).Text; got != tc.last {
				t.Errorf("last block = %q, want %q", got, tc.last)
			}
			want := map[string]any{"exit_code": tc.code, "class": tc.class}
			if got, _ := res.StructuredContent.(map[string]any); got["exit_code"] != want["exit_code"] || got["class"] != want["class"] {
				t.Errorf("structuredContent = %v, want %v", res.StructuredContent, want)
			}
		})
	}
}
