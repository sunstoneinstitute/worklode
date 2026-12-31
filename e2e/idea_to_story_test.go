//go:build e2e

// idea_to_story_test.go walks an idea all the way to a published story
// (WL-REQ-1609, WL-REQ-1610, WL-REQ-1602, WL-REQ-1607, WL-REQ-1608,
// WL-REQ-124, WL-REQ-1605) over public surfaces only. Every person signs in
// through the login provider and does their own part, so each step is also a
// test that the right person can take it.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	lodecmd "github.com/sunstoneinstitute/worklode/internal/cmd"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// The five deliverables of the story flow, and the reviewers of each.
const (
	dataset     = "Dataset / data product"
	analysis    = "Reproducible analysis"
	methodology = "Methodology"
	report      = "Scientific report"
	storyPiece  = "Story + social"
)

// signOff is one person's part in approving a deliverable.
type signOff struct{ lane, who string }

var storyReviewers = map[string][]signOff{
	analysis:    {{"analysis/peer", "rana"}},
	methodology: {{"methodology/science-lead", "sofia"}, {"methodology/domain-expert", "ingrid"}},
	report:      {{"report/buddy", "berta"}, {"report/expert", "ingrid"}, {"report/journalist", "jonas"}},
	storyPiece: {{"story/editor", "emil"}, {"story/expert", "ingrid"}, {"story/data-scientist", "david"},
		{"story/publisher", "paula"}},
}

// storyPeople is one person per role, with the login group that gives it.
// Wanda writes the pitch and the story, lena adopts the idea and leads the
// project, otto has no part in it.
var storyPeople = map[string]string{
	"wanda": "", "lena": "", "otto": "",
	"emil": "editors", "sofia": "science-leads", "david": "data-scientists", "rana": "analysis-reviewers",
	"ingrid": "domain-experts", "berta": "report-buddies", "jonas": "journalists", "paula": "publishers",
}

// storyTest is a server with an intake project and everybody signed in.
type storyTest struct {
	*testing.T
	srv    *httptest.Server
	iss    *oidctest.Issuer
	people map[string]map[string]string // the headers each person sends
}

