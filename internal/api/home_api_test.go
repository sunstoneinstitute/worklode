package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getHomeAs reads GET /api/v1/home under a web session, "" for none.
func getHomeAs(t *testing.T, h http.Handler, session string) model.HomeResponse {
	t.Helper()
	rr := withSession(t, h, "GET", "/api/v1/home", session, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/home = %d, want 200; body %s", rr.Code, rr.Body)
	}
	var home model.HomeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &home); err != nil {
		t.Fatalf("decode home: %v; body %s", err, rr.Body)
	}
	return home
}

// pollHome reads Home until ready accepts it or a 10s deadline passes. Needed
// because the events the brief reads are gated by a commit horizon
// (events_test.go's eventHorizon) that a concurrent transaction elsewhere on
// the same Postgres instance can hold back.
func pollHome(t *testing.T, h http.Handler, session string, ready func(*model.MorningBrief) bool) model.HomeResponse {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		home := getHomeAs(t, h, session)
		if home.Brief != nil && ready(home.Brief) {
			return home
		}
		if time.Now().After(deadline) {
			t.Fatalf("Home never showed the wanted brief; last: %+v", home.Brief)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// postReviewed presses "Reviewed through now" as the web app does: the
// session cookie, the page-script headers (WL-REQ-1770) and a JSON cutoff.
func postReviewed(h http.Handler, session, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/v1/home/reviewed", strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Requested-With", "lode-web")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func cutoffBody(id int64) string { return fmt.Sprintf(`{"cutoff":%d}`, id) }

// kindTexts lists the text of every entry folded into a brief tier's lines.
func kindTexts(kinds []model.MorningBriefKind) []string {
	var out []string
	for _, k := range kinds {
		for _, e := range k.Entries {
			var text string
			for _, p := range e.Sentence {
				text += p.Text
			}
			out = append(out, text)
		}
	}
	return out
}

// itemTexts lists the text of the lines that need the person.
func itemTexts(items []model.MorningBriefItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

func wantCursor(t *testing.T, st *store.Store, actor string, want int64) {
	t.Helper()
	got, err := st.ActorEventCursor(context.Background(), actor)
	if err != nil {
		t.Fatalf("actor event cursor: %v", err)
	}
	if got != want {
		t.Errorf("ActorEventCursor = %d, want %d", got, want)
	}
}

// TestHomeOpen covers Home with nobody signed in (LODE_WEB_OPEN): every
// project, newest activity first, never a role or a signal — those claim a
// relationship an anonymous viewer does not have — and no brief, because
// there is no boundary to keep.
func TestHomeOpen(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj1")
	createProject(t, st, "proj2")
	createProject(t, st, "untouched")

	// A driven clock, because task timestamps are truncated to the second:
	// two tasks created in the same wall-clock second would tie, and the tie
	// break is project id ascending — which is the order this test is about
	// proving Home does not use.
	now := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })
	for _, p := range []string{"proj1", "proj2"} {
		createTaskViaAPI(t, h, token, map[string]any{
			"project": p, "title": "Work", "priority": "medium", "kind": "feature",
		})
		now = now.Add(time.Hour)
	}

	home := getHomeAs(t, h, "")
	if home.Mode != "open" || home.Brief != nil {
		t.Errorf("mode = %q, brief = %+v, want open and no brief", home.Mode, home.Brief)
	}
	var order []string
	for _, c := range home.Cards {
		order = append(order, c.Project)
		if c.Role != "" || c.Signal != "" {
			t.Errorf("card %s claims role %q, signal %q for an anonymous viewer", c.Project, c.Role, c.Signal)
		}
		if (c.LastActivity == nil) != (c.Project == "untouched") {
			t.Errorf("card %s last activity = %v", c.Project, c.LastActivity)
		}
	}
	if want := []string{"proj2", "proj1", "untouched"}; !slices.Equal(order, want) {
		t.Errorf("card order = %v, want %v", order, want)
	}
}

// TestHomeActorTiers drives Home as a logged-in person and pins the tier
// order: approvals awaiting you, then projects you lead, then projects you
// are on. The seeded activity runs the other way round (pawait is the oldest,
// pmember the newest), so a Home that sorted by activity alone would answer
// the exact reverse.
func TestHomeActorTiers(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	token := seedActor(t, st, "alice", "human", "Alice", true)

	createProject(t, st, "pawait")
	createProject(t, st, "plead")
	createProject(t, st, "pmember")
	createProject(t, st, "pother")

	// Driven clock: task timestamps truncate to the second, so activity has
	// to be spaced deliberately for "tier beats recency" to mean anything.
	now := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })

	awaitTask := createTaskViaAPI(t, h, token, map[string]any{
		"project": "pawait", "title": "Awaiting work", "priority": "medium", "kind": "feature",
	})["id"].(string)

	// Seeded before the other two projects' tasks so pawait stays the least
	// recently active project whatever the PR upsert touches.
	seedEvent(t, st, "home-approval", func(tx *sql.Tx, _ int64) error {
		if _, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "acme/widgets", Number: 7, Title: "Awaiting PR", State: "open",
			HeadRef: awaitTask + "-awaiting", HeadSHA: "shaawait",
			URL: "https://github.com/acme/widgets/pull/7", OpenedAt: st.Now(),
		}, ""); err != nil {
			return err
		}
		role := "science-leads"
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "pr",
			store.PREntityID("acme/widgets", 7), "shaawait", "", &role, nil, nil)
		return err
	})

	now = now.Add(time.Hour)
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "plead", "title": "Lead work", "priority": "medium", "kind": "feature",
	})
	now = now.Add(time.Hour)
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "pmember", "title": "Member work", "priority": "medium", "kind": "feature",
	})

	// The groups claim is what reaches the approval's required_role: the
	// awaiting tier is earned by the group, not by being named personally.
	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user", "science-leads"},
	}
	session := webLogin(t, h, "grace")

	// Crew rows come after login: the actor row is minted by the callback.
	seedEvent(t, st, "home-crew", func(tx *sql.Tx, eventID int64) error {
		if err := store.AddParticipant(tx, st.Now(), "plead", "grace", "engineer", true, false, "alice", eventID); err != nil {
			return err
		}
		return store.AddParticipant(tx, st.Now(), "pmember", "grace", "engineer", false, false, "alice", eventID)
	})

	home := getHomeAs(t, h, session)
	if home.Mode != "actor" {
		t.Errorf("mode = %q, want actor", home.Mode)
	}
	var got [][3]string
	for _, c := range home.Cards {
		got = append(got, [3]string{c.Project, c.Role, c.Signal})
	}
	// The awaiting card is a non-member's, so it carries no role at all.
	want := [][3]string{
		{"pawait", "", "1 approval awaiting you"},
		{"plead", "Lead", "You lead this project"},
		{"pmember", "Member", "You are on this project"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("cards = %v, want %v", got, want)
	}
}

