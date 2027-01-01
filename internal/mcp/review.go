package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// approvalInstruction is the WL-REQ-1842 fallback instruction.
const approvalInstruction = "Ask the user with your question tool (e.g. AskUserQuestion), offering these choices. Ask why when they request changes or reject, and pass the reason as the note; a note is optional when they approve. In a voice conversation, read the approval and the choices and wait for the verdict. Then call approval_decide with that verdict and confirmed=true."

// reconnectAnswer is the WL-REQ-1842 answer to a decide refused for stale
// group claims.
const reconnectAnswer = "Your group membership is out of date, so the approval was not decided. Reconnect the Worklode connector to log in again, then decide again."

// approvalChoices are the WL-REQ-1842 verdicts as offered; verdictOf maps
// one to the API's spelling.
var approvalChoices = []string{"approve", "request changes", "reject"}

// elicitVerdict is the id of approval_decide's input request and the name of
// its verdict field; elicitNote is the note field.
const (
	elicitVerdict = "verdict"
	elicitNote    = "note"
)

type docReviewersArgs struct {
	Project   string   `json:"project"`
	ID        string   `json:"id"`
	Reviewers []string `json:"reviewers"`
}

type approvalRequestArgs struct {
	Project string `json:"project"`
	Doc     string `json:"doc"`
}

type approvalListArgs struct {
	State  string `json:"state"`
	Cursor string `json:"cursor"`
}

type approvalAddArgs struct {
	Project  string `json:"project"`
	Entity   string `json:"entity"`
	Approver string `json:"approver"`
}

type approvalDecideArgs struct {
	ID        int64  `json:"id"`
	Verdict   string `json:"verdict"`
	Note      string `json:"note"`
	Revision  string `json:"revision"`
	Confirmed bool   `json:"confirmed"`
}

const docRefProp = `{"type":"string","description":"A spec or plan's ref, as written or spoken."}`

func (s *server) addReviewTools() {
	s.addTool("doc_reviewers", "Show a document's reviewers and who has not yet decided. With reviewers, replace the set.",
		`{"type":"object","properties":{`+projectProp+`,"id":`+docRefProp+`,"reviewers":{"type":"array","items":{"type":"string"},"description":"The actor ids that review the document."}},"required":["id"]}`,
		s.docReviewers)
	s.addTool("approval_request", "Ask a document's reviewers for their verdict on its current version.",
		`{"type":"object","properties":{`+projectProp+`,"doc":`+docRefProp+`},"required":["doc"]}`,
		s.approvalRequest)
	s.addTool("approval_list", "List the approvals in one state, by default those waiting on a decision, ten at a time.",
		`{"type":"object","properties":{"state":{"type":"string","description":"Only approvals in this state: awaiting (the default), changes_requested, approved or rejected."},"cursor":{"type":"string","description":"The cursor from the previous page."}}}`,
		s.approvalList)
	s.addTool("approval_add", "Require an approval from one person on a document or task.",
		`{"type":"object","properties":{`+projectProp+`,"entity":{"type":"string","description":"The document or task's ref, as written or spoken."},"approver":{"type":"string","description":"The actor id that decides."}},"required":["entity","approver"]}`,
		s.approvalAdd)
	s.addTool("approval_decide", "Record the user's verdict on an approval. The verdict is the user's call: never decide on their behalf. Pass confirmed=true only with the verdict the user gave, and the revision the user was shown.",
		`{"type":"object","properties":{"id":{"type":"integer","description":"The approval's id."},"verdict":{"type":"string","enum":["approve","request changes","reject"]},"note":{"type":"string","description":"The user's note on the verdict: why. Required with request changes and reject."},"revision":{"type":"string","description":"The revision the user was shown, from the unconfirmed call. An editorial or deliverable sign-off needs it."},"confirmed":{"type":"boolean","description":"The user gave this verdict."}},"required":["id"]}`,
		s.approvalDecide)
}

