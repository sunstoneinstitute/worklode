package api_test

import (
	"net/http"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestProjectProgressByUserStory: ?by=userstory answers with a row per accepted
// user story in place of the specs (WL-REQ-1844), with the pages and the acts
// the rows link to and offer, and any other value is refused.
func TestProjectProgressByUserStory(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	spec := seedProgressProject(t, h, token, "proj")
	refs := map[int]string{}
	row, _ := specIn(t, progressOf(t, h, "proj", ""), "WL-SPEC-66")
	for i, sec := range row.Sections {
		refs[i] = sec.Rule
	}
	add := doReq(t, h, "POST", "/api/v1/rules", token, map[string]any{
		"project": "proj", "heading": "See how far we are", "body": "As a reader I want to.", "kind": "userstory",
	})
	if add.Code != http.StatusCreated {
		t.Fatalf("add the user story = %d, body %s", add.Code, add.Body)
	}
	var story model.Rule
	decodeInto(t, add, &story)
	for _, step := range []struct {
		path string
		body any
	}{
		{"/api/v1/rules/" + refs[0] + "/edges", model.RuleEdgeInput{Type: "refines", To: story.Ref}},
		{"/api/v1/rules/" + story.Ref + "/accept", map[string]any{}},
		{docPath(spec.ID, "/accept"), nil},
	} {
		if rr := doReq(t, h, "POST", step.path, token, step.body); rr.Code/100 != 2 {
			t.Fatalf("POST %s = %d, body %s", step.path, rr.Code, rr.Body)
		}
	}

	read := func(by string) model.ProjectProgress {
		t.Helper()
		rr := withSession(t, h, "GET", "/api/v1/projects/proj/progress?by="+by, "", "")
		if rr.Code != http.StatusOK {
			t.Fatalf("GET progress by %s = %d, body %s", by, rr.Code, rr.Body)
		}
		var p model.ProjectProgress
		decodeInto(t, rr, &p)
		return p
	}
	p := read("userstory")
	rows := map[string]model.ProgressUserStory{}
	for _, g := range p.Groups {
		if len(g.Specs) != 0 {
			t.Errorf("group %s lists specs", g.Key)
		}
		for _, us := range g.UserStories {
			rows[us.Ref] = us
		}
	}
	if len(rows) != 2 || p.Counts != (model.ProgressCounts{Active: 1}) {
		t.Fatalf("rows = %+v, counts = %+v; want the user story and the rest", rows, p.Counts)
	}
	got := rows[story.Ref]
	if got.URL != "/projects/proj/rule/4" || got.Title != "See how far we are" || got.Group != "active" {
		t.Errorf("user story = %+v", got)
	}
	if len(got.Sections) != 1 || got.Sections[0].Rule != refs[0] || got.Sections[0].URL != "/projects/proj/rule/1" || got.Sections[0].State != "not_started" {
		t.Errorf("its requirements = %+v", got.Sections)
	}
	if len(got.Plans) != 1 || got.Plans[0].URL != "/projects/proj/plan/1" || len(got.Plans[0].Acts) == 0 {
		t.Errorf("its plans = %+v; want one with its page and acts", got.Plans)
	}
	if rest := rows[""]; len(rest.Sections) != 2 || rest.URL != "" || rest.Group != "no_user_story" {
		t.Errorf("the rest = %+v", rest)
	}

	if p := read("spec"); len(p.Groups) == 0 || p.Groups[0].UserStories != nil {
		t.Errorf("by spec = %+v; want no user stories", p.Groups)
	}
	if rr := withSession(t, h, "GET", "/api/v1/projects/proj/progress?by=kind", "", ""); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET progress by kind = %d, body %s; want 422", rr.Code, rr.Body)
	}
}