// TestHomeEmpty covers a signed-in actor on no project with nothing awaiting
// them: no card for a project they are not on, and no brief.
func TestHomeEmpty(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj1")
	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user"},
	}
	session := webLogin(t, h, "grace")

	home := getHomeAs(t, h, session)
	if home.Mode != "empty" || home.Cards == nil || len(home.Cards) != 0 || home.Brief != nil {
		t.Errorf("home = %+v, want mode empty, an empty card list and no brief", home)
	}
	if rr := withSession(t, h, "GET", "/api/v1/home", "", ""); rr.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/home with no session = %d, want 401", rr.Code)
	}
}

// seedBriefTasks creates tasks WL-1 to WL-n in proj1, so the brief events a
// test records name tasks a user may read (WL-RULE-1918). The events that
// create them carry no payload, so the brief withholds them from a user.
func seedBriefTasks(t *testing.T, st *store.Store, actor string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		seedEvent(t, st, fmt.Sprintf("brief-task-%d", i), func(tx *sql.Tx, eventID int64) error {
			task, err := store.CreateTask(tx, st.Now(), store.TaskInput{
				ProjectID: "proj1", Title: "t", Kind: "feature", Priority: "medium", CreatedBy: actor,
			}, eventID)
			if err == nil && task.ID != fmt.Sprintf("WL-%d", i) {
				err = fmt.Errorf("task id = %s, want WL-%d", task.ID, i)
			}
			return err
		})
	}
}

