package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests cover what the web app's Reviews queue and Approval page read
// and do over /api/v1 (WL-REQ-1765, WL-REQ-1766, WL-REQ-1771).

// sessionAPI sends an /api/v1 request the way the web app does: the session
// cookie and, on a write, the headers WL-REQ-1770 asks for.
func sessionAPI(t *testing.T, h http.Handler, session, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, path, nil)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = httptest.NewRequest(method, path, strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("X-Requested-With", "lode-web")
	if session != "" {
		r.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

// approvalQueue reads GET /api/v1/approvals as session, by id.
func approvalQueue(t *testing.T, h http.Handler, session, query string) (map[int64]model.AwaitingApproval, []int64) {
	t.Helper()
	rr := sessionAPI(t, h, session, "GET", "/api/v1/approvals"+query, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/approvals%s = %d, body %s", query, rr.Code, rr.Body)
	}
	var list model.ApprovalListResponse
	decodeInto(t, rr, &list)
	byID := map[int64]model.AwaitingApproval{}
	var order []int64
	for _, a := range list.Approvals {
		byID[a.ID] = a
		order = append(order, a.ID)
	}
	return byID, order
}

// approvalPage reads GET /api/v1/approvals/{id} as session.
func approvalPage(t *testing.T, h http.Handler, session string, id int64) model.ApprovalDetail {
	t.Helper()
	rr := sessionAPI(t, h, session, "GET", fmt.Sprintf("/api/v1/approvals/%d", id), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET approval %d = %d, body %s", id, rr.Code, rr.Body)
	}
	var d model.ApprovalDetail
	decodeInto(t, rr, &d)
	return d
}

// reviewsDocRow seeds one spec titled title and an awaiting approval on its
// revision 1, naming role and actor (nil for neither).
func reviewsDocRow(t *testing.T, st *store.Store, project string, number int,
	title, createdBy string, role, actor *string) int64 {
	t.Helper()
	d := seedDoc(t, st, store.DocInput{
		Project: project, Kind: "spec", Number: number,
		Slug:      fmt.Sprintf("%03d-%s", number, strings.ToLower(strings.ReplaceAll(title, " ", "-"))),
		Body:      strings.Replace(docSpecBody, "# Documents in the backbone", "# "+title, 1),
		CreatedBy: createdBy,
	})
	entity := store.DocEntityID(d.ID)
	seedEvent(t, st, "reviews-row-"+entity, func(tx *sql.Tx, _ int64) error {
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "doc", entity, "1", "", role, actor, nil)
		return err
	})
	rows := awaitingFor(t, st, d.ID)
	if len(rows) != 1 {
		t.Fatalf("approvals on %s = %d, want 1", title, len(rows))
	}
	return rows[0].ID
}

// TestApprovalQueueSaysWhoseAndWhy (WL-1003, WL-REQ-1765): every awaiting row
// is listed, oldest first, and each says from the caller's side who it waits
// on and whether they may decide it, with the refusal the decide route gives.
func TestApprovalQueueSaysWhoseAndWhy(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	seedActor(t, st, "dana", "human", "Dana", false)
	seedActor(t, st, "erin", "human", "Erin", false)
	createProject(t, st, "other")
	createProject(t, st, "solo")
	seedEvent(t, st, "queue-solo-flow", func(tx *sql.Tx, _ int64) error {
		return store.SetProjectApprovalFlow(tx, "solo", model.ApprovalFlowSnapshot{
			Flow: model.ApprovalFlow{Name: "solo", Rev: "1", SelfReview: []string{"doc"}},
		})
	})
	erin, dana, held, notHeld := "erin", "dana", "crew-backbone", "crew-science"
	erins := reviewsDocRow(t, st, "other", 1, "Erin owes this", "erin", nil, &erin)
	owners := reviewsDocRow(t, st, "other", 2, "Its owner owes this", "erin", nil, nil)
	crews := reviewsDocRow(t, st, "other", 3, "Crew owes this", "erin", &held, nil)
	otherCrews := reviewsDocRow(t, st, "other", 4, "Science owes this", "erin", &notHeld, nil)
	danas := reviewsDocRow(t, st, "other", 5, "Dana owes this", "erin", nil, &dana)
	ownNoFlow := reviewsDocRow(t, st, "other", 6, "Dana wrote this", "dana", nil, nil)
	ownSolo := reviewsDocRow(t, st, "solo", 7, "Dana wrote this alone", "dana", nil, nil)
	unready := seedUndesignatedApproval(t, st, "WL-DEL-1")

	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user", "crew-backbone"},
	})
	rows, order := approvalQueue(t, h, session, "")
	if fmt.Sprint(order) != fmt.Sprint([]int64{erins, owners, crews, otherCrews, danas, ownNoFlow, ownSolo, unready}) {
		t.Errorf("order = %v, want oldest first with nothing left out", order)
	}
	for _, c := range []struct {
		name      string
		id        int64
		waitingOn string
		want      model.ApprovalAct
	}{
		{"names somebody else", erins, "someone_else", model.ApprovalAct{Allowed: true}},
		{"names nobody, erin's document", owners, "someone_else", model.ApprovalAct{Allowed: true}},
		{"names my role", crews, "you", model.ApprovalAct{Allowed: true}},
		{"names a role I lack", otherCrews, "someone_else",
			model.ApprovalAct{Reason: "deciding this approval needs a role you do not hold"}},
		{"names me", danas, "you", model.ApprovalAct{Allowed: true}},
		{"mine, no flow", ownNoFlow, "you",
			model.ApprovalAct{Reason: "you authored this change, so you cannot decide it"}},
		{"mine under a self-review flow", ownSolo, "you", model.ApprovalAct{Allowed: true, SelfReview: true}},
		{"no revision", unready, "nobody",
			model.ApprovalAct{Reason: "no version has been chosen for review yet"}},
	} {
		got := rows[c.id]
		if got.WaitingOn != c.waitingOn || got.Decide == nil || *got.Decide != c.want {
			t.Errorf("%s: waiting on %q, decide %+v; want %q, %+v", c.name, got.WaitingOn, got.Decide, c.waitingOn, c.want)
		}
		// The offer and the act agree.
		if c.id == ownSolo {
			continue
		}
		rr := sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", c.id),
			model.DecideApprovalInput{Verdict: "approve"})
		if (rr.Code == http.StatusOK) != c.want.Allowed || !strings.Contains(rr.Body.String(), c.want.Reason) {
			t.Errorf("%s: decide = %d %s, want allowed=%v %q", c.name, rr.Code, rr.Body, c.want.Allowed, c.want.Reason)
		}
	}
	if _, order := approvalQueue(t, h, session, "?project=solo"); fmt.Sprint(order) != fmt.Sprint([]int64{ownSolo}) {
		t.Errorf("?project=solo = %v, want %d", order, ownSolo)
	}
}

