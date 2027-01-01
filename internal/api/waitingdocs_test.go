package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func waitingRefs(docs []model.WaitingDocument) []string {
	out := []string{}
	for _, d := range docs {
		out = append(out, d.Ref)
	}
	return out
}

// TestWaitingDocuments covers the documents Home and the project Overview
// start with (WL-REQ-1998): who each one waits on, which are over, what an
// owner who may not decide is told, and that the counts on Home agree with the
// reviews queue (WL-REQ-1765).
func TestWaitingDocuments(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	dana := seedActor(t, st, "dana", "human", "Dana", false)
	seedActor(t, st, "erin", "human", "Erin", false)
	createProject(t, st, "team")
	createProject(t, st, "solo")
	seedEvent(t, st, "waiting-solo-flow", func(tx *sql.Tx, _ int64) error {
		return store.SetProjectApprovalFlow(tx, "solo", model.ApprovalFlowSnapshot{
			Flow: model.ApprovalFlow{Name: "solo", Rev: "1", SelfReview: []string{"doc"}},
		})
	})

	now := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })
	ask := func(d *model.Doc, lane string, actor *string) {
		t.Helper()
		seedEvent(t, st, fmt.Sprintf("waiting-%d-%s", d.ID, lane), func(tx *sql.Tx, _ int64) error {
			_, err := store.InsertAwaitingApproval(tx, st.Now(), "doc", store.DocEntityID(d.ID), "1", lane, nil, actor, nil)
			return err
		})
	}
	// Each is asked about an hour after the one before it.
	add := func(project, kind string, number int, owner string, reviewer *string) *model.Doc {
		t.Helper()
		now = now.Add(time.Hour)
		body := docSpecBody
		if kind == "plan" {
			body = "# A plan\n\n## 1. Goal {#sec-1}\n\nText.\n"
		}
		d := seedDoc(t, st, store.DocInput{
			Project: project, Kind: kind, Number: number, Slug: fmt.Sprintf("%s-%d", kind, number),
			Body: body, CreatedBy: "dana", Owner: owner,
		})
		ask(d, "", reviewer)
		return d
	}
	over := func(d *model.Doc, set string) {
		t.Helper()
		seedEvent(t, st, fmt.Sprintf("over-%d", d.ID), func(tx *sql.Tx, _ int64) error {
			_, err := tx.Exec(`UPDATE docs SET `+set+` WHERE id = $1`, d.ID)
			return err
		})
	}
	erin := "erin"
	plan := add("team", "plan", 1, "dana", nil)
	if rr := doReq(t, h, "POST", docPath(plan.ID, "/submit"), dana, nil); rr.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", rr.Code, rr.Body)
	}
	add("team", "spec", 2, "dana", nil)        // dana may not decide it: no self-review here
	add("team", "spec", 3, "dana", &erin)      // waits on its reviewer
	moved := add("team", "spec", 4, erin, nil) // dana wrote it, erin owns it
	solo := add("solo", "spec", 5, "dana", nil)
	ask(solo, "second", nil) // two approvals, one document
	over(add("team", "spec", 6, "dana", nil), `deleted_at = now()`)
	for i, status := range []string{"withdrawn", "superseded", "executed"} {
		over(add("team", "plan", 7+i, "dana", nil), `status = '`+status+`'`)
	}
	pr := seedAwaitingPRApproval(t, st, "acme/wait#1", "A pull request")
	seedEvent(t, st, "waiting-pr", func(tx *sql.Tx, _ int64) error { return store.SetRequiredActor(tx, pr.ID, "dana") })

	login := func(who string) string {
		return sessionFor(t, h, iss, map[string]any{"preferred_username": strings.ToLower(who), "name": who, "groups": []string{"user"}})
	}
	overview := func(session, project string) []model.WaitingDocument {
		t.Helper()
		rr := sessionAPI(t, h, session, "GET", "/api/v1/projects/"+project+"/cockpit", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("cockpit of %s = %d %s", project, rr.Code, rr.Body)
		}
		var got model.CockpitProjection
		decodeInto(t, rr, &got)
		return got.WaitingDocuments
	}

	danas := login("Dana")
	home := getHomeAs(t, h, danas)
	if got, want := waitingRefs(home.WaitingDocuments), []string{"TEAM-PLAN-1", "TEAM-SPEC-2", "SOLO-SPEC-5"}; !slices.Equal(got, want) {
		t.Fatalf("Dana's Home lists %v, want %v", got, want)
	}
	needs := map[string]bool{"TEAM-SPEC-2": true}
	for _, d := range home.WaitingDocuments {
		if d.NeedsReviewer != needs[d.Ref] {
			t.Errorf("%s needs a reviewer = %v, want %v", d.Ref, d.NeedsReviewer, needs[d.Ref])
		}
	}
	got := home.WaitingDocuments[0]
	if got.Title != "A plan" || got.Kind != "plan" || got.URL != "/projects/team/plan/1#review" || got.Project != "team" ||
		got.ProjectName != "team" || got.SubmittedBy == nil || *got.SubmittedBy != (model.ActorSummary{ID: "dana", Name: "Dana"}) {
		t.Errorf("the submitted plan = %+v", got)
	}
	if got := home.WaitingDocuments[1]; got.SubmittedBy != nil || got.SubmittedAt.IsZero() {
		t.Errorf("a document with no submission on record = %+v, want no name and the time it was asked for", got)
	}
	if got, want := waitingRefs(overview(danas, "team")), []string{"TEAM-PLAN-1", "TEAM-SPEC-2"}; !slices.Equal(got, want) {
		t.Errorf("Dana's Overview of team lists %v, want %v", got, want)
	}

	// The cards count what waits on her, and the brief only what the list above
	// it does not show.
	signals := map[string]string{}
	for _, c := range home.Cards {
		signals[c.Project] = c.Signal
	}
	if signals["team"] != "2 approvals awaiting you" || signals["solo"] != "2 approvals awaiting you" {
		t.Errorf("cards say %v, want 2 approvals on team and on solo", signals)
	}
	if home.Brief == nil {
		t.Fatal("no brief, want the pull request in it")
	}
	var needsYou []string
	for _, g := range home.Brief.Groups {
		for _, item := range itemTexts(g.NeedsYou) {
			needsYou = append(needsYou, g.Project+": "+item)
		}
	}
	if len(needsYou) != 1 || !strings.HasSuffix(needsYou[0], ": 1 approval awaiting you") || strings.HasPrefix(needsYou[0], "team") || strings.HasPrefix(needsYou[0], "solo") {
		t.Errorf("the brief says needs you = %v, want the pull request alone", needsYou)
	}

	erins := login("Erin")
	if got, want := waitingRefs(getHomeAs(t, h, erins).WaitingDocuments), []string{"TEAM-SPEC-3", "TEAM-SPEC-4"}; !slices.Equal(got, want) {
		t.Errorf("Erin's Home lists %v, want the one she reviews and %s, which she owns", got, moved.Slug)
	}
	if got := overview(erins, "solo"); len(got) != 0 {
		t.Errorf("Erin's Overview of solo lists %v, want nothing", waitingRefs(got))
	}
	if got := getHomeAs(t, h, login("Frank")).WaitingDocuments; len(got) != 0 {
		t.Errorf("Frank's Home lists %v, want nothing", waitingRefs(got))
	}

	// Nobody can decide on a document of a closed project any more.
	if _, err := st.DBForTests().Exec(`UPDATE projects SET closed_at = now(), closed_by = 'dana' WHERE id = 'team'`); err != nil {
		t.Fatal(err)
	}
	if got, want := waitingRefs(getHomeAs(t, h, danas).WaitingDocuments), []string{"SOLO-SPEC-5"}; !slices.Equal(got, want) {
		t.Errorf("once team is closed Dana's Home lists %v, want %v", got, want)
	}
	if got := overview(danas, "team"); len(got) != 0 {
		t.Errorf("the Overview of a closed project lists %v, want nothing", waitingRefs(got))
	}
}