// briefMember logs grace in on a fresh server and puts her on proj1's crew.
// Crew rows come after login: the actor row is minted by the callback.
func briefMember(t *testing.T) (*store.Store, http.Handler, string) {
	t.Helper()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj1")
	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user", "science-leads"},
	}
	session := webLogin(t, h, "grace")
	seedEvent(t, st, "brief-crew", func(tx *sql.Tx, eventID int64) error {
		return store.AddParticipant(tx, st.Now(), "proj1", "grace", "engineer", false, false, "", eventID)
	})
	return st, h, session
}

// briefEvent records one event and returns its id.
func briefEvent(t *testing.T, st *store.Store, typ, task string) int64 {
	t.Helper()
	id, _, err := st.RecordEvent(context.Background(), "system", "brief-"+typ+"-"+task, typ,
		fmt.Appendf(nil, `{"project":"proj1","task":%q}`, task), nil)
	if err != nil {
		t.Fatalf("record event %s: %v", typ, err)
	}
	return id
}

// TestHomeMorningBrief checks the brief a member gets (WL-REQ-1768): an
// outcome and a stopped event by name, routine events as a count only, and
// the cutoff at the newest event. Reading Home twice gives the same brief and
// never moves the boundary: only POST /api/v1/home/reviewed does that.
func TestHomeMorningBrief(t *testing.T) {
	t.Parallel()
	st, h, session := briefMember(t)
	seedBriefTasks(t, st, "grace", 5)

	briefEvent(t, st, "task.done", "WL-1")
	briefEvent(t, st, "task.stopped", "WL-2")
	briefEvent(t, st, "task.created", "WL-3")
	briefEvent(t, st, "task.created", "WL-4")
	cutoff := briefEvent(t, st, "task.created", "WL-5")

	first := pollHome(t, h, session, func(b *model.MorningBrief) bool { return b.Cutoff == cutoff })
	if len(first.Brief.Groups) != 1 || !first.Brief.CanReview || first.Brief.Truncated {
		t.Fatalf("brief = %+v, want one group, to review, whole", first.Brief)
	}
	g := first.Brief.Groups[0]
	if g.Project != "proj1" || g.Name != first.Cards[0].Name || g.NeedsYou == nil || len(g.NeedsYou) != 0 || g.Routine != 3 {
		t.Errorf("group = %+v, want proj1 with 3 routine updates and an empty needs_you", g)
	}
	wantLine := func(kinds []model.MorningBriefKind, want ...model.SentencePart) {
		t.Helper()
		if len(kinds) != 1 || len(kinds[0].Entries) != 1 || !slices.Equal(kinds[0].Entries[0].Sentence, want) {
			t.Errorf("lines = %+v, want one entry %+v", kinds, want)
		}
	}
	wantLine(g.Outcomes, model.SentencePart{Text: "Worklode marked "}, model.SentencePart{Text: "WL-1 t", URL: "/projects/proj1/feature/1"}, model.SentencePart{Text: " done"})
	wantLine(g.Stopped, model.SentencePart{Text: "Worklode stopped work on "}, model.SentencePart{Text: "WL-2 t", URL: "/projects/proj1/feature/2"})

	if second := getHomeAs(t, h, session); !reflect.DeepEqual(second.Brief, first.Brief) {
		t.Errorf("brief changed between two reads:\n%+v\n%+v", first.Brief, second.Brief)
	}
	wantCursor(t, st, "grace", 0)
}