// TestApprovalQueueWithoutAnIdentity: an open instance's reader is nobody, so
// nothing waits on them and every open row says to sign in.
func TestApprovalQueueWithoutAnIdentity(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	seeded := seedAwaitingPRApproval(t, st, "acme/anon#1", "Anyone")
	id, _ := seedImpactApproval(t, st, "")
	rows, _ := approvalQueue(t, h, "", "")
	if got := rows[seeded.ID]; got.WaitingOn != "nobody" || got.Decide.Allowed || !strings.Contains(got.Decide.Reason, "sign in") {
		t.Errorf("row = %q %+v, want nobody's and a reason to sign in", got.WaitingOn, got.Decide)
	}
	if d := approvalPage(t, h, "", id); d.WriteNote == nil || d.WriteNote.Allowed {
		t.Errorf("note = %+v, want it refused without an identity", d.WriteNote)
	}
	rr := sessionAPI(t, h, "", "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", seeded.ID),
		model.DecideApprovalInput{Verdict: "approve"})
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "sign in") {
		t.Errorf("decide without an identity = %d %s, want 403 saying to sign in", rr.Code, rr.Body)
	}
	assertUntouched(t, st, seeded.ID)
}

// TestApprovalQueueStaleGroups: a token whose groups are stale is told so on
// the rows a role gates, and only there (WL-REQ-1608).
func TestApprovalQueueStaleGroups(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	gated := seedPRApproval(t, st, prApprovalSeed{EntityID: "acme/stale#1", Title: "Gated", RequiredRole: "crew-backbone"})
	open := seedAwaitingPRApproval(t, st, "acme/stale#2", "Open")
	token := humanToken(t, st, "gina", "ginag", []string{"user", "crew-backbone"})
	setGroupsSyncedAgo(t, st, "gina", "25 hours")
	var list model.ApprovalListResponse
	decodeInto(t, doReq(t, h, "GET", "/api/v1/approvals", token, nil), &list)
	for _, a := range list.Approvals {
		switch a.ID {
		case gated.ID:
			if a.Decide.Allowed || !strings.Contains(a.Decide.Reason, "log in again") {
				t.Errorf("gated row: decide = %+v, want the stale-groups refusal", a.Decide)
			}
		case open.ID:
			if !a.Decide.Allowed {
				t.Errorf("open row: decide = %+v, want allowed", a.Decide)
			}
		}
	}
}

