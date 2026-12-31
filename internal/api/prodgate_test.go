package api_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// prodGate runs the release's own check, scripts/require-approval.sh, against
// this server.
type prodGate struct {
	t          *testing.T
	url, token string
}

func newProdGate(t *testing.T, h http.Handler, token string) prodGate {
	t.Helper()
	for _, tool := range []string{"bash", "curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return prodGate{t, srv.URL, token}
}

// want asks for an approval by the publishers and checks the answer, whose
// words must hold says.
func (g prodGate) want(pass bool, says, kind, id, revision string) {
	g.t.Helper()
	cmd := exec.Command("bash", "../../scripts/require-approval.sh", kind, id, revision, "publishers")
	cmd.Env = append(os.Environ(), "WORKLODE_URL="+g.url, "WORKLODE_TOKEN="+g.token)
	out, err := cmd.CombinedOutput()
	if (err == nil) != pass || !strings.Contains(string(out), says) {
		g.t.Errorf("%s %s at %s: %v, want pass %v and %q: %s", kind, id, revision, err, pass, says, out)
	}
}

// TestProdGateSeesTheReviewsOfAMergedPR: a review nobody finished stays in the
// full list after the merge, though it leaves the queue.
func TestProdGateSeesTheReviewsOfAMergedPR(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	gate := newProdGate(t, h, token)
	pat := humanToken(t, st, "pat", "path", []string{"user", "publishers"})
	pr := seedAwaitingPRApproval(t, st, "acme/site#7", "Ship it")
	head := queryString(t, st, `SELECT subject_revision FROM approvals WHERE id = `+strconv.FormatInt(pr.ID, 10))
	var prod model.Approval
	decodeInto(t, doReq(t, h, "POST", "/api/v1/approvals", token, model.RequireApprovalInput{
		EntityKind: "pr", EntityID: "acme/site#7", Revision: head, Lane: "prod", Role: "publishers"}), &prod)
	if rr := decideAPI(t, h, pat, prod.ID, "approve"); rr.Code != http.StatusOK {
		t.Fatalf("approve = %d: %s", rr.Code, rr.Body)
	}
	seedEvent(t, st, "merge-7", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE github_pull_requests SET state = 'merged'`)
		return err
	})

	for _, state := range []string{"awaiting", "changes_requested"} {
		seedEvent(t, st, "review-7-"+state, func(tx *sql.Tx, _ int64) error {
			_, err := tx.Exec(`UPDATE approvals SET state = $1 WHERE id = $2`, state, pr.ID)
			return err
		})
		gate.want(false, "review is "+strings.ReplaceAll(state, "_", " "), "pr", "acme/site#7", head)
		var queue model.ApprovalListResponse
		decodeInto(t, doReq(t, h, "GET", "/api/v1/approvals?state="+state, token, nil), &queue)
		if len(queue.Approvals) != 0 {
			t.Errorf("%s still lists the review of a merged pull request: %+v", state, queue.Approvals)
		}
	}
	if rr := decideAPI(t, h, token, pr.ID, "approve"); rr.Code != http.StatusOK {
		t.Fatalf("approve = %d: %s", rr.Code, rr.Body)
	}
	gate.want(true, "is approved", "pr", "acme/site#7", head)
}

// TestProdGateTakesTwoPeople: nobody can let a release through alone, whatever
// they file, approve, or push in between.
func TestProdGateTakesTwoPeople(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	gate := newProdGate(t, h, token)
	createProject(t, st, "tools")
	pat := humanToken(t, st, "pat", "path", []string{"user", "publishers"})
	umi := humanToken(t, st, "umi", "umih", []string{"user"})
	release := createDeliverableNamed(t, h, token, "tools", "Release")
	const sha, next = "0123456789012345678901234567890123456789", "9876543210987654321098765432109876543210"
	ask := func(who, kind, id, revision, lane, role string) int64 {
		t.Helper()
		rr := doReq(t, h, "POST", "/api/v1/approvals", who, model.RequireApprovalInput{
			EntityKind: kind, EntityID: id, Revision: revision, Lane: lane, Role: role})
		if rr.Code != http.StatusCreated {
			t.Fatalf("ask = %d: %s", rr.Code, rr.Body)
		}
		var a model.Approval
		decodeInto(t, rr, &a)
		return a.ID
	}
	approve := func(who string, id int64) {
		t.Helper()
		if rr := decideAPI(t, h, who, id, "approve"); rr.Code != http.StatusOK {
			t.Fatalf("approve = %d: %s", rr.Code, rr.Body)
		}
	}

	approve(umi, ask(umi, "deliverable", release, sha, "", ""))
	gate.want(false, "Nobody was asked", "deliverable", release, sha)
	mine := ask(umi, "deliverable", release, sha, "prod", "publishers")
	if rr := decideAPI(t, h, umi, mine, "approve"); rr.Code != http.StatusForbidden {
		t.Errorf("umi approves without the role = %d: %s", rr.Code, rr.Body)
	}
	gate.want(false, "prod is awaiting", "deliverable", release, sha)
	approve(pat, mine)
	gate.want(true, "is approved", "deliverable", release, sha)

	approve(pat, ask(pat, "deliverable", release, next, "", "publishers"))
	gate.want(false, "pat asked for this approval and gave it too", "deliverable", release, next)

	// A new head carries the requirement along, and with it who filed it.
	pr := seedAwaitingPRApproval(t, st, "acme/tools#3", "Ship it")
	seedEvent(t, st, "drop-3", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`DELETE FROM approvals WHERE id = $1`, pr.ID)
		return err
	})
	approve(pat, ask(pat, "pr", "acme/tools#3", sha, "", "publishers"))
	seedEvent(t, st, "push-3", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.DesignateRevision(tx, st.Now(), "pr", "acme/tools#3", next)
		return err
	})
	var rows model.ApprovalListResponse
	decodeInto(t, doReq(t, h, "GET", "/api/v1/approvals?entity_kind=pr&entity_id=acme%2Ftools%233", token, nil), &rows)
	if len(rows.Approvals) != 1 || rows.Approvals[0].SubjectRevision != next {
		t.Fatalf("after the push: %+v", rows.Approvals)
	}
	approve(pat, rows.Approvals[0].ID)
	gate.want(false, "pat asked for this approval and gave it too", "pr", "acme/tools#3", next)
}