// TestReviewedThroughNow drives the write half of the Morning Brief: the
// boundary moves to the cutoff Home displayed, and everything keyed off
// events disappears from the next read while open state (an awaiting
// approval, an assigned open task) persists, since that comes from
// ApprovalsAwaiting/OpenWorkOwnedBy, not from the event window.
func TestReviewedThroughNow(t *testing.T) {
	t.Parallel()
	st, h, session := briefMember(t)
	adminToken := seedActor(t, st, "alice", "human", "Alice", true)

	// The approval's project comes from its PR's task_id, which UpsertPR only
	// fills in when HeadRef names a task that actually exists
	// (store.TaskIDFromRef) — so it needs a real task, not just a
	// project-shaped string.
	approvalTask := createTaskViaAPI(t, h, adminToken, map[string]any{
		"project": "proj1", "title": "Awaiting review work", "priority": "medium", "kind": "feature",
	})["id"].(string)
	seedEvent(t, st, "reviewed-approval", func(tx *sql.Tx, _ int64) error {
		if _, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "acme/widgets", Number: 9, Title: "Awaiting PR", State: "open",
			HeadRef: approvalTask + "-awaiting", HeadSHA: "shareviewed",
			URL: "https://github.com/acme/widgets/pull/9", OpenedAt: st.Now(),
		}, ""); err != nil {
			return err
		}
		role := "science-leads"
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "pr",
			store.PREntityID("acme/widgets", 9), "shareviewed", "", &role, nil, nil)
		return err
	})
	assignedTask := createTaskViaAPI(t, h, adminToken, map[string]any{
		"project": "proj1", "title": "Assigned work", "priority": "medium", "kind": "feature",
	})["id"].(string)
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+assignedTask+"/assign", adminToken,
		map[string]any{"assignee": "grace"}); rr.Code != http.StatusOK {
		t.Fatalf("assign %s to grace: status = %d, body %s", assignedTask, rr.Code, rr.Body.String())
	}
	needsYou := []string{"1 approval awaiting you", "Assigned to you: " + assignedTask + " Assigned work"}

	briefEvent(t, st, "task.done", approvalTask)
	briefEvent(t, st, "task.stopped", assignedTask)
	cutoff := briefEvent(t, st, "task.created", assignedTask)

	before := pollHome(t, h, session, func(b *model.MorningBrief) bool { return b.Cutoff == cutoff })
	g := before.Brief.Groups[0]
	if !slices.Equal(itemTexts(g.NeedsYou), needsYou) || len(g.Outcomes) == 0 || len(g.Stopped) == 0 || g.Routine == 0 {
		t.Errorf("group before review = %+v, want all four tiers", g)
	}

	if rr := postReviewed(h, session, cutoffBody(cutoff), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("reviewed = %d, want 204; body %s", rr.Code, rr.Body)
	}
	wantCursor(t, st, "grace", cutoff)

	after := getHomeAs(t, h, session)
	if after.Brief == nil || len(after.Brief.Groups) != 1 {
		t.Fatalf("brief after review = %+v, want the open state alone", after.Brief)
	}
	g = after.Brief.Groups[0]
	if !slices.Equal(itemTexts(g.NeedsYou), needsYou) || len(g.Outcomes)+len(g.Stopped)+g.Routine != 0 {
		t.Errorf("group after review = %+v, want only what needs her", g)
	}
	if after.Brief.CanReview {
		t.Error("nothing new to review, but the act is still offered")
	}

	// A stale tab posting an older cutoff is a no-op, never a roll back.
	if rr := postReviewed(h, session, cutoffBody(cutoff-1), nil); rr.Code != http.StatusNoContent {
		t.Errorf("stale cutoff = %d, want 204; body %s", rr.Code, rr.Body)
	}
	wantCursor(t, st, "grace", cutoff)
}