// TestApprovalPageHistoryAndCompare (WL-REQ-1766): the page's read carries the
// whole decision history, and GitHub's compare link only when an earlier
// revision was decided.
func TestApprovalPageHistoryAndCompare(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	id := seedDecidedThenCandidate(t, st, "acme/site#7", "aaa111", "bbb222")
	d := approvalPage(t, h, "", id)
	if len(d.History) != 2 || d.History[0].ID != id || d.History[0].SubjectRevision != "bbb222" ||
		d.History[1].SubjectRevision != "aaa111" || d.History[1].State != "approved" ||
		d.History[1].ResolvingActorName == "" {
		t.Errorf("history = %+v, want the candidate then its decided predecessor", d.History)
	}
	if !strings.HasSuffix(d.CompareURL, "/acme/site/compare/aaa111...bbb222") {
		t.Errorf("compare_url = %q", d.CompareURL)
	}
	if d := approvalPage(t, h, "", d.History[1].ID); d.CompareURL != "" {
		t.Errorf("compare_url = %q on the first decided revision, want none", d.CompareURL)
	}

	first := seedAwaitingPRApproval(t, st, "acme/site#8", "First review")
	seedEvent(t, st, "approval-page-refs", func(tx *sql.Tx, _ int64) error {
		return store.InsertGovernedRefs(tx, st.Now(), nil, "pr", "acme/site#7", "bbb222",
			[]store.GovernedRef{{Kind: "doc", ID: "doc:1", Revision: "3"}})
	})
	if d := approvalPage(t, h, "", first.ID); d.CompareURL != "" || len(d.Governed) != 0 || d.Governed == nil {
		t.Errorf("first review: compare %q, governed %#v; want neither", d.CompareURL, d.Governed)
	}
	if d := approvalPage(t, h, "", id); len(d.Governed) != 1 || d.Governed[0].ID != "doc:1" || d.Governed[0].Revision != "3" {
		t.Errorf("governed = %+v, want doc:1 @ 3", d.Governed)
	}
	for _, path := range []string{"/api/v1/approvals/999999999", "/api/v1/approvals/nope"} {
		if rr := doReq(t, h, "GET", path, "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rr.Code)
		}
	}
}

// TestApprovalPageNamesTheDecision: a decided row says who, when, from where
// and under which exception (WL-REQ-1766); the event's source is the surface
// the decision came from.
func TestApprovalPageNamesTheDecision(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	seedActor(t, st, "alice", "human", "Alice", true)
	seedActor(t, st, "dana", "human", "Dana Scully", false)
	createProject(t, st, "solo")
	seedEvent(t, st, "decision-solo-flow", func(tx *sql.Tx, _ int64) error {
		return store.SetProjectApprovalFlow(tx, "solo", model.ApprovalFlowSnapshot{
			Flow: model.ApprovalFlow{Name: "solo", Rev: "1", SelfReview: []string{"doc"}},
		})
	})
	own := reviewsDocRow(t, st, "solo", 1, "Dana wrote this", "dana", nil, nil)
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana Scully", "groups": []string{"user"},
	})
	if d := approvalPage(t, h, session, own); d.DecisionSource != "" || d.ResolvedAt != nil || !d.Decide.SelfReview {
		t.Errorf("before: source %q, resolved %v, decide %+v", d.DecisionSource, d.ResolvedAt, d.Decide)
	}
	rr := sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", own),
		model.DecideApprovalInput{Verdict: "approve"})
	if rr.Code != http.StatusOK {
		t.Fatalf("decide = %d, body %s", rr.Code, rr.Body)
	}
	d := approvalPage(t, h, session, own)
	if d.State != "approved" || d.ResolvingActorName != "Dana Scully" || d.ExceptionAuthorizedByName != "Dana Scully" ||
		d.FlowName != "solo" || d.FlowRev != "1" || d.ResolvedAt == nil || d.DecisionSource != "web" {
		t.Errorf("decided page = %+v", d)
	}
	if d.WaitingOn != "" || d.Decide.Allowed || d.Decide.Reason != "this approval has already been decided" {
		t.Errorf("decided row: waiting on %q, decide %+v", d.WaitingOn, d.Decide)
	}

	// The same act by token is the CLI's, and a pull request resolved with no
	// decision event was resolved on GitHub.
	pr := seedAwaitingPRApproval(t, st, "acme/source#1", "By token")
	token := humanToken(t, st, "gina", "ginag", []string{"user"})
	if rr := decideAPI(t, h, token, pr.ID, "approve"); rr.Code != http.StatusOK {
		t.Fatalf("token decide = %d, body %s", rr.Code, rr.Body)
	}
	if d := approvalPage(t, h, session, pr.ID); d.DecisionSource != "cli" {
		t.Errorf("source of a token's decision = %q, want cli", d.DecisionSource)
	}
	gh := seedDecidedThenCandidate(t, st, "acme/source#2", "aaa111", "bbb222")
	if d := approvalPage(t, h, session, approvalPage(t, h, session, gh).History[1].ID); d.DecisionSource != "github" {
		t.Errorf("source of a webhook's decision = %q, want github", d.DecisionSource)
	}
}