// newStoryTest signs everybody in with login: bySession or byToken.
func newStoryTest(t *testing.T, login func(*storyTest, string, ...string) map[string]string) *storyTest {
	t.Helper()
	st := store.OpenTestStore(t)
	s := &storyTest{T: t, iss: oidctest.NewIssuer(t)}
	serve := func(intake string) *httptest.Server {
		h, _, err := api.NewServer(st, api.Config{
			BootstrapToken: bootstrapToken, SessionSecret: "e2e-session-secret",
			OIDCIssuer: s.iss.URL(), OIDCClientID: s.iss.ClientID, PublicURL: "http://localhost:8080",
			CIWebhookSecret: ciSecret, CMSWebhookSecret: cmsSecret,
			IntakeProject: intake,
		})
		if err != nil {
			t.Fatalf("new server: %v", err)
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv
	}
	// The intake project has to exist before a server can use it.
	admin := cli.NewClient(cli.Config{ServerURL: serve("").URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(context.Background(),
		model.CreateProjectInput{ID: "intake", Name: "Idea intake", Key: "IDEA"}); err != nil {
		t.Fatalf("create the intake project: %v", err)
	}
	s.srv = serve("intake")
	s.people = map[string]map[string]string{"admin": bearer(bootstrapToken)}
	for who, group := range storyPeople {
		s.people[who] = login(s, who, strings.Fields(group)...)
	}
	return s
}

// ciSecret signs /hooks/ci deliveries.
const ciSecret = "e2e-ci-secret"

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"}
}

// bySession logs who in at the browser and sends what the web app sends.
func bySession(s *storyTest, who string, groups ...string) map[string]string {
	return map[string]string{
		"Cookie":           "wl_session=" + webSession(s.T, s.srv.URL, s.iss, who, groups...),
		"Sec-Fetch-Site":   "same-origin",
		"X-Requested-With": "lode-web",
		"Content-Type":     "application/json",
	}
}

// byToken logs who in the way `lode login` does: an ID token for a wl_ one.
func byToken(s *storyTest, who string, groups ...string) map[string]string {
	s.Helper()
	idToken := s.iss.SignToken(s.T, map[string]any{
		"preferred_username": who, "name": who, "aud": s.iss.ClientID, "groups": append([]string{"user"}, groups...),
	})
	var out struct {
		Token string `json:"token"`
	}
	if code := postJSON(s.T, s.srv.URL+"/auth/oidc/token", "", model.OIDCTokenInput{IDToken: idToken}, &out); code != http.StatusCreated {
		s.Fatalf("log in %s with a token = %d", who, code)
	}
	return bearer(out.Token)
}

func (s *storyTest) do(who, method, path string, body any) (int, string) {
	s.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(mustJSON(s.T, body))
	}
	req, err := http.NewRequest(method, s.srv.URL+"/api/v1"+path, rd)
	if err != nil {
		s.Fatalf("build %s %s: %v", method, path, err)
	}
	if s.people[who] == nil {
		s.Fatalf("nobody called %s signed in", who)
	}
	for k, v := range s.people[who] {
		req.Header.Set(k, v)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		s.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// ok sends a request that has to succeed; out, unless nil, takes the answer.
func (s *storyTest) ok(who, method, path string, body, out any) {
	s.Helper()
	code, answer := s.do(who, method, path, body)
	if code/100 != 2 {
		s.Fatalf("%s: %s %s = %d %s", who, method, path, code, answer)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(answer), out); err != nil {
			s.Fatalf("%s %s: %v in %s", method, path, err, answer)
		}
	}
}

// refused sends a request that has to fail with code, telling the person says.
func (s *storyTest) refused(code int, says, who, method, path string, body any) {
	s.Helper()
	got, answer := s.do(who, method, path, body)
	if got != code || !strings.Contains(answer, says) {
		s.Errorf("%s: %s %s = %d %s; want %d %q", who, method, path, got, answer, code, says)
	}
}

// --- from idea to project ---

// pitch has wanda write an idea and share it.
func (s *storyTest) pitch(title string) model.Idea {
	s.Helper()
	var i model.Idea
	s.ok("wanda", "POST", "/ideas", model.CreateIdeaInput{Title: model.Markdown(title), Body: "Who measures it?",
		Type: "story-pitch", StoryType: "data-story"}, &i)
	s.ok("wanda", "POST", "/ideas/"+i.ID+"/share", nil, &i)
	return i
}

func (s *storyTest) candidate(i model.Idea) model.IntakeCandidate {
	s.Helper()
	var c model.IntakeCandidate
	s.ok("otto", "GET", "/intake/"+i.Task, nil, &c)
	return c
}

// at checks where an idea stands.
func (s *storyTest) at(i model.Idea, phase, step string, round int) model.IntakeCandidate {
	s.Helper()
	c := s.candidate(i)
	if c.Phase != phase || c.Step != step || c.Round != round {
		s.Fatalf("%q stands at %s/%s in round %d, want %s/%s in round %d", i.Title, c.Phase, c.Step, c.Round, phase, step, round)
	}
	return c
}

var (
	litmus      = map[string]any{"date": "2026-10-01", "summary": "Many people live there, and the readings are open."}
	preResearch = map[string]any{"date": "2026-10-05", "findings": []string{"Ten years of hourly readings exist."}}
	yes         = model.Gate1Input{Value: "yes"}
)

// toGate2 has lena take an idea to an open Gate 2. Starting Selection on a
// person's pitch adopts it.
func (s *storyTest) toGate2(i model.Idea) {
	s.Helper()
	s.ok("lena", "POST", "/intake/"+i.Task+"/selection", nil, nil)
	s.round(i)
}

// round is what every pass through Selection needs before Gate 2.
func (s *storyTest) round(i model.Idea) {
	s.Helper()
	s.ok("lena", "POST", "/ideas/"+i.ID+"/litmus-tests", litmus, nil)
	s.ok("lena", "POST", "/intake/"+i.Task+"/gate1", yes, nil)
	s.ok("lena", "PUT", "/ideas/"+i.ID+"/pre-research", preResearch, nil)
}

func accept(key string) model.Gate2Input {
	return model.Gate2Input{Picked: "accept", Proposal: &model.LaunchProposal{
		Key: key, Name: "Harbour floods", Lead: "lena", ReviewDue: "2027-02-01", PublicationDue: "2027-03-01",
		Crew: []model.ProposedMember{{Actor: "wanda", Role: "reporter"}, {Actor: "david", Role: "data-scientist"},
			{Actor: "emil", Role: "editor"}, {Actor: "sofia", Role: "science-lead"}},
	}}
}

// editorial is the sign-off of lane on the dossier as it is now.
func (s *storyTest) editorial(i model.Idea, lane string) model.Approval {
	s.Helper()
	c := s.candidate(i)
	for _, a := range c.Approvals {
		if a.Lane == lane && a.SubjectRevision == c.Revision {
			return a
		}
	}
	s.Fatalf("%q asks for no %s sign-off at %s: %+v", i.Title, lane, c.Revision, c.Approvals)
	return model.Approval{}
}

func (s *storyTest) decide(who string, a model.Approval, verdict, note string) model.DecideApprovalResponse {
	s.Helper()
	var out model.DecideApprovalResponse
	s.ok(who, "POST", decidePath(a), model.DecideApprovalInput{Verdict: verdict, Note: note, Revision: a.SubjectRevision}, &out)
	return out
}

func decidePath(a model.Approval) string { return fmt.Sprintf("/approvals/%d/decide", a.ID) }

func approve(a model.Approval) model.DecideApprovalInput {
	return model.DecideApprovalInput{Verdict: "approve", Revision: a.SubjectRevision}
}

// promote has the Editor and the Science Lead approve, and returns the project.
func (s *storyTest) promote(i model.Idea) string {
	s.Helper()
	if out := s.decide("emil", s.editorial(i, "editorial/editor"), "approve", ""); out.PromotedTo != "" {
		s.Fatalf("one approval created project %s", out.PromotedTo)
	}
	out := s.decide("sofia", s.editorial(i, "editorial/science-lead"), "approve", "")
	if out.PromotedTo == "" {
		s.Fatal("two approvals created no project")
	}
	return out.PromotedTo
}

// launched is a project that came from an idea, before Research.
func (s *storyTest) launched(key string) string {
	s.Helper()
	i := s.pitch("Which harbours flood more often?")
	s.toGate2(i)
	s.ok("lena", "POST", "/intake/"+i.Task+"/gate2", accept(key), nil)
	return s.promote(i)
}

// --- from project to published story ---

func (s *storyTest) stage(project string) model.ProjectStage {
	s.Helper()
	var st model.ProjectStage
	s.ok("otto", "GET", "/projects/"+project+"/stage", nil, &st)
	return st
}

func (s *storyTest) enter(who, project, stage, notes string) model.ProjectStage {
	s.Helper()
	var st model.ProjectStage
	s.ok(who, "POST", "/projects/"+project+"/stage", model.EnterStageInput{Stage: stage, Notes: notes}, &st)
	if st.Stage != stage {
		s.Fatalf("entered %s, the answer says %q", stage, st.Stage)
	}
	return st
}

// gate is the publish gate of the newest version of a deliverable.
func (s *storyTest) gate(project, name string) model.PublishGate {
	s.Helper()
	for _, d := range s.stage(project).Deliverables {
		if d.Name == name {
			var g model.PublishGate
			s.ok("paula", "GET", "/deliverables/"+d.Deliverable+"/publish-gate", nil, &g)
			return g
		}
	}
	s.Fatalf("%s has no %s", project, name)
	return model.PublishGate{}
}

// path is a deliverable's address in the API.
func (s *storyTest) path(project, name, rest string) string {
	s.Helper()
	return "/deliverables/" + s.gate(project, name).Deliverable + rest
}

// commitHash is a full commit hash made of one hex digit.
func commitHash(digit string) string { return strings.Repeat(digit, 40) }

// aVersion is a version by its name, at an address of its own.
func aVersion(ref string) model.SubmitVersionInput {
	return model.SubmitVersionInput{Ref: ref, URL: "https://example.org/" + url.PathEscape(ref)}
}

// submitter is who puts a deliverable up for sign-off.
func submitter(name string) string {
	if name == storyPiece {
		return "wanda"
	}
	return "david"
}

func (s *storyTest) submit(project, name, ref string) model.DeliverableVersion {
	s.Helper()
	var v model.DeliverableVersion
	s.ok(submitter(name), "POST", s.path(project, name, "/versions"), aVersion(ref), &v)
	return v
}

// lane is the sign-off of one lane on the newest version.
func (s *storyTest) lane(project, name, lane string) model.Approval {
	s.Helper()
	g := s.gate(project, name)
	i := slices.IndexFunc(g.SignOffs, func(a model.Approval) bool { return a.Lane == lane })
	if i < 0 {
		s.Fatalf("%s %s asks for no %s sign-off: %+v", name, g.Version, lane, g.SignOffs)
	}
	return g.SignOffs[i]
}

// signedOff has every reviewer approve the newest version, one after another.
// The version may be published after the last one and not before.
func (s *storyTest) signedOff(project, name string) {
	s.Helper()
	for _, r := range storyReviewers[name] {
		s.unpublishable(project, name, "("+r.lane+")")
		s.decide(r.who, s.lane(project, name, r.lane), "approve", "")
	}
	if g := s.gate(project, name); !g.Allowed || len(g.Reasons) != 0 {
		s.Fatalf("%s %s is signed off and may not be published: %v", name, g.Version, g.Reasons)
	}
}

// unpublishable checks that the gate says no and why, and that a person who
// reports the deliverable as published hears the same.
func (s *storyTest) unpublishable(project, name, why string) {
	s.Helper()
	g := s.gate(project, name)
	if g.Allowed || !strings.Contains(strings.Join(g.Reasons, " "), why) {
		s.Errorf("publish gate of %s %s = %v %q, want no because of %q", name, g.Version, g.Allowed, g.Reasons, why)
	}
	for _, state := range []string{"published", "updated"} {
		s.refused(http.StatusConflict, why, "wanda", "POST", "/deliverables/"+g.Deliverable+"/report", model.ReportDeliverableInput{State: state})
	}
}

// publish reports a deliverable as live and checks that it counts.
func (s *storyTest) publish(project string, names ...string) {
	s.Helper()
	for _, name := range names {
		s.ok("wanda", "POST", s.path(project, name, "/report"), model.ReportDeliverableInput{State: "published"}, nil)
		if g := s.gate(project, name); !g.Published {
			s.Fatalf("%s %s is live and does not count as published: %v", name, g.Version, g.Reasons)
		}
	}
}

// researched takes a launched project through Research into Report, led by
// lena.
func (s *storyTest) researched(project string) {
	s.Helper()
	s.enter("lena", project, "research", "")
	s.submit(project, dataset, "2026-10")
	s.submit(project, analysis, commitHash("a"))
	s.refused(http.StatusUnprocessableEntity, "starting with https://", "david", "POST", s.path(project, methodology, "/versions"), model.SubmitVersionInput{Ref: "draft 1"})
	s.refused(http.StatusConflict, "finish that first", "david", "POST", s.path(project, methodology, "/versions"), aVersion("draft 1"))
	s.signedOff(project, analysis)
	s.submit(project, methodology, "draft 1")
	s.signedOff(project, methodology)
	s.enter("lena", project, "report", "")
}

// TestIdeaToStory is the whole path without a detour, once with everybody at
// the browser and once with everybody's `lode login` token.
func TestIdeaToStory(t *testing.T) {
	t.Run("browser sessions", func(t *testing.T) { newStoryTest(t, bySession).walk() })
	t.Run("tokens", func(t *testing.T) { newStoryTest(t, byToken).walk() })
}

func (s *storyTest) walk() {
	// Discovery. A pitch is its author's until it is shared.
	var i model.Idea
	s.ok("wanda", "POST", "/ideas", model.CreateIdeaInput{Title: "Which harbours flood more often?", Body: "Ask the gauges.",
		Type: "story-pitch", StoryType: "data-story"}, &i)
	idea := "/ideas/" + i.ID
	s.refused(http.StatusNotFound, "", "lena", "GET", idea, nil)
	s.refused(http.StatusNotFound, "", "lena", "POST", idea+"/share", nil)
	s.ok("wanda", "POST", idea+"/share", nil, &i)
	s.at(i, model.IntakeIdea, model.StepAdopt, 1)

	// An AI may pitch too. Its idea waits until a person says they take it on.
	s.ok("admin", "POST", "/actors", model.CreateActorInput{ID: "scout", Kind: "agent", DisplayName: "Scout"}, nil)
	var login struct {
		Token string `json:"token"`
	}
	s.ok("admin", "POST", "/actors/scout/tokens", model.CreateTokenInput{Description: "e2e"}, &login)
	s.people["scout"] = bearer(login.Token)
	var ai model.Idea
	s.ok("scout", "POST", "/ideas", model.CreateIdeaInput{Title: "Which harbours silt up?", Body: "Compare the charts.",
		Type: "story-pitch", StoryType: "data-story"}, &ai)
	s.ok("scout", "POST", "/ideas/"+ai.ID+"/share", nil, &ai)
	for _, who := range []string{"scout", "lena"} {
		s.refused(http.StatusConflict, "Nobody has adopted this idea yet", who, "POST", "/intake/"+ai.Task+"/selection", nil)
	}
	s.at(ai, model.IntakeIdea, model.StepAdopt, 1)
	s.ok("lena", "POST", "/tasks/"+ai.Task+"/assign", nil, nil)
	s.ok("lena", "POST", "/intake/"+ai.Task+"/selection", nil, nil)
	s.at(ai, model.IntakeSelection, model.StepLitmus, 1)

	// Selection. One person adopts the idea, and no step can be skipped.
	intake := "/intake/" + i.Task
	s.ok("lena", "POST", "/tasks/"+i.Task+"/assign", nil, nil)
	s.at(i, model.IntakeSelection, model.StepStartSelection, 1)
	s.refused(http.StatusForbidden, "lena", "otto", "POST", intake+"/selection", nil)
	s.ok("lena", "POST", intake+"/selection", nil, nil)
	s.at(i, model.IntakeSelection, model.StepLitmus, 1)
	s.refused(http.StatusConflict, "litmus test", "lena", "POST", intake+"/gate1", yes)
	s.ok("lena", "POST", idea+"/litmus-tests", litmus, nil)
	s.at(i, model.IntakeSelection, model.StepGate1, 1)
	s.refused(http.StatusConflict, "Gate 1", "lena", "PUT", idea+"/pre-research", preResearch)
	s.refused(http.StatusForbidden, "lena", "wanda", "POST", intake+"/gate1", yes)
	s.ok("lena", "POST", intake+"/gate1", yes, nil)
	s.at(i, model.IntakeSelection, model.StepPreResearch, 1)
	s.refused(http.StatusConflict, "pre-research", "lena", "POST", intake+"/gate2", accept("HARB"))
	s.ok("lena", "PUT", idea+"/pre-research", preResearch, nil)
	s.at(i, model.IntakeSelection, model.StepGate2, 1)
	s.ok("lena", "POST", intake+"/gate2", accept("HARB"), nil)

	// Editorial Evaluation. Two people with the two roles, neither of them
	// the author or the adopter.
	s.at(i, model.IntakeEditorial, model.StepSignOff, 1)
	editor, science := s.editorial(i, "editorial/editor"), s.editorial(i, "editorial/science-lead")
	for _, who := range []string{"wanda", "lena", "sofia", "otto", "admin"} {
		s.refused(http.StatusForbidden, "", who, "POST", decidePath(editor), approve(editor))
	}
	s.refused(http.StatusForbidden, "role", "emil", "POST", decidePath(science), approve(science))
	s.refused(http.StatusUnprocessableEntity, "which version", "emil", "POST", decidePath(editor), model.DecideApprovalInput{Verdict: "approve"})
	project := s.promote(i)

	// The project, as the idea proposed it.
	s.checkLaunch(i, project)
	s.planIsTheCrews(project)
	s.refused(http.StatusConflict, "cannot change any more", "wanda", "PATCH", idea, map[string]string{"title": "Another question"})

	// Research. Nothing is put up for sign-off before the lead starts it.
	stage := "/projects/" + project + "/stage"
	s.refused(http.StatusConflict, "project lead starts it", "david", "POST", s.path(project, dataset, "/versions"), aVersion("2026-10"))
	s.refused(http.StatusForbidden, "only the project lead", "wanda", "POST", stage, model.EnterStageInput{Stage: "research"})
	s.refused(http.StatusConflict, "next stage is Research", "lena", "POST", stage, model.EnterStageInput{Stage: "story", Notes: "in a hurry"})
	s.enter("lena", project, "research", "")
	s.refused(http.StatusForbidden, "Crew", "otto", "POST", s.path(project, dataset, "/versions"), aVersion("2026-10"))
	s.refused(http.StatusConflict, "submit that first", "david", "POST", s.path(project, analysis, "/versions"), aVersion(commitHash("a")))
	s.unpublishable(project, dataset, "No version has been submitted yet")
	s.submit(project, dataset, "2026-10")
	if g := s.gate(project, dataset); !g.Allowed || len(g.SignOffs) != 0 {
		s.Fatalf("the dataset asks for no sign-off and its gate says %+v", g)
	}
	s.refused(http.StatusUnprocessableEntity, "full commit hash", "david", "POST", s.path(project, analysis, "/versions"), aVersion("main"))
	if v := s.submit(project, analysis, commitHash("a")); v.Revision != "v1" || len(v.BuiltOn) != 1 ||
		v.BuiltOn[0].Name != dataset || v.BuiltOn[0].Revision != "v1" {
		s.Fatalf("first analysis = %+v, want v1 built on v1 of the dataset", v)
	}
	s.refused(http.StatusConflict, "already the current version", "david", "POST", s.path(project, analysis, "/versions"), aVersion(commitHash("a")))
	peer := s.lane(project, analysis, "analysis/peer")
	for _, who := range []string{"david", "ingrid", "lena"} {
		s.refused(http.StatusForbidden, "", who, "POST", decidePath(peer), approve(peer))
	}
	s.refused(http.StatusUnprocessableEntity, "starting with https://", "david", "POST", s.path(project, methodology, "/versions"), model.SubmitVersionInput{Ref: "draft 1"})
	s.refused(http.StatusConflict, "finish that first", "david", "POST", s.path(project, methodology, "/versions"), aVersion("draft 1"))
	s.signedOff(project, analysis)
	s.submit(project, methodology, "draft 1")
	if st := s.stage(project); !st.NeedsReason || !slices.Contains(st.Unfinished, methodology+" is not finished") {
		s.Errorf("Research with an unsigned methodology = %+v, want it to need a reason", st.Unfinished)
	}
	s.refused(http.StatusUnprocessableEntity, methodology+" is not finished", "lena", "POST", stage, model.EnterStageInput{Stage: "report"})
	s.signedOff(project, methodology)

	// Report.
	s.enter("lena", project, "report", "")
	s.refused(http.StatusConflict, "takes versions once", "wanda", "POST", s.path(project, storyPiece, "/versions"), aVersion("draft 1"))
	s.submit(project, report, "final")
	s.signedOff(project, report)

	// Story. The four who sign it off, and nobody publishes before the last.
	s.enter("lena", project, "story", "")
	s.publish(project, dataset, analysis, methodology, report)
	s.submit(project, storyPiece, "draft 3")
	s.refused(http.StatusConflict, "Still missing: "+storyPiece, "lena", "POST", stage, model.EnterStageInput{Stage: "distribution", Notes: "in a hurry"})
	s.signedOff(project, storyPiece)
	s.refused(http.StatusConflict, "Still missing: "+storyPiece, "lena", "POST", stage, model.EnterStageInput{Stage: "distribution"})
	s.publish(project, storyPiece)

	// External Distribution, and the end.
	s.refused(http.StatusConflict, "External Distribution", "lena", "POST", "/projects/"+project+"/close", model.CloseProjectInput{})
	if st := s.enter("lena", project, "distribution", ""); !st.Published || st.CloseBlocked != "" || !st.RecommendClosure {
		s.Fatalf("published project in distribution = %+v", st)
	}
	s.closes("lena", project)
}

// checkLaunch checks everything the second approval has to create.
func (s *storyTest) checkLaunch(i model.Idea, project string) {
	s.Helper()
	var p model.Project
	s.ok("otto", "GET", "/projects/"+project, nil, &p)
	if p.Key != "HARB" || p.Name != "Harbour floods" || p.Horizon != "bounded" || p.Labels["kind"] != "sunstone-story" ||
		p.ApprovalFlowName != "story" {
		s.Errorf("project = %+v", p)
	}
	if c := s.at(i, model.IntakePromoted, model.StepDone, 1); c.PromotedTo != project || !c.Task.Closed {
		s.Errorf("the idea after both approvals = %+v, want it to name %s and its task closed", c, project)
	}

	var ms model.MilestoneListResponse
	s.ok("otto", "GET", "/projects/"+project+"/milestones", nil, &ms)
	var plan []string
	for _, m := range ms.Milestones {
		plan = append(plan, fmt.Sprintf("%s %s %d", m.Title, m.DueOn, m.Progress.DeliverablesTotal))
	}
	if want := []string{"Internal review 2027-02-01 4", "Publication 2027-03-01 1"}; !slices.Equal(plan, want) {
		s.Errorf("milestones = %q, want %q", plan, want)
	}

	st := s.stage(project)
	var names []string
	for _, d := range st.Deliverables {
		names = append(names, d.Name)
	}
	if want := []string{dataset, analysis, methodology, report, storyPiece}; !slices.Equal(names, want) {
		s.Errorf("deliverables = %q, want %q", names, want)
	}
	if st.Stage != "" || st.Next != "research" || st.Lead != "lena" || st.SeededBy != i.Task {
		s.Errorf("a new project stands at %+v, want an approved launch led by lena", st)
	}

	var crew model.ParticipantListResponse
	s.ok("otto", "GET", "/projects/"+project+"/participants", nil, &crew)
	var members []string
	for _, m := range crew.Participants {
		members = append(members, fmt.Sprintf("%s %s %t", m.Actor, strings.Join(m.Roles, "+"), m.Lead))
	}
	slices.Sort(members)
	if want := []string{"david data-scientist false", "emil editor false", "lena member true", "sofia science-lead false",
		"wanda reporter false"}; !slices.Equal(members, want) {
		s.Errorf("Crew = %q, want %q", members, want)
	}

	var asked, wanted []string
	for _, a := range s.approvals(project) {
		if a.EntityKind != "deliverable" || a.State != "awaiting" || a.SubjectRevision != "" {
			s.Errorf("a new project asks %+v, want only sign-offs that wait for a first version", a)
		}
		asked = append(asked, a.Title+" "+a.Lane)
	}
	for name, lanes := range storyReviewers {
		for _, l := range lanes {
			wanted = append(wanted, name+" "+l.lane)
		}
	}
	slices.Sort(asked)
	slices.Sort(wanted)
	if len(wanted) != 10 || !slices.Equal(asked, wanted) {
		s.Errorf("sign-offs = %q, want the ten %q", asked, wanted)
	}
}

// planIsTheCrews: somebody outside the Crew cannot change what the project
// delivers, the Crew and an administrator can, and nobody takes away what came
// with the sign-offs.
func (s *storyTest) planIsTheCrews(project string) {
	s.Helper()
	const outsider, kept = "only somebody on this project's Crew can change what it delivers", "nobody can delete, rename or move it"
	path, piece := "/projects/"+project, s.path(project, storyPiece, "")
	pieceID := strings.TrimPrefix(piece, "/deliverables/")
	var plan model.MilestoneListResponse
	s.ok("otto", "GET", path+"/milestones", nil, &plan)
	first := plan.Milestones[0].ID
	detach := map[string]string{"milestone": ""}
	add, declare := model.CreateMilestoneInput{Title: "Fieldwork"}, model.CreateDeliverableInput{Name: "Map of the gauges"}

	for _, who := range []string{"lena", "admin"} {
		s.refused(http.StatusConflict, kept, who, "PATCH", piece, detach)
		s.refused(http.StatusConflict, kept, who, "DELETE", "/milestones/"+first+"?cascade=true", nil)
		s.refused(http.StatusConflict, kept, who, "POST", "/refs/rename", model.RefRenameInput{From: pieceID, To: "HARB-DEL-90"})
		s.refused(http.StatusConflict, kept, who, "POST", "/refs/rename", model.RefRenameInput{From: first, Project: "IDEA"})
	}
	for _, may := range []string{"wanda", "admin"} {
		var m model.Milestone
		var d model.Deliverable
		s.ok(may, "POST", path+"/milestones", add, &m)
		s.ok(may, "POST", path+"/deliverables", declare, &d)
		// Paula signs the story off, and that does not put her on the Crew.
		for _, who := range []string{"otto", "paula"} {
			for _, try := range []struct {
				method, path string
				body         any
			}{
				{"POST", path + "/milestones", add},
				{"POST", path + "/deliverables", declare},
				{"PATCH", "/deliverables/" + d.ID, map[string]string{"milestone": m.ID}},
				{"DELETE", "/milestones/" + m.ID, nil},
				{"POST", "/refs/rename", model.RefRenameInput{From: d.ID, To: "HARB-DEL-90"}},
				{"POST", "/deliverables/" + d.ID + "/report", model.ReportDeliverableInput{State: "failed"}},
				{"POST", "/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: pieceID, Lane: "legal", Role: "editors"}},
			} {
				s.refused(http.StatusForbidden, outsider, who, try.method, try.path, try.body)
			}
		}
		s.ok(may, "PATCH", "/deliverables/"+d.ID, map[string]string{"milestone": m.ID}, nil)
		if g := s.gate(project, declare.Name); g.Published {
			s.Errorf("%s was declared a moment ago and counts as published", declare.Name)
		}
		s.ok(may, "DELETE", "/milestones/"+m.ID+"?cascade=true", nil, nil)
	}
}

// approvals is every approval of a project, in every state.
func (s *storyTest) approvals(project string) []model.AwaitingApproval {
	s.Helper()
	var out model.ApprovalListResponse
	s.ok("otto", "GET", "/approvals?state=all&project="+project, nil, &out)
	return out.Approvals
}

// closes has lead close a published project in External Distribution, after
// everybody else tried, and then has lead and the admin try to change it. Two
// tasks are open at the close, and those two can still be ended.
func (s *storyTest) closes(lead, project string) {
	s.Helper()
	path := "/projects/" + project
	for _, who := range []string{"wanda", "emil", "sofia", "lena", "david", "otto", "admin"} {
		if who != lead {
			s.refused(http.StatusForbidden, "only the project lead", who, "POST", path+"/close", model.CloseProjectInput{})
		}
	}
	task := func(title string) string {
		var t model.Task
		s.ok("wanda", "POST", "/tasks", map[string]any{"project": project, "title": title, "priority": "medium", "kind": "chore"}, &t)
		return "/tasks/" + t.ID
	}
	finish, drop := task("Send the newsletter"), task("Book the radio slot")
	var doc model.Doc
	s.ok("wanda", "POST", "/docs", model.CreateDocInput{Project: project, Kind: "spec", Number: 1, Slug: "001-outreach", Body: outreachDoc}, &doc)
	docPath := fmt.Sprintf("/docs/%d", doc.ID)
	var talk model.ReviewThread
	s.ok("david", "POST", docPath+"/threads", comment(doc), &talk)
	var own model.Milestone
	s.ok(lead, "POST", path+"/milestones", model.CreateMilestoneInput{Title: "Epilogue"}, &own)

	s.refused(http.StatusUnprocessableEntity, "tasks are still open", lead, "POST", path+"/close", model.CloseProjectInput{})
	var st model.ProjectStage
	s.ok(lead, "POST", path+"/close", model.CloseProjectInput{Notes: "Outreach sends it."}, &st)
	if st.ClosedAt == nil || st.ClosedBy != lead || !st.Published || len(st.History) != len(model.Stages) {
		s.Fatalf("closed project = %+v", st)
	}

	piece := s.path(project, storyPiece, "")
	signed := s.lane(project, storyPiece, "story/editor")
	before := s.everything(project)
	for _, try := range []struct {
		who, method, path string
		body              any
	}{
		{lead, "POST", path + "/close", model.CloseProjectInput{Notes: "again"}},
		{lead, "POST", path + "/stage", model.EnterStageInput{Stage: "story", Notes: "one more change"}},
		{lead, "POST", path + "/lead-handoff", model.RequestLeadHandoffInput{To: "wanda"}},
		{lead, "POST", path + "/participants", model.AddCrewMemberInput{Actor: "otto"}},
		{lead, "DELETE", path + "/participants/wanda", nil},
		{lead, "POST", path + "/invitations", model.InviteCrewInput{DisplayName: "Nils"}},
		{"admin", "POST", path + "/participants", model.AddCrewMemberInput{Actor: "otto", Lead: true}},
		{"admin", "POST", path + "/approval-flow", model.ApplyApprovalFlowInput{Name: "story"}},
		{lead, "POST", path + "/milestones", model.CreateMilestoneInput{Title: "Second edition"}},
		{lead, "POST", path + "/deliverables", model.CreateDeliverableInput{Name: "Podcast"}},
		{lead, "PATCH", piece, map[string]string{"milestone": ""}},
		{"wanda", "POST", piece + "/versions", aVersion("draft 99")},
		{"paula", "POST", piece + "/report", model.ReportDeliverableInput{State: "removed"}},
		{lead, "POST", "/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: signed.EntityID, Lane: "legal", Role: "editors"}},

		// Its tasks, documents, comments, refs and settings.
		{lead, "POST", "/tasks", map[string]any{"project": project, "title": "One more", "priority": "low", "kind": "chore"}},
		{lead, "PATCH", finish, map[string]string{"title": "Send two newsletters"}},
		{lead, "POST", finish + "/assign", model.AssignInput{Assignee: "wanda"}},
		{lead, "POST", finish + "/claim", model.ClaimInput{Worktree: "desk:/newsletter"}},
		{"admin", "DELETE", drop, model.DeleteInput{Justification: "tidy"}},
		{lead, "POST", "/docs", model.CreateDocInput{Project: project, Kind: "spec", Number: 2, Slug: "002-late", Body: outreachDoc}},
		{"wanda", "PUT", docPath + "/body", model.UpdateDocBodyInput{Body: outreachDoc + "\nMore.\n"}},
		{"wanda", "POST", docPath + "/submit", nil},
		{"admin", "DELETE", docPath, model.DeleteInput{Justification: "tidy"}},
		{"david", "POST", docPath + "/threads", comment(doc)},
		{"wanda", "POST", fmt.Sprintf("/threads/%d/messages", talk.ID), model.ThreadReplyInput{Body: "Because."}},
		{"wanda", "POST", fmt.Sprintf("/threads/%d/resolve", talk.ID), nil},
		{lead, "DELETE", "/milestones/" + own.ID, nil},
		{lead, "POST", "/refs/rename", model.RefRenameInput{From: own.ID, To: "HARB-MILE-90"}},
		{"admin", "POST", "/refs/rename", model.RefRenameInput{From: strings.TrimPrefix(finish, "/tasks/"), Project: "IDEA"}},
		{lead, "POST", path + "/documents", model.CreateProjectDocumentInput{Name: "Letter", Category: "sources", Type: "pdf", Status: "final", Source: "manual"}},
		{"admin", "PATCH", path + "/settings", map[string]any{"plan_tokens_soft": 100}},
		{"admin", "PATCH", path, map[string]any{"focus_note": "again"}},
		{"admin", "POST", path + "/repos", model.AddRepoInput{Repo: "sunstone/harbour"}},
	} {
		s.refused(http.StatusConflict, "this project is closed: only tasks that were still open can be finished or dropped",
			try.who, try.method, try.path, try.body)
	}
	s.refused(http.StatusConflict, "", "emil", "POST", decidePath(signed),
		model.DecideApprovalInput{Verdict: "reject", Note: "second thoughts", Revision: signed.SubjectRevision})
	if after := s.everything(project); after != before {
		s.Errorf("the closed project changed\nfrom %s\nto   %s", before, after)
	}

	// The two tasks leave the desk of whoever has them, and stay ended.
	s.ok("wanda", "POST", finish+"/complete", model.CompleteTaskInput{Message: "Sent."}, nil)
	s.ok("wanda", "POST", drop+"/abandon", nil, nil)
	for _, t := range []string{finish, drop} {
		for _, act := range []string{"/complete", "/abandon", "/reopen"} {
			s.refused(http.StatusConflict, "this project is closed", "admin", "POST", t+act, nil)
		}
	}
	if st := s.stage(project); st.NeedsReason || st.ClosedBy != lead {
		s.Errorf("closed project once its tasks have ended = %+v", st)
	}
}

const outreachDoc = "---\nstatus: draft\n---\n# Outreach\n\n## 1. Who hears it {#sec-1}\n\nEvery harbour office.\n"

// comment is a question about the outreach document.
func comment(doc model.Doc) model.OpenThreadInput {
	const quote = "Every harbour office"
	i := strings.Index(string(doc.Body), quote)
	return model.OpenThreadInput{Intent: "question", Body: "All of them?",
		Anchor: model.ReviewAnchor{Doc: doc.ID, Version: doc.Version, ByteStart: i, ByteEnd: i + len(quote), Quote: quote}}
}

// everything is a project as people can read it.
func (s *storyTest) everything(project string) string {
	s.Helper()
	path := "/projects/" + project
	paths := []string{path, path + "/stage", path + "/participants", path + "/milestones", path + "/deliverables",
		path + "/crew-history", path + "/documents", "/docs?project=" + project, "/tasks?project=" + project, "/approvals?state=all&project=" + project}
	for _, d := range s.stage(project).Deliverables {
		paths = append(paths, "/deliverables/"+d.Deliverable+"/versions")
	}
	var all strings.Builder
	for _, p := range paths {
		var v json.RawMessage
		s.ok("otto", "GET", p, nil, &v)
		all.WriteString(p + " " + string(v) + "\n")
	}
	return all.String()
}

// TestIdeaSentBackAndStopped is the two ways an idea does not go straight on:
// the Science Lead sends it back once, and Gate 2 stops one for good.
func TestIdeaSentBackAndStopped(t *testing.T) {
	s := newStoryTest(t, bySession)
	i := s.pitch("Which harbours flood more often?")
	idea, intake := "/ideas/"+i.ID, "/intake/"+i.Task
	s.toGate2(i)
	s.ok("lena", "POST", intake+"/gate2", accept("HARB"), nil)
	given := s.editorial(i, "editorial/editor")
	s.decide("emil", given, "approve", "")
	turned := s.editorial(i, "editorial/science-lead")
	s.refused(http.StatusUnprocessableEntity, "say why in a note", "sofia", "POST", decidePath(turned),
		model.DecideApprovalInput{Verdict: "reject", Revision: turned.SubjectRevision})
	if out := s.decide("sofia", turned, "reject", "One gauge per harbour is not enough."); out.PromotedTo != "" {
		t.Fatalf("a rejection created project %s", out.PromotedTo)
	}

	// The Science Lead said no, so what happens next is the Science Lead's to
	// say: not the adopter's, nor the Editor's who had approved.
	c := s.at(i, model.IntakeEditorial, model.StepRefused, 1)
	if len(c.Approvals) != 2 {
		t.Errorf("sign-offs after the rejection = %+v, want both kept as history", c.Approvals)
	}
	if r := c.Refusal; r == nil || r.Role != "science-leads" || r.By != "sofia" || r.Reason != "One gauge per harbour is not enough." || r.Parked != nil {
		t.Errorf("refusal = %+v", r)
	}
	why := map[string]string{"reason": "Two more gauges arrive in January."}
	const turn = "The Science Lead sent this back. The Science Lead says what happens next: revise, park or close."
	for _, who := range []string{"lena", "wanda", "emil"} {
		for _, act := range []string{"/selection", "/park", "/close"} {
			s.refused(http.StatusForbidden, turn, who, "POST", intake+act, why)
		}
	}
	s.refused(http.StatusForbidden, turn, "lena", "POST", intake+"/gate1", yes)
	s.waits("sofia", i, true)
	s.waits("lena", i, false)
	s.ok("sofia", "POST", intake+"/park", why, nil)
	c = s.at(i, model.IntakeEditorial, model.StepRefused, 1)
	if p := c.Refusal.Parked; p == nil || p.By != "sofia" || p.Reason != why["reason"] {
		t.Errorf("parked = %+v", p)
	}
	s.waits("sofia", i, true)

	// Round two starts with a new litmus test, and the first one's findings
	// and approval do not count for it.
	s.ok("sofia", "POST", intake+"/selection", nil, nil)
	s.at(i, model.IntakeSelection, model.StepLitmus, 2)
	s.waits("sofia", i, false)
	s.waits("lena", i, true)
	s.refused(http.StatusConflict, "Gate 2", "sofia", "POST", intake+"/close", why)
	s.refused(http.StatusConflict, "litmus test for this round", "lena", "POST", intake+"/gate1", yes)
	s.refused(http.StatusConflict, "already", "emil", "POST", decidePath(given), approve(given))
	s.ok("lena", "POST", idea+"/litmus-tests", map[string]any{"date": "2026-11-01", "summary": "Three gauges per harbour."}, nil)
	s.ok("lena", "POST", intake+"/gate1", yes, nil)
	s.at(i, model.IntakeSelection, model.StepPreResearch, 2)
	s.refused(http.StatusConflict, "pre-research", "lena", "POST", intake+"/gate2", accept("HARB"))
	s.ok("lena", "PUT", idea+"/pre-research", preResearch, nil)
	s.ok("lena", "POST", intake+"/gate2", accept("HARB"), nil)
	s.at(i, model.IntakeEditorial, model.StepSignOff, 2)
	project := s.promote(i)
	if st := s.stage(project); st.SeededBy != i.Task || len(st.Deliverables) != 5 {
		t.Errorf("project after the second round = %+v", st)
	}

	// Another idea is closed by the role that refused it.
	i = s.pitch("Who still uses the slipways?")
	s.toGate2(i)
	s.ok("lena", "POST", "/intake/"+i.Task+"/gate2", accept("SLIP"), nil)
	s.decide("emil", s.editorial(i, "editorial/editor"), "reject", "The boat club told this story.")
	s.at(i, model.IntakeEditorial, model.StepRefused, 1)
	s.ok("emil", "POST", "/intake/"+i.Task+"/close", map[string]string{"reason": "Told already."}, nil)
	if c = s.at(i, model.IntakeKilled, model.StepDone, 1); c.Ended == nil || c.Ended.By != "emil" || c.Ended.Reason != "Told already." || c.Refusal != nil {
		t.Errorf("closed idea = ended %+v, refusal %+v", c.Ended, c.Refusal)
	}

	// The last idea ends at Gate 2, with its trace.
	i = s.pitch("Do lighthouses still matter?")
	idea, intake = "/ideas/"+i.ID, "/intake/"+i.Task
	s.toGate2(i)
	s.ok("lena", "POST", intake+"/gate2", model.Gate2Input{Picked: "stop", Notes: "Nobody keeps the numbers."}, nil)
	c = s.at(i, model.IntakeKilled, model.StepDone, 1)
	if c.PromotedTo != "" || len(c.Approvals) != 0 || !c.Task.Closed || len(c.Gates) != 2 ||
		c.Gate2.Answer == nil || c.Gate2.Answer.Notes != "Nobody keeps the numbers." || c.Gate2.DecidedBy != "lena" {
		t.Errorf("a stopped idea = %+v, want its gates kept and nothing asked", c)
	}
	for _, try := range []struct {
		who, method, path string
		body              any
	}{
		{"lena", "POST", intake + "/gate2", accept("LIGHT")},
		{"lena", "PUT", intake + "/proposal", accept("LIGHT").Proposal},
		{"lena", "POST", idea + "/litmus-tests", litmus},
		{"lena", "PUT", idea + "/pre-research", preResearch},
		{"wanda", "PATCH", idea, map[string]string{"title": "Do lighthouses matter after all?"}},
		{"wanda", "DELETE", idea, nil},
	} {
		s.refused(http.StatusConflict, "cannot change any more", try.who, try.method, try.path, try.body)
	}
	var found model.LitmusTestListResponse
	s.ok("otto", "GET", idea+"/litmus-tests", nil, &found)
	if len(found.LitmusTests) != 1 {
		t.Errorf("litmus tests of the stopped idea = %+v, want the one kept", found)
	}
	var all model.ProjectListResponse
	s.ok("otto", "GET", "/projects", nil, &all)
	if len(all.Projects) != 2 {
		t.Errorf("projects = %+v, want the intake and %s", all.Projects, project)
	}
}

// waits checks whether an idea waits for somebody: in their inbox and on the
// intake list.
func (s *storyTest) waits(who string, i model.Idea, want bool) {
	s.Helper()
	var inbox model.InboxResponse
	s.ok(who, "GET", "/inbox", nil, &inbox)
	found := false
	for _, b := range inbox.Buckets {
		if b.Label == "Work assigned to you" {
			found = slices.ContainsFunc(b.Items, func(it model.InboxItem) bool { return strings.HasPrefix(it.Text, i.Task+" ") })
		}
	}
	var list model.IntakeListResponse
	s.ok(who, "GET", "/intake", nil, &list)
	at := slices.IndexFunc(list.Candidates, func(c model.IntakeRow) bool { return c.Task.ID == i.Task })
	if at < 0 || list.Candidates[at].YourTurn != want || found != want {
		s.Errorf("%s: in the inbox %v, listed %+v; want it to wait for them: %v", who, found, list.Candidates, want)
	}
}

// TestNewVersionAsksAgain takes an investigation with everything signed off
// and changes the analysis: its own reviewer is asked again, whoever carries
// what is built on it writes what the change means, whoever signed it says
// whether it still holds, and nothing may be published in between.
func TestNewVersionAsksAgain(t *testing.T) {
	s := newStoryTest(t, bySession)
	p := s.launched("HARB")
	s.researched(p)
	s.submit(p, report, "draft 1")
	s.signedOff(p, report)
	s.publish(p, dataset, analysis, methodology)
	first := s.lane(p, analysis, "analysis/peer")

	if v := s.submit(p, analysis, commitHash("b")); v.Revision != "v2" {
		t.Fatalf("second analysis = %+v, want v2", v)
	}
	if a := s.lane(p, analysis, "analysis/peer"); a.State != "awaiting" || a.SubjectRevision != "v2" || a.ID == first.ID {
		t.Errorf("sign-off after the new version = %+v, want a fresh one on v2", a)
	}
	s.unpublishable(p, analysis, "Waiting for the analysis reviewers to sign off (analysis/peer)")
	if g := s.gate(p, analysis); g.Published {
		t.Error("v2 counts as published while only v1 is live")
	}
	old := approve(first)
	s.refused(http.StatusConflict, "", "rana", "POST", decidePath(first), old)
	s.refused(http.StatusConflict, "changed after you read it", "rana", "POST", decidePath(s.lane(p, analysis, "analysis/peer")), old)
	s.signedOff(p, analysis)
	s.publish(p, analysis)

	// The two built on it keep their sign-offs and get one question each.
	if g := s.gate(p, dataset); len(g.Impact) != 0 || !g.Allowed {
		t.Errorf("the dataset, on which the analysis is built, is asked too: %+v", g)
	}
	question := func(name string) model.Approval {
		t.Helper()
		s.unpublishable(p, name, "It is built on "+analysis+", which has a new version (v2)")
		g := s.gate(p, name)
		if len(g.Impact) != 1 {
			t.Fatalf("questions about %s = %+v, want one", name, g.Impact)
		}
		for _, a := range g.SignOffs {
			if a.State != "approved" {
				t.Errorf("%s of %s reads %s, want it kept until somebody answers", a.Lane, name, a.State)
			}
		}
		return g.Impact[0].Approval
	}

	// First whoever carries the work writes what the change means for it: the
	// one who submitted the version under review, or the lead. Nobody who
	// signed it can answer before they read that.
	note := func(name, signer, writer, text string) model.Approval {
		t.Helper()
		q := question(name)
		path, in := fmt.Sprintf("/approvals/%d/note", q.ID), model.ApprovalNoteInput{Note: model.Markdown(text)}
		for _, verdict := range []string{"approve", "reject"} {
			in := approve(q)
			in.Verdict, in.Note = verdict, "I read it."
			s.refused(http.StatusConflict, "Nobody has written yet what this change means", signer, "POST", decidePath(q), in)
		}
		for _, who := range []string{signer, "rana", "otto"} {
			s.refused(http.StatusForbidden, "can write what this change means", who, "POST", path, in)
		}
		s.refused(http.StatusUnprocessableEntity, "needs text", writer, "POST", path, model.ApprovalNoteInput{Note: " "})
		s.ok(writer, "POST", path, in, nil)
		if q = question(name); q.Note == nil || string(*q.Note) != text {
			t.Errorf("question about %s carries the note %v, want %q", name, q.Note, text)
		}
		return q
	}

	// The methodology still holds, says one who signed it.
	q := note(methodology, "ingrid", "lena", "Only a rounding error was fixed.")
	for _, who := range []string{"rana", "david", "otto"} {
		s.refused(http.StatusForbidden, "", who, "POST", decidePath(q), approve(q))
	}
	s.decide("ingrid", q, "approve", "")
	if g := s.gate(p, methodology); !g.Allowed || !g.Published {
		t.Errorf("methodology that still holds = %+v, want it published as before", g)
	}

	// The report does not, says another. Its three reviewers sign it again.
	q = note(report, "jonas", submitter(report), "The headline number may be a different one.")
	s.decide("jonas", q, "reject", "The headline number changed.")
	for _, r := range storyReviewers[report] {
		if a := s.lane(p, report, r.lane); a.State != "awaiting" || a.SubjectRevision != "v1" {
			t.Errorf("%s after the report stopped holding = %s at %s, want it open again", r.lane, a.State, a.SubjectRevision)
		}
	}
	s.signedOff(p, report)
	s.publish(p, report)
	if g := s.gate(p, methodology); !g.Allowed {
		t.Errorf("the report's review reopened the methodology: %+v", g)
	}
}

// deliver posts one signed report to /hooks/<source> and checks its ack.
func (s *storyTest) deliver(source, secret string, payload map[string]any) {
	s.Helper()
	body := mustJSON(s.T, payload)
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/hooks/"+source, bytes.NewReader(body))
	if err != nil {
		s.Fatalf("build %s delivery: %v", source, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", sign(secret, body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.Fatalf("deliver to %s: %v", source, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || ackStatus(s.T, string(answer)) != "ok" {
		s.Fatalf("%s delivery %s = %d %s, want it recorded", source, body, resp.StatusCode, answer)
	}
}

// reported checks what is recorded as live for a deliverable, and whether
// that counts as published.
func (s *storyTest) reported(project, name, state, version string, published bool) {
	s.Helper()
	g := s.gate(project, name)
	var d model.Deliverable
	s.ok("otto", "GET", "/deliverables/"+g.Deliverable, nil, &d)
	if d.ReportedState != state || d.ReportedProvenance != "observed" || d.ReportedVersion != version {
		s.Errorf("%s reads %s %q (%s), want %s %q as observed", name, d.ReportedState, d.ReportedVersion, d.ReportedProvenance, state, version)
	}
	if g.Published != published {
		s.Errorf("%s %s counts as published = %t, want %t: %v", name, g.Version, g.Published, published, g.Reasons)
	}
}

// TestSignedReportIsNoSignOff has CI and the CMS report things as live, over
// their signed webhooks, before the people signed them off. What happened is
// recorded, and nothing counts as published until they have.
//
// The project is set up by hand, because the CMS recognizes a story by its
// address, which a promotion does not know.
func TestSignedReportIsNoSignOff(t *testing.T) {
	const page = "https://sunstone.institute/stories/harbour-floods"
	s := newStoryTest(t, bySession)
	p := "harbour"
	path := "/projects/" + p
	s.ok("admin", "POST", "/projects", model.CreateProjectInput{ID: p, Name: "Harbour floods", Key: "HARB"}, nil)
	s.ok("admin", "POST", path+"/approval-flow", model.ApplyApprovalFlowInput{Name: "story"}, nil)
	for _, m := range []model.AddCrewMemberInput{{Actor: "lena", Lead: true}, {Actor: "wanda"}, {Actor: "david"}} {
		s.ok("admin", "POST", path+"/participants", m, nil)
	}
	for _, d := range []model.CreateDeliverableInput{{Name: dataset}, {Name: analysis, Label: true},
		{Name: methodology}, {Name: report}, {Name: storyPiece, Artifact: page}} {
		s.ok("lena", "POST", path+"/deliverables", d, nil)
	}
	ci := func(version string) {
		t.Helper()
		s.deliver("ci", ciSecret, map[string]any{"labels": map[string]string{"worklode.deliverable": "HARB/reproducible-analysis"},
			"state": "published", "version": version})
	}

	s.enter("lena", p, "research", "")
	ci(commitHash("a"))
	s.reported(p, analysis, "published", commitHash("a"), false)
	s.unpublishable(p, analysis, "What is live now was never submitted")

	s.submit(p, dataset, "2026-10")
	s.submit(p, analysis, commitHash("a"))
	s.reported(p, analysis, "published", "v1", false)
	s.unpublishable(p, analysis, "v1 is already live without every sign-off")
	s.signedOffLive(p, analysis)
	s.reported(p, analysis, "published", "v1", true)

	s.submit(p, analysis, commitHash("b"))
	s.reported(p, analysis, "published", "v1", false)
	ci(commitHash("b"))
	s.reported(p, analysis, "published", "v2", false)
	s.unpublishable(p, analysis, "v2 is already live without every sign-off")

	// The CMS names who approved. That is its word, and no sign-off.
	s.submit(p, methodology, "draft 1")
	s.signedOff(p, methodology)
	s.enter("lena", p, "report", "the reviewer of the analysis is travelling")
	s.submit(p, report, "draft 1")
	s.signedOff(p, report)
	s.enter("lena", p, "story", "the reviewer of the analysis is travelling")
	s.submit(p, storyPiece, "draft 1")
	cms := func(state string) {
		t.Helper()
		s.deliver("cms", cmsSecret, map[string]any{"artifact": page, "state": state, "published_by": "paula", "approved_by": "emil"})
	}
	cms("published")
	s.reported(p, storyPiece, "published", "v1", false)
	s.unpublishable(p, storyPiece, "v1 is already live without every sign-off")
	for _, a := range s.gate(p, storyPiece).SignOffs {
		if a.State != "awaiting" {
			t.Errorf("the CMS report answered %s with %s", a.Lane, a.State)
		}
	}
	s.signedOffLive(p, storyPiece)
	s.reported(p, storyPiece, "published", "v1", true)

	// It does not say which version it updated, and nobody signed the new
	// one, so it could be either.
	s.submit(p, storyPiece, "draft 2")
	cms("updated")
	s.reported(p, storyPiece, "updated", "", false)
	s.unpublishable(p, storyPiece, "Waiting for")
	s.refused(http.StatusConflict, "Everything has to be published first", "lena", "POST", path+"/stage",
		model.EnterStageInput{Stage: "distribution", Notes: "it is online"})
}

// TestCIReportsOnAPromotedDeliverable: CI finds the deliverables a promotion
// created by the label they declare. What it reports counts as published once
// the version it is about has every sign-off. A report that names no version
// counts for the current one when that is signed off, and never for one that
// is not.
func TestCIReportsOnAPromotedDeliverable(t *testing.T) {
	s := newStoryTest(t, byToken)
	p := s.launched("HARB")
	ci := func(label, version string) {
		t.Helper()
		payload := map[string]any{"labels": map[string]string{"worklode.deliverable": "HARB/" + label},
			"state": "published", "occurred_at": time.Now().UTC().Format(time.RFC3339Nano)}
		if version != "" {
			payload["version"] = version
		}
		s.deliver("ci", ciSecret, payload)
	}
	s.enter("lena", p, "research", "")
	s.submit(p, dataset, "2026-10")

	// With the version, before and after the sign-off.
	const label = "reproducible-analysis"
	s.submit(p, analysis, commitHash("a"))
	ci(label, commitHash("a"))
	s.reported(p, analysis, "published", "v1", false)
	s.unpublishable(p, analysis, "v1 is already live without every sign-off")
	s.signedOffLive(p, analysis)
	s.reported(p, analysis, "published", "v1", true)
	s.submit(p, analysis, commitHash("b"))
	s.reported(p, analysis, "published", "v1", false)
	s.signedOff(p, analysis)
	ci(label, commitHash("b"))
	s.reported(p, analysis, "published", "v2", true)

	// Without it. What went live may be v2 or v3, so v3 does not count, and
	// its sign-off changes nothing about that report.
	s.submit(p, analysis, commitHash("c"))
	ci(label, "")
	s.reported(p, analysis, "published", "", false)
	s.signedOff(p, analysis)
	s.reported(p, analysis, "published", "", false)
	ci(label, "")
	s.reported(p, analysis, "published", "v3", true)

	// The first version is the only one it can be about, and still waits for
	// its sign-offs.
	s.submit(p, methodology, "draft 1")
	ci("methodology", "")
	s.reported(p, methodology, "published", "v1", false)
	s.unpublishable(p, methodology, "v1 is already live without every sign-off")
}

// signedOffLive is signedOff for a version that is live already.
func (s *storyTest) signedOffLive(project, name string) {
	s.Helper()
	for _, r := range storyReviewers[name] {
		s.decide(r.who, s.lane(project, name, r.lane), "approve", "")
	}
}

// TestLeadHandsOver changes the lead in the middle of the work. The new lead
// takes the project to its end, and the old one has no say in it any more.
func TestLeadHandsOver(t *testing.T) {
	s := newStoryTest(t, bySession)
	p := s.launched("HARB")
	s.researched(p)
	path := "/projects/" + p

	s.refused(http.StatusUnprocessableEntity, "hand", "lena", "DELETE", path+"/participants/lena", nil)
	s.refused(http.StatusUnprocessableEntity, "not on this project's Crew", "lena", "POST", path+"/lead-handoff", model.RequestLeadHandoffInput{To: "otto"})
	var asked model.LeadHandoff
	s.ok("lena", "POST", path+"/lead-handoff", model.RequestLeadHandoffInput{To: "david"}, &asked)
	read := model.LeadHandoffStepInput{Handoff: asked.ID}
	s.ok("david", "POST", path+"/lead-handoff/accept", read, nil)
	if st := s.stage(p); st.Lead != "lena" {
		t.Fatalf("%s leads after one of two agreed", st.Lead)
	}
	s.refused(http.StatusForbidden, "the lead is lena", "david", "POST", path+"/stage", model.EnterStageInput{Stage: "story", Notes: "x"})
	s.ok("lena", "POST", path+"/lead-handoff/accept", read, nil)
	if st := s.stage(p); st.Lead != "david" {
		t.Fatalf("%s leads after both agreed, want david", st.Lead)
	}

	s.submit(p, report, "final")
	s.signedOff(p, report)
	s.refused(http.StatusForbidden, "the lead is david", "lena", "POST", path+"/stage", model.EnterStageInput{Stage: "story"})
	s.enter("david", p, "story", "")
	s.submit(p, storyPiece, "final")
	s.signedOff(p, storyPiece)
	s.publish(p, dataset, analysis, methodology, report, storyPiece)
	s.enter("david", p, "distribution", "")
	s.closes("david", p)
	s.refused(http.StatusConflict, "this project is closed", "david", "POST", path+"/lead-handoff/accept", read)
}

// TestDecideFromCLIAndMCP decides an idea and a version with `lode approval
// decide` and with the approval_decide tool. Both have to say which version
// the person read.
func TestDecideFromCLIAndMCP(t *testing.T) {
	ctx := context.Background()
	s := newStoryTest(t, byToken)
	token := func(who string) string { return strings.TrimPrefix(s.people[who]["Authorization"], "Bearer ") }

	// lode runs the CLI as who. It fails exactly when refusal is not "".
	lode := func(who, refusal string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		c := cli.NewClient(cli.Config{ServerURL: s.srv.URL, Token: token(who)})
		code, _, _ := lodecmd.RunRemote(ctx, c, "", "", args, strings.NewReader(""), &out, &out)
		if (code != 0) != (refusal != "") || !strings.Contains(out.String(), refusal) {
			t.Fatalf("%s: lode %s = exit %d %s; want refusal %q", who, strings.Join(args, " "), code, out.String(), refusal)
		}
		return out.String()
	}
	// tool calls approval_decide as who, on the same terms.
	tool := func(who, refusal string, args map[string]any) *sdk.CallToolResult {
		t.Helper()
		cs, err := sdk.NewClient(&sdk.Implementation{Name: "e2e", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{
			Endpoint: s.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: mcpBearerRT(token(who))}, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v", who, err)
		}
		defer cs.Close()
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "approval_decide", Arguments: args})
		if err != nil {
			t.Fatalf("approval_decide: %v", err)
		}
		if said := res.Content[0].(*sdk.TextContent).Text; res.IsError != (refusal != "") || !strings.Contains(said, refusal) {
			t.Fatalf("%s: approval_decide %v = error %t %s; want refusal %q", who, args, res.IsError, said, refusal)
		}
		return res
	}
	said := func(res *sdk.CallToolResult) string { return res.Content[0].(*sdk.TextContent).Text }
	const which = "which version"

	i := s.pitch("Which harbours flood more often?")
	s.toGate2(i)
	s.ok("lena", "POST", "/intake/"+i.Task+"/gate2", accept("HARB"), nil)

	// The Editor on the command line.
	a := s.editorial(i, "editorial/editor")
	id := fmt.Sprint(a.ID)
	if out := lode("emil", "", "approval", "list", "--json"); !strings.Contains(out, `"subject_revision":"`+a.SubjectRevision+`"`) {
		t.Errorf("lode approval list = %s, want the revision %s to decide on", out, a.SubjectRevision)
	}
	lode("emil", which, "approval", "decide", id, "--verdict", "approve")
	lode("emil", "changed after you read it", "approval", "decide", id, "--verdict", "approve", "--revision", "ev1")
	lode("sofia", "role you do not hold", "approval", "decide", id, "--verdict", "approve", "--revision", a.SubjectRevision)
	lode("emil", "", "approval", "decide", id, "--verdict", "approve", "--revision", a.SubjectRevision)

	// The Science Lead through an assistant, which first shows the revision.
	b := s.editorial(i, "editorial/science-lead")
	res := tool("sofia", "", map[string]any{"id": b.ID, "verdict": "approve"})
	shown, _ := mcpDetail(t, res)["revision"].(string)
	if shown != b.SubjectRevision {
		t.Fatalf("approval_decide shows revision %q, want %q", shown, b.SubjectRevision)
	}
	tool("sofia", which, map[string]any{"id": b.ID, "verdict": "approve", "confirmed": true})
	tool("sofia", "changed after you read it", map[string]any{"id": b.ID, "verdict": "approve", "confirmed": true, "revision": "ev1"})
	if s.at(i, model.IntakeEditorial, model.StepSignOff, 1); s.editorial(i, "editorial/science-lead").State != "awaiting" {
		t.Fatal("a refused decision was recorded")
	}
	res = tool("sofia", "", map[string]any{"id": b.ID, "verdict": "approve", "confirmed": true, "revision": shown})
	p := s.at(i, model.IntakePromoted, model.StepDone, 1).PromotedTo
	if p == "" || !strings.Contains(said(res), "created project "+p) {
		t.Fatalf("approval_decide = %q, want it to name project %q", said(res), p)
	}

	// A version, one reviewer each way.
	s.enter("lena", p, "research", "")
	s.submit(p, dataset, "2026-10")
	s.submit(p, analysis, commitHash("a"))
	peer := fmt.Sprint(s.lane(p, analysis, "analysis/peer").ID)
	lode("rana", which, "approval", "decide", peer, "--verdict", "approve")
	lode("rana", "say why in a note", "approval", "decide", peer, "--verdict", "request_changes", "--revision", "v1")
	lode("rana", "", "approval", "decide", peer, "--verdict", "approve", "--revision", "v1")
	if g := s.gate(p, analysis); !g.Allowed {
		t.Errorf("analysis approved on the command line = %+v", g)
	}
	s.submit(p, methodology, "draft 1")
	expert := s.lane(p, methodology, "methodology/domain-expert").ID
	tool("ingrid", which, map[string]any{"id": expert, "verdict": "approve", "confirmed": true})
	tool("ingrid", "", map[string]any{"id": expert, "verdict": "request changes", "note": "Name the gauges.", "confirmed": true, "revision": "v1"})
	s.unpublishable(p, methodology, "Changes were asked for by the domain experts (methodology/domain-expert)")
	tool("ingrid", "", map[string]any{"id": expert, "verdict": "approve", "confirmed": true, "revision": "v1"})
	if a := s.lane(p, methodology, "methodology/domain-expert"); a.State != "approved" {
		t.Errorf("methodology approved through the assistant = %+v", a)
	}
}
