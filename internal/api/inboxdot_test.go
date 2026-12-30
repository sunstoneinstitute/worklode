package api_test

// inboxdot_test.go covers WL-REQ-333's inbox indicator: the web app's header
// reads GET /api/v1/inbox/indicator, and these tests drive the real HTTP
// surface so the wiring to the store is proven too.

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestInboxDot pins the indicator for a signed-in actor with one review
// awaiting them directly (WL-REQ-347 bucket 1): it shows, and goes once that
// review is decided.
func TestInboxDot(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})

	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user"},
	}
	session := webLogin(t, h, "grace")

	// No pull_requests row is needed: HasInboxItems' bucket 1 and
	// DecideApproval's self-approval check both degrade gracefully when the
	// PR row behind entity_id is absent (approvals.entity_id is free text,
	// no FK to pull_requests).
	actor := "grace"
	seedEvent(t, st, "inbox-dot-approval", func(tx *sql.Tx, _ int64) error {
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "pr",
			store.PREntityID("acme/widgets", 3), "shainboxdot", "", nil, &actor, nil)
		return err
	})

	rows, err := st.ListAwaitingApprovals(context.Background())
	if err != nil {
		t.Fatalf("list awaiting approvals: %v", err)
	}
	var approvalID int64
	for _, row := range rows {
		if row.EntityID == store.PREntityID("acme/widgets", 3) {
			approvalID = row.ID
		}
	}
	if approvalID == 0 {
		t.Fatalf("seeded approval not found in the awaiting queue")
	}

	if !inboxHasItems(t, h, session) {
		t.Error("no inbox dot for an actor with one review awaiting")
	}

	decideRR := sessionAPI(t, h, session, "POST", "/api/v1/approvals/"+strconv.FormatInt(approvalID, 10)+"/decide",
		model.DecideApprovalInput{Verdict: "approve"})
	if decideRR.Code != http.StatusOK {
		t.Fatalf("decide approval status = %d, body %s", decideRR.Code, decideRR.Body.String())
	}

	if inboxHasItems(t, h, session) {
		t.Error("inbox dot still shown after the review was decided")
	}
}

// TestHasInboxItemsCalledOnce is a structural guard for WL-REQ-333's
// once-per-request rule: getInboxIndicator (inbox.go) is the only place in
// internal/api that calls store.Store.HasInboxItems. Another call site would
// mean a route computing the flag itself.
func TestHasInboxItemsCalledOnce(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no source files found; the glob is wrong, not the package")
	}
	fset := token.NewFileSet()
	calls := map[string]int{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "HasInboxItems" {
				calls[filepath.Base(path)]++
			}
			return true
		})
	}
	if want := map[string]int{"inbox.go": 1}; !maps.Equal(calls, want) {
		t.Errorf("HasInboxItems call sites = %v, want %v", calls, want)
	}
}