// TestNoteSomebodyElseWrote (WL-REQ-1925): every read of an impact review gives
// the hash of its note, also of none. A note that sends it back never replaces
// one its writer has not read. A note without it is not checked.
func TestNoteSomebodyElseWrote(t *testing.T) {
	t.Parallel()
	st, h, admin, iss := newOIDCServerWithAdmin(t)
	session := map[string]string{}
	for _, who := range []string{"dana", "erin"} {
		session[who] = sessionFor(t, h, iss, map[string]any{"preferred_username": who, "name": who, "groups": []string{"user"}})
	}
	id, _ := seedImpactApproval(t, st, "dana")
	hash := func() string {
		t.Helper()
		page := approvalPage(t, h, session["erin"], id)
		if queue, _ := approvalQueue(t, h, session["erin"], ""); queue[id].NoteSHA256 != page.NoteSHA256 {
			t.Errorf("the queue gives the hash %q, the approval %q", queue[id].NoteSHA256, page.NoteSHA256)
		}
		return page.NoteSHA256
	}
	write := func(who, text, seen string) *httptest.ResponseRecorder {
		t.Helper()
		return sessionAPI(t, h, session[who], "POST", fmt.Sprintf("/api/v1/approvals/%d/note", id),
			model.ApprovalNoteInput{Note: model.Markdown(text), NoteSHA256: seen})
	}
	want := func(rr *httptest.ResponseRecorder, note string) {
		t.Helper()
		if rr.Code != http.StatusOK {
			t.Errorf("note = %d %s, want 200", rr.Code, rr.Body)
		}
		if page := approvalPage(t, h, session["dana"], id); page.Note == nil || string(*page.Note) != note {
			t.Errorf("note = %v, want %q", page.Note, note)
		}
	}
	refused := func(rr *httptest.ResponseRecorder, note string) {
		t.Helper()
		var got model.ErrorResponse
		if rr.Code != http.StatusConflict {
			t.Errorf("note = %d %s, want 409", rr.Code, rr.Body)
		} else if decodeInto(t, rr, &got); got.Changed == "" || got.Error != "nothing was recorded, because somebody wrote or changed this note after you read it" {
			t.Errorf("refusal = %+v", got)
		}
		if page := approvalPage(t, h, session["dana"], id); page.Note == nil || string(*page.Note) != note {
			t.Errorf("note = %v, want %q kept", page.Note, note)
		}
	}

	none := hash()
	if none != store.TextSHA256("") {
		t.Errorf("hash without a note = %q, want that of the empty text", none)
	}
	want(write("dana", "Two tables change.", none), "Two tables change.")
	refused(write("erin", "Nothing changes.", none), "Two tables change.")
	// An answer that got lost is sent again, and there is nothing to lose.
	want(write("dana", "Two tables change.", none), "Two tables change.")

	read := hash()
	want(write("erin", "Three tables change.", strings.ToUpper(read)), "Three tables change.")
	refused(write("dana", "Two, really.", read), "Three tables change.")
	want(write("dana", "Two, really.", hash()), "Two, really.")
	want(write("erin", "As it was before.", ""), "As it was before.")

	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{`outcome="recorded"} 5`, `outcome="conflict"} 2`} {
		if want = `worklode_approval_acts_total{act="note",` + want; !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestNoteApprovalAPI (WL-REQ-1771): the note on an open impact review is a
// browser session's act, recorded once and attributed; a token, an open
// instance, an empty note, an ordinary review and a decided row are refused.
func TestNoteApprovalAPI(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"},
	})
	other := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "erin", "name": "Erin", "groups": []string{"user"},
	})
	id, _ := seedImpactApproval(t, st, "dana")
	path := fmt.Sprintf("/api/v1/approvals/%d/note", id)
	in := model.ApprovalNoteInput{Note: "the schema change does not reach us"}

	if rr := doReq(t, h, "POST", path, humanToken(t, st, "gina", "ginag", []string{"user"}), in); rr.Code != http.StatusForbidden {
		t.Errorf("note by token = %d, want 403", rr.Code)
	}
	if rr := sessionAPI(t, h, "", "POST", path, in); rr.Code != http.StatusUnauthorized {
		t.Errorf("note signed out = %d, want 401", rr.Code)
	}
	if rr := sessionAPI(t, h, session, "POST", path, model.ApprovalNoteInput{Note: "  "}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty note = %d, want 422", rr.Code)
	}
	pr := seedAwaitingPRApproval(t, st, "acme/ordinary#1", "Not an impact review")
	if rr := sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/note", pr.ID), in); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("note on an ordinary review = %d, want 422", rr.Code)
	}
	if d := approvalPage(t, h, session, id); d.Note != nil || !d.WriteNote.Allowed || d.Decide.Allowed {
		t.Fatalf("before: note %v, write_note %+v, decide %+v", d.Note, d.WriteNote, d.Decide)
	}

	rr := sessionAPI(t, h, session, "POST", path, in)
	if rr.Code != http.StatusOK {
		t.Fatalf("note = %d, body %s", rr.Code, rr.Body)
	}
	var a model.Approval
	decodeInto(t, rr, &a)
	if a.Note == nil || *a.Note != in.Note {
		t.Errorf("answer's note = %v, want the submitted text", a.Note)
	}
	events := storeEventsOfType(t, st, "approval.impact_noted", 1)
	var payload map[string]any
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Source != "web" || payload["actor"] != "dana" || payload["approval_id"] != float64(id) {
		t.Errorf("events = %d, first from %q with %v", len(events), events[0].Source, payload)
	}

	// Only a prior approver answers the question the note is about.
	if d := approvalPage(t, h, other, id); d.Decide.Allowed || !strings.Contains(d.Decide.Reason, "only someone who approved") {
		t.Errorf("erin's decide = %+v, want the prior-approver refusal", d.Decide)
	}
	if rr := sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/decide", id),
		model.DecideApprovalInput{Verdict: "approve"}); rr.Code != http.StatusOK {
		t.Fatalf("prior approver's decide = %d, body %s", rr.Code, rr.Body)
	}
	if d := approvalPage(t, h, session, id); d.WriteNote == nil || d.WriteNote.Allowed {
		t.Errorf("write_note on a decided review = %+v, want refused", d.WriteNote)
	}
	if rr := sessionAPI(t, h, session, "POST", path, in); rr.Code != http.StatusConflict {
		t.Errorf("note on a decided review = %d, want 409", rr.Code)
	}
}

// TestApprovalPageOfAMergedPullRequest: an open approval of a pull request that
// is merged or closed is in no queue (WL-663), and its page says why.
func TestApprovalPageOfAMergedPullRequest(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	session := sessionFor(t, h, iss, map[string]any{"preferred_username": "dana", "name": "Dana", "groups": []string{"user"}})
	seeded := seedAwaitingPRApproval(t, st, "acme/site#7", "Let the legend wrap")
	rows, _ := approvalQueue(t, h, session, "")
	var id int64
	for id = range rows {
	}
	if got := approvalPage(t, h, session, id).PRState; id == 0 || got != "" {
		t.Fatalf("approval %d of an open pull request says %q", id, got)
	}
	for _, state := range []string{"merged", "closed"} {
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE github_pull_requests SET state = $1 WHERE repo = 'acme/site' AND number = 7`, state)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if rows, _ := approvalQueue(t, h, session, ""); len(rows) != 0 {
			t.Errorf("the queue lists an approval of a %s pull request: %+v", state, rows)
		}
		if got := approvalPage(t, h, session, id).PRState; got != state {
			t.Errorf("the page of %+v says %q, want %s", seeded, got, state)
		}
	}
}
