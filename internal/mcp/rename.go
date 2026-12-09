package mcp

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

type renameArgs struct {
	Project   string `json:"project"`
	Ref       string `json:"ref"`
	To        string `json:"to"`
	ToProject string `json:"to_project"`
	DryRun    bool   `json:"dry_run"`
}

func (s *server) addRenameTools() {
	s.addTool("rename", "Give a doc, rule, task, milestone or deliverable a new ref and rewrite every citation of the old one in Worklode. Name the new ref with to, or move it to another project under its next number with to_project. The old ref keeps resolving. Files in a checkout and pull requests are not touched: run `lode <kind> rename` in the checkout for those.",
		`{"type":"object","properties":{`+projectProp+`,"ref":{"type":"string","description":"The ref to rename, as written or spoken."},"to":{"type":"string","description":"The new ref, such as WL-912 or WL-SPEC-12."},"to_project":{"type":"string","description":"The key of the project to move it to."},"dry_run":{"type":"boolean","description":"Report the new ref and every rewrite, and change nothing."}},"required":["ref"]}`,
		s.rename)
}

// rename is `lode <kind> rename` without the checkout steps (WL-REQ-1945):
// the server renames the node and rewrites the backbone; the caller's files
// and pull requests are the CLI's business (WL-REQ-1948).
func (s *server) rename(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[renameArgs](req)
	if err != nil {
		return nil, err
	}
	key, err := s.requireProject(ctx, c, a.Project, a.Ref)
	if err != nil {
		return nil, err
	}
	in := model.RefRenameInput{To: strings.TrimSpace(a.To), Project: strings.TrimSpace(a.ToProject), DryRun: a.DryRun}
	if in.To == "" && in.Project == "" {
		return nil, &toolError{outcome: outcomeInvalid, msg: "Name the new ref with to, or a project to move it to with to_project."}
	}
	ps, err := listProjects(ctx, c)
	if err != nil {
		return nil, err
	}
	in.From = parseRef(a.Ref, key, projectKeys(ps))
	res, _, err := c.RenameRef(ctx, in)
	if err != nil {
		return nil, notFoundAs(err, in.From)
	}
	var b bytes.Buffer
	cli.RefRenameRender(&b, res, nil, nil, nil)
	to := in.To
	for _, r := range res.Renames {
		if r.From == in.From {
			to = r.To
		}
	}
	n := 0
	for _, w := range res.Rewrites {
		n += w.Citations
	}
	verb := "Renamed"
	if res.DryRun {
		verb = "Would rename"
	}
	return say(fmt.Sprintf("%s %s to %s, rewriting %d citations.", verb, in.From, to, n), b.String()), nil
}