// docReviewers reads the reviewers from GET /docs/{id} (D3) or replaces them.
func (s *server) docReviewers(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[docReviewersArgs](req)
	if err != nil {
		return nil, err
	}
	d, err := s.docID(ctx, c, a.Project, a.ID)
	if err != nil {
		return nil, err
	}
	ref := cli.DocRef(d)
	if a.Reviewers != nil {
		if _, _, err := c.SetDocReviewers(ctx, d.ID, model.SetDocReviewersInput{Reviewers: a.Reviewers}); err != nil {
			return nil, err
		}
		return say(fmt.Sprintf("%s is reviewed by %s.", ref, orNobody(a.Reviewers)), nil), nil
	}
	det, _, err := c.GetDoc(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	return say(fmt.Sprintf("%s is reviewed by %s; awaiting %s.", ref, orNobody(det.Reviewers), orNobody(det.ReviewersAwaiting)),
		map[string][]string{"reviewers": det.Reviewers, "awaiting": det.ReviewersAwaiting}), nil
}

func orNobody(names []string) string {
	if len(names) == 0 {
		return "nobody"
	}
	return strings.Join(names, ", ")
}

func (s *server) approvalRequest(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[approvalRequestArgs](req)
	if err != nil {
		return nil, err
	}
	d, err := s.docID(ctx, c, a.Project, a.Doc)
	if err != nil {
		return nil, err
	}
	got, _, err := c.RequestDocApproval(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	return say(fmt.Sprintf("Asked the reviewers of %s for their verdict on version %d.", cli.DocRef(got), got.Version), nil), nil
}

func (s *server) approvalList(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[approvalListArgs](req)
	if err != nil {
		return nil, err
	}
	state := strings.ReplaceAll(strings.TrimSpace(a.State), " ", "_")
	if state == "" {
		state = "awaiting"
	}
	r, _, err := c.ListApprovals(ctx, model.ApprovalListParams{State: state})
	if err != nil {
		return nil, err
	}
	rows := r.Approvals
	label := strings.ReplaceAll(state, "_", " ")
	if len(rows) == 0 {
		return say(fmt.Sprintf("No approvals are %s.", label), nil), nil
	}
	page, next, err := pageOf(rows, a.Cursor, s.cfg.SessionSecret)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	cli.ApprovalTable(&b, page)
	if next != "" {
		fmt.Fprintf(&b, "\nMore approvals: call approval_list again with cursor %q.\n", next)
	}
	return say(fmt.Sprintf("%d approvals are %s.", len(rows), label), b.String()), nil
}

// approvalAdd requires approver on a document, or on a task when the ref
// names no document.
func (s *server) approvalAdd(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[approvalAddArgs](req)
	if err != nil {
		return nil, err
	}
	in := model.RequireApprovalInput{Actor: a.Approver}
	name := ""
	d, err := s.docID(ctx, c, a.Project, a.Entity)
	var te *toolError
	switch {
	case err == nil:
		in.EntityKind, in.EntityID, name = "doc", model.DocEntityID(d.ID), cli.DocRef(d)
	case errors.As(err, &te) && te.outcome == outcomeNotFound:
		task, err := s.taskRef(ctx, c, a.Project, a.Entity)
		if err != nil {
			return nil, err
		}
		if _, _, err := c.GetTask(ctx, task); err != nil {
			return nil, err
		}
		in.EntityKind, in.EntityID, name = "task", task, task
	default:
		return nil, err
	}
	got, _, err := c.RequireApproval(ctx, in)
	if err != nil {
		return nil, err
	}
	return say(approvalAsked(got, name, a.Approver), nil), nil
}

// approvalAsked says what became of a request that approver decide on name.
// The server answers a request it already has with the approval that is there,
// so got may wait on somebody else, or be decided.
func approvalAsked(got model.Approval, name, approver string) string {
	mine := got.RequiredActor != nil && *got.RequiredActor == approver
	if mine && got.State == "awaiting" {
		return fmt.Sprintf("Approval %d on %s now waits on %s.", got.ID, name, approver)
	}
	who := "anybody but the author"
	switch {
	case got.RequiredActor != nil:
		who = *got.RequiredActor
	case got.RequiredRole != nil && *got.RequiredRole != "":
		who = "somebody with the role " + *got.RequiredRole
	}
	who = " and waits on " + who
	if got.State == "approved" || got.State == "rejected" {
		who = ", and it is not on record by whom"
		if got.ResolvingActor != nil {
			who = " by " + *got.ResolvingActor
		}
	}
	out := fmt.Sprintf("Approval %d on %s was already there. It is %s%s.",
		got.ID, name, strings.ReplaceAll(got.State, "_", " "), who)
	if !mine {
		out += fmt.Sprintf(" %s was not asked. To ask them as well, use the lode tool with a lane of its own: approval add %s %s --lane <name> --actor %s",
			approver, got.EntityKind, got.EntityID, approver)
	}
	return out
}

// approvalDecide records a verdict only when the user gave it: a confirmed
// verdict, or an accepted elicitation (WL-REQ-1842, D4). Otherwise it returns
// the approval's facts, the choices and the instruction, and decides nothing.
func (s *server) approvalDecide(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	a, err := argsOf[approvalDecideArgs](req)
	if err != nil {
		return nil, err
	}
	row, err := openApproval(ctx, c, a.ID)
	if err != nil {
		return nil, err
	}
	if a.Confirmed && a.Verdict != "" {
		return s.decide(ctx, c, row, a.Verdict, a.Note, a.Revision)
	}
	if resp, answered := req.Params.InputResponses[elicitVerdict]; answered {
		if er, ok := resp.(*mcp.ElicitResult); ok && er.Action == "accept" {
			verdict, _ := er.Content[elicitVerdict].(string)
			note, _ := er.Content[elicitNote].(string)
			if verdict != "" {
				return s.decide(ctx, c, row, verdict, note, req.Params.RequestState)
			}
		}
		return say(fmt.Sprintf("The user gave no verdict on approval %d; nothing was decided.", row.ID), nil), nil
	}
	who, _, err := c.WhoAmI(ctx)
	if err != nil {
		return nil, err
	}
	facts := fmt.Sprintf("Approval %d on %s %s (%s), revision %s, decided by %s.",
		row.ID, row.EntityKind, row.EntityID, row.Title, revisionOf(row), who.ID)
	if canElicit(req) {
		schema, _ := json.Marshal(map[string]any{"type": "object", "required": []string{elicitVerdict}, "properties": map[string]any{
			elicitVerdict: map[string]any{"type": "string", "title": "Your verdict", "enum": approvalChoices},
			elicitNote:    map[string]any{"type": "string", "title": "Why (required to request changes or reject)"},
		}})
		// The state brings back the revision the user was shown, which the
		// row may have left by the time they answer.
		return &mcp.CallToolResult{RequestState: row.SubjectRevision, InputRequests: mcp.InputRequestMap{elicitVerdict: &mcp.ElicitParams{
			Mode: "form", Message: facts, RequestedSchema: json.RawMessage(schema),
		}}}, nil
	}
	return say("Ask the user for their verdict. Nothing was decided.", struct {
		Approval    int64    `json:"approval"`
		Entity      string   `json:"entity"`
		Title       string   `json:"title"`
		Revision    string   `json:"revision"`
		Approver    string   `json:"approver"`
		Choices     []string `json:"choices"`
		Instruction string   `json:"instruction"`
	}{row.ID, row.EntityKind + " " + row.EntityID, row.Title, revisionOf(row), who.ID, approvalChoices, approvalInstruction}), nil
}

func revisionOf(a model.AwaitingApproval) string {
	if a.SubjectRevision == "" {
		return "current"
	}
	return a.SubjectRevision
}

// openApproval finds approval id among the rows that can still be decided:
// awaiting or changes_requested (WL-REQ-1608).
func openApproval(ctx context.Context, c *cli.Client, id int64) (model.AwaitingApproval, error) {
	for _, state := range []string{"awaiting", "changes_requested"} {
		r, _, err := c.ListApprovals(ctx, model.ApprovalListParams{State: state})
		if err != nil {
			return model.AwaitingApproval{}, err
		}
		for _, a := range r.Approvals {
			if a.ID == id {
				return a, nil
			}
		}
	}
	return model.AwaitingApproval{}, &toolError{outcome: outcomeNotFound, msg: fmt.Sprintf("No approval %d is waiting on a decision.", id)}
}

func (s *server) decide(ctx context.Context, c *cli.Client, row model.AwaitingApproval, verdict, note, revision string) (*mcp.CallToolResult, error) {
	verdict = strings.ReplaceAll(strings.TrimSpace(verdict), " ", "_")
	if strings.TrimSpace(note) == "" && (verdict == "request_changes" || verdict == "reject") {
		return nil, &toolError{outcome: outcomeInvalid, msg: fmt.Sprintf("Nothing was decided on approval %d. Ask the user why, and call approval_decide again with their reason as the note.", row.ID)}
	}
	got, _, err := c.DecideApproval(ctx, row.ID, model.DecideApprovalInput{Verdict: verdict, Note: note, Revision: revision})
	var ce *cli.ClientError
	if errors.As(err, &ce) && ce.Status == http.StatusForbidden && strings.Contains(ce.Msg, "log in again") {
		return nil, &toolError{outcome: outcomeRefused, msg: reconnectAnswer}
	}
	if err != nil {
		return nil, err
	}
	answer := fmt.Sprintf("Recorded %s on approval %s.", strings.ReplaceAll(got.State, "_", " "), strconv.FormatInt(got.ID, 10))
	if got.PromotedTo != "" {
		answer += fmt.Sprintf(" It created project %s.", got.PromotedTo)
	}
	return say(answer, nil), nil
}
