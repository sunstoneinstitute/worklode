package mcp

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolSetHeader picks the tool set per request (WL-REQ-1864). It is read on
// every request, so the server keeps no state per client.
const toolSetHeader = "Worklode-Tools"

// cliTools is the tool set `Worklode-Tools: cli` offers.
var cliTools = map[string]bool{"lode": true, "project_list": true, "project_resolve": true, "project_use": true}

// toolSetOf reports whether the header names a tool set and whether it is
// the cli set. An unknown value is !ok; the caller answers invalid.
func toolSetOf(h http.Header) (cli, ok bool) {
	switch h.Get(toolSetHeader) {
	case "":
		return false, true
	case "cli":
		return true, true
	}
	return false, false
}

// toolSet narrows tools/list and tools/call to the request's tool set.
func (s *server) toolSet(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		var h http.Header
		if extra := req.GetExtra(); extra != nil {
			h = extra.Header
		}
		if cli, _ := toolSetOf(h); !cli {
			return next(ctx, method, req)
		}
		switch r := req.(type) {
		case *mcp.CallToolRequest:
			if !cliTools[r.Params.Name] {
				s.cfg.Metrics.toolCall(r.Params.Name, outcomeInvalid)
				return errorResult("invalid: " + r.Params.Name + " is not offered under Worklode-Tools: cli. Use the lode tool."), nil
			}
		case *mcp.ListToolsRequest:
			res, err := next(ctx, method, req)
			if l, ok := res.(*mcp.ListToolsResult); ok && err == nil {
				kept := l.Tools[:0:0]
				for _, t := range l.Tools {
					if cliTools[t.Name] {
						kept = append(kept, t)
					}
				}
				l.Tools = kept
			}
			return res, err
		}
		return next(ctx, method, req)
	}
}