// TestBriefCoversOnlyWhatItSays: a brief that was cut short says until when it
// reaches, and reviewing it leaves everything after that, what was recorded
// while the page was open included, for the next one.
func TestBriefCoversOnlyWhatItSays(t *testing.T) {
	t.Parallel()
	st, h, session := briefMember(t)
	seedBriefTasks(t, st, "grace", 3)
	lineOf := func(b *model.MorningBrief) []string { return kindTexts(b.Groups[0].Outcomes) }

	briefEvent(t, st, "task.done", "WL-1")
	// More than one brief reads, a minute apart
	if _, err := st.DBForTests().Exec(`
INSERT INTO events (source, external_id, type, payload, received_at)
SELECT 'system', 'bulk-' || n, 'task.updated', '{"project":"proj1","task":"WL-1"}', '2026-01-01T00:00:00Z'::timestamptz + n * interval '1 minute'
  FROM generate_series(1, 2100) n`); err != nil {
		t.Fatal(err)
	}
	briefEvent(t, st, "task.done", "WL-2")

	first := pollHome(t, h, session, func(b *model.MorningBrief) bool { return b.Truncated }).Brief
	var at time.Time
	if err := st.DBForTests().QueryRow(`SELECT received_at FROM events WHERE id = $1`, first.Cutoff).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if first.CutoffAt == nil || !first.CutoffAt.Equal(at) || at.Year() != 2026 {
		t.Fatalf("cutoff_at = %v, want the time of event %d, %v", first.CutoffAt, first.Cutoff, at)
	}
	if got := lineOf(first); len(got) != 1 || !strings.Contains(got[0], "WL-1") {
		t.Errorf("outcomes = %q, want WL-1 alone", got)
	}

	late := briefEvent(t, st, "task.done", "WL-3")
	if rr := postReviewed(h, session, cutoffBody(first.Cutoff), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("reviewed = %d, want 204; body %s", rr.Code, rr.Body)
	}
	wantCursor(t, st, "grace", first.Cutoff)
	rest := pollHome(t, h, session, func(b *model.MorningBrief) bool { return b.Cutoff == late }).Brief
	if got := lineOf(rest); rest.Truncated || len(got) != 2 || !strings.Contains(got[0], "WL-2") || !strings.Contains(got[1], "WL-3") {
		t.Errorf("next brief = %+v with outcomes %q, want WL-2 and the late WL-3", rest, got)
	}

	if rr := postReviewed(h, session, cutoffBody(late), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("reviewed = %d, want 204; body %s", rr.Code, rr.Body)
	}
	if b := getHomeAs(t, h, session).Brief; b != nil {
		t.Errorf("brief = %+v, want none once everything was reviewed", b)
	}
}

// TestReviewedThroughNowRefusals covers what the act refuses: no live session,
// a bearer token (WL-REQ-1771), a cross-origin post, a cutoff that is not a
// positive number, and one beyond the event-log horizon — the forged value
// that would mark unseen events reviewed.
func TestReviewedThroughNowRefusals(t *testing.T) {
	t.Parallel()

	t.Run("nobody signed in", func(t *testing.T) {
		t.Parallel()
		_, h, _ := newTestServer(t)
		if rr := postReviewed(h, "", cutoffBody(1), nil); rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want a refusal; body %s", rr.Code, rr.Body)
		}
	})

	st, h, session := briefMember(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	horizon, err := st.EventLogHorizonID(context.Background())
	if err != nil {
		t.Fatalf("event log horizon: %v", err)
	}
	for _, tc := range []struct {
		name, session, body string
		headers             map[string]string
		want                int
		message             string
	}{
		{name: "bearer token", body: cutoffBody(1), headers: map[string]string{"Authorization": "Bearer " + token}, want: http.StatusForbidden},
		{name: "cross-origin", session: session, body: cutoffBody(1), headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "not a number", session: session, body: `{"cutoff":"abc"}`, want: http.StatusBadRequest},
		{name: "zero", session: session, body: cutoffBody(0), want: http.StatusUnprocessableEntity, message: "cutoff must be a positive event id"},
		{name: "negative", session: session, body: cutoffBody(-4), want: http.StatusUnprocessableEntity, message: "cutoff must be a positive event id"},
		{name: "beyond horizon", session: session, body: cutoffBody(horizon + 1_000_000), want: http.StatusUnprocessableEntity, message: "cutoff is beyond what has been recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := postReviewed(h, tc.session, tc.body, tc.headers)
			if rr.Code != tc.want || !strings.Contains(rr.Body.String(), tc.message) {
				t.Errorf("status = %d, want %d %q; body %s", rr.Code, tc.want, tc.message, rr.Body)
			}
			wantCursor(t, st, "grace", 0)
			wantCursor(t, st, "alice", 0)
		})
	}
}

// TestMorningBriefJourney is the Morning Brief's acceptance demonstration: the
// brief makes the remaining human judgment obvious without showing a raw
// activity firehose. One person logs in, work is created, finished and
// stopped, and Home separates what needs her from what merely happened;
// "Reviewed through now" then clears the event window and leaves the
// standing state behind.
//
// Every fact the brief reports is put there through an HTTP route — no
// store write seeds anything. It lives in this package rather than in e2e/
// because the journey needs a session and the e2e stack runs with no login
// provider.
func TestMorningBriefJourney(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	// The one fixture no route can mint: the first admin token.
	adminToken := seedActor(t, st, "alice", "human", "Alice", true)

	rr := doReq(t, h, "POST", "/api/v1/projects", adminToken,
		map[string]any{"id": "proj1", "name": "Proj One", "key": "WL"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create project: status = %d, body %s", rr.Code, rr.Body.String())
	}

	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user"},
	}
	session := webLogin(t, h, "grace")

	// Crew comes after login: grace's actor row is minted by the callback.
	// Alice joins too — starting a task requires being on the project's crew.
	for _, actor := range []string{"grace", "alice"} {
		rr = doReq(t, h, "POST", "/api/v1/projects/proj1/participants", adminToken,
			map[string]any{"actor": actor, "role": "engineer"})
		if rr.Code != http.StatusCreated {
			t.Fatalf("add %s to the crew: status = %d, body %s", actor, rr.Code, rr.Body.String())
		}
	}

	newTask := func(title string) string {
		t.Helper()
		return createTaskViaAPI(t, h, adminToken, map[string]any{
			"project": "proj1", "title": title, "priority": "medium", "kind": "feature",
		})["id"].(string)
	}
	delivered := newTask("Ship the exporter")
	stalled := newTask("Backfill the index")
	mine := newTask("Decide the retention window")

	post := func(path string, body any) {
		t.Helper()
		if rr := doReq(t, h, "POST", path, adminToken, body); rr.Code != http.StatusOK {
			t.Fatalf("POST %s: status = %d, body %s", path, rr.Code, rr.Body.String())
		}
	}
	post("/api/v1/tasks/"+mine+"/assign", map[string]any{"assignee": "grace"})
	post("/api/v1/tasks/"+delivered+"/state", map[string]any{"state": "merged"})
	post("/api/v1/tasks/"+stalled+"/start", nil)
	post("/api/v1/tasks/"+stalled+"/stop", nil)

	// The stop is the last event recorded, so seeing it means the whole
	// window is past the commit horizon (see pollHome).
	stopped := "Alice stopped work on " + stalled + " Backfill the index"
	home := pollHome(t, h, session, func(b *model.MorningBrief) bool {
		return len(b.Groups) == 1 && slices.Contains(kindTexts(b.Groups[0].Stopped), stopped)
	})
	g := home.Brief.Groups[0]
	needsYou := []string{"Assigned to you: " + mine + " Decide the retention window"}
	if !slices.Equal(itemTexts(g.NeedsYou), needsYou) {
		t.Errorf("needs you = %v, want %v", itemTexts(g.NeedsYou), needsYou)
	}
	if want := delivered + " Ship the exporter was marked done"; !slices.Contains(kindTexts(g.Outcomes), want) {
		t.Errorf("outcomes = %v, want %q among them", kindTexts(g.Outcomes), want)
	}
	// Two people joined the crew: one line that counts them, with who inside
	i := slices.IndexFunc(g.Outcomes, func(k model.MorningBriefKind) bool { return k.Label == "2 added to the crew" })
	if i < 0 || !slices.Equal(kindTexts(g.Outcomes[i:i+1]), []string{"Alice added Grace to the crew as engineer", "Alice added Alice to the crew as engineer"}) {
		t.Errorf("outcomes = %+v, want the two who joined folded into one line", g.Outcomes)
	}
	if g.Routine == 0 {
		t.Error("creating the tasks left no routine count")
	}

	if rr := postReviewed(h, session, cutoffBody(home.Brief.Cutoff), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("reviewed = %d, want 204; body %s", rr.Code, rr.Body)
	}
	g = getHomeAs(t, h, session).Brief.Groups[0]
	// Tier 1 is open state, not an event, so it persists across the advance.
	if !slices.Equal(itemTexts(g.NeedsYou), needsYou) || len(g.Outcomes)+len(g.Stopped)+g.Routine != 0 {
		t.Errorf("group after review = %+v, want only %v", g, needsYou)
	}
}
