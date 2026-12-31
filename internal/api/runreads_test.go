package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// runReadsAPI is a run in project proj with one agent, and a project elsewhere
// that is none of its business.
type runReadsAPI struct {
	*runAPI
	task  string // what the agent works on
	token string // the agent's
}

func newRunReadsAPI(t *testing.T, body string) *runReadsAPI {
	t.Helper()
	f := newRunAPI(t)
	createProject(t, f.st, "elsewhere")
	if err := f.st.AddRepo(t.Context(), "elsewhere", "sunstone/elsewhere"); err != nil {
		t.Fatal(err)
	}
	return &runReadsAPI{runAPI: f, task: createTaskViaAPI(t, f.h, f.person, map[string]any{"project": "proj",
		"title": "Fix the thing", "priority": "critical", "kind": "feature", "body": body})["id"].(string)}
}

// launch starts the run, so that the task has an agent.
func (f *runReadsAPI) launch() {
	f.Helper()
	next := f.next(f.start())
	if next.Attempt == nil || next.Attempt.Task != f.task {
		f.Fatalf("next = %+v, want %s", next, f.task)
	}
	f.token = next.TaskToken
}

func (f *runReadsAPI) rule(project, heading string) string {
	f.Helper()
	var r model.Rule
	f.must(http.StatusCreated, "POST", "/api/v1/rules", f.person,
		model.AddRuleInput{Project: project, Heading: model.Markdown(heading), Body: "It must " + model.Markdown(heading) + "."}, &r)
	return r.Ref
}

func (f *runReadsAPI) link(from, typ, to string) {
	f.Helper()
	f.must(http.StatusCreated, "POST", "/api/v1/rules/"+from+"/edges", f.person, model.RuleEdgeInput{Type: typ, To: to}, nil)
}

func (f *runReadsAPI) spec(project, slug string) model.Doc {
	f.Helper()
	return createDocViaAPI(f.T, f.h, f.person, model.CreateDocInput{Project: project, Kind: "spec", Slug: slug,
		Body: model.Markdown("---\nstatus: draft\n---\n\n# " + slug + "\n\nIntro.\n\n## 1. Scope {#sec-1}\n\nScope of " + slug + ".\n")})
}

// open and closed check that the agent gets a page, or is told that it is
// outside its project.
func (f *runReadsAPI) open(paths ...string) {
	f.Helper()
	for _, path := range paths {
		if rr := doReq(f.T, f.h, "GET", path, f.token, nil); rr.Code != http.StatusOK {
			f.Errorf("GET %s = %d %s, want it open", path, rr.Code, rr.Body)
		}
	}
}

func (f *runReadsAPI) closed(paths ...string) {
	f.Helper()
	for _, path := range paths {
		rr := doReq(f.T, f.h, "GET", path, f.token, nil)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "an unattended run holds "+f.task) {
			f.Errorf("GET %s = %d %s, want 403 naming the run", path, rr.Code, rr.Body)
		}
	}
}

// TestRunReadsItsOwnProject: the token of a run's agent opens the agent's own
// project and nothing of another one.
func TestRunReadsItsOwnProject(t *testing.T) {
	t.Parallel()
	f := newRunReadsAPI(t, "Mend it.")
	const secret = "the quokka plan"
	theirTask := createTaskViaAPI(t, f.h, f.person, map[string]any{"project": "elsewhere", "title": secret, "priority": "high",
		"kind": "feature", "body": secret})["id"].(string)
	ownTask := createTaskViaAPI(t, f.h, f.person, map[string]any{"project": "proj", "title": "Also quokka", "priority": "low",
		"kind": "feature"})["id"].(string)
	own, their := f.spec("proj", "our-spec"), f.spec("elsewhere", "their-spec")
	ownRule, theirRule := f.rule("proj", "be quick"), f.rule("elsewhere", secret)
	for id, project := range map[string]string{theirTask: "elsewhere", ownTask: "proj"} {
		seedChunk(t, f.st, store.ChunkSubject{Kind: store.SubjectTask, TaskID: id, Project: project}, "quokka in "+project, nil)
	}
	f.launch()

	doc := func(d model.Doc, rest string) string { return fmt.Sprintf("/api/v1/docs/%d%s", d.ID, rest) }
	rule := func(ref, rest string) string { return "/api/v1/rules/" + ref + rest }
	f.open("/api/v1/tasks/"+f.task, "/api/v1/tasks/"+f.task+"/brief", "/api/v1/tasks/"+f.task+"/timeline",
		"/api/v1/tasks?project=proj", "/api/v1/tasks?tree=true&root="+ownTask, "/api/v1/docs?project=proj", "/api/v1/docs/lint?project=proj",
		"/api/v1/docs/sections?project=proj", "/api/v1/docs/resolve?ref=our-spec",
		doc(own, ""), doc(own, "/versions"), doc(own, "/versions/1"), doc(own, "/progress"), doc(own, "/notes"), doc(own, "/threads"),
		"/api/v1/rules?project=proj", "/api/v1/rules?doc=our-spec", rule(ownRule, ""), rule(ownRule, "/closure"), rule(ownRule, "/versions"),
		rule(ownRule, "/versions/1"), rule(ownRule, "/threads"),
		"/api/v1/projects/proj", "/api/v1/projects/proj/progress", "/api/v1/projects/proj/graph", "/api/v1/projects/proj/terms",
		"/api/v1/projects/proj/rules/lint", "/api/v1/projects/proj/refs/stats?kind=task&all=true",
		"/api/v1/projects/resolve?remote=https://github.com/sunstone/proj", "/api/v1/skills", "/api/v1/whoami")
	f.closed("/api/v1/tasks?project=elsewhere", "/api/v1/tasks?project=proj&project=elsewhere", "/api/v1/tasks?tree=true&root="+theirTask,
		"/api/v1/tasks?tree=true&project=proj&root="+theirTask,
		"/api/v1/docs?project=elsewhere", "/api/v1/docs/lint?project=elsewhere", "/api/v1/docs/sections?project=elsewhere",
		doc(their, ""), doc(their, "/versions"), doc(their, "/versions/1"), doc(their, "/progress"), doc(their, "/notes"), doc(their, "/threads"),
		"/api/v1/rules?project=elsewhere", rule(theirRule, ""), rule(theirRule, "/closure"), rule(theirRule, "/versions"),
		rule(theirRule, "/versions/1"), rule(theirRule, "/threads"), "/api/v1/search?q=quokka&project=elsewhere",
		"/api/v1/projects/elsewhere", "/api/v1/projects/elsewhere/progress", "/api/v1/projects/elsewhere/graph", "/api/v1/projects/elsewhere/terms",
		"/api/v1/projects/elsewhere/rules/lint", "/api/v1/projects/elsewhere/refs/stats?kind=task&all=true",
		"/api/v1/projects/resolve?remote=https://github.com/sunstone/elsewhere", "/api/v1/repos/branch-rules?remote=https://github.com/sunstone/elsewhere",
		// What no agent of a run needs, whatever project it is about.
		doc(own, "/referrers?anchor=sec-1"), rule(ownRule, "/referrers"), "/api/v1/reviews", "/api/v1/reviews/1", "/api/v1/ideas",
		"/api/v1/ideas/1", "/api/v1/secrets/catalog")
	for _, path := range []string{"/api/v1/tasks/" + theirTask, "/api/v1/tasks/" + ownTask, "/api/v1/events", "/api/v1/events/stream",
		"/api/v1/runs", "/api/v1/jump?q=quokka", "/api/v1/blockers", "/api/v1/projects/proj/summary", "/api/v1/approvals"} {
		if rr := doReq(t, f.h, "GET", path, f.token, nil); rr.Code != http.StatusForbidden {
			t.Errorf("GET %s = %d %s, want 403", path, rr.Code, rr.Body)
		}
	}

	// Without a project the answer is the agent's own, not everybody's.
	for path, want := range map[string]string{
		"/api/v1/tasks": ownTask, "/api/v1/tasks?include=body&detail=true": ownTask, "/api/v1/tasks?project=": ownTask,
		"/api/v1/docs": "our-spec", "/api/v1/docs/sections": "Scope", "/api/v1/docs/lint": "[]",
		"/api/v1/rules": ownRule, "/api/v1/search?q=quokka": ownTask, "/api/v1/projects": `"id":"proj"`,
	} {
		rr := doReq(t, f.h, "GET", path, f.token, nil)
		body := rr.Body.String()
		if rr.Code != http.StatusOK || !strings.Contains(body, want) || strings.Contains(strings.ToLower(body), "elsewhere") || strings.Contains(body, "their-spec") {
			t.Errorf("GET %s = %d %s, want %s and nothing of the other project", path, rr.Code, body, want)
		}
	}

	// Everybody else reads as before, a sandbox that a person started too.
	byHand := mintTaskToken(t, f.h, f.person, ownTask, nil).Token
	for _, token := range []string{f.person, byHand} {
		f.must(http.StatusOK, "GET", "/api/v1/tasks?project=elsewhere", token, nil, nil)
		f.must(http.StatusOK, "GET", doc(their, ""), token, nil, nil)
		f.must(http.StatusOK, "GET", rule(theirRule, ""), token, nil, nil)
	}
}

// TestRunReadsWhatItsTaskBuildsOn: from outside its project an agent gets the
// documents its task names, the rules that govern the task or that its text
// names, and what those and its project's own rules cannot be applied without.
func TestRunReadsWhatItsTaskBuildsOn(t *testing.T) {
	t.Parallel()
	f := newRunReadsAPI(t, "")
	named, unnamed, inNamed := f.spec("elsewhere", "named-spec"), f.spec("elsewhere", "unnamed-spec"), f.rule("elsewhere", "stand in the named spec")
	f.must(http.StatusOK, "POST", fmt.Sprintf("/api/v1/docs/%d/rules", named.ID), f.person, model.ArrangeRuleInput{Rule: inNamed}, nil)
	governs, below, wayBelow, amends := f.rule("elsewhere", "govern"), f.rule("elsewhere", "be refined"), f.rule("elsewhere", "be needed"), f.rule("elsewhere", "amend")
	f.link(governs, "refines", below)
	f.link(below, "specDependsOn", wayBelow)
	f.link(amends, "amends", below)
	inText, ofOurs, ours := f.rule("elsewhere", "be named"), f.rule("elsewhere", "carry ours"), f.rule("proj", "be ours")
	f.link(ours, "refines", ofOurs)
	above, beside, amended, other := f.rule("elsewhere", "refine the governing one"), f.rule("elsewhere", "be constrained"),
		f.rule("elsewhere", "be amended by the governing one"), f.rule("elsewhere", "be nobody's")
	f.link(above, "refines", governs)
	f.link(governs, "constrains", beside)
	f.link(governs, "amends", amended)
	f.must(http.StatusOK, "PATCH", "/api/v1/tasks/"+f.task, f.person,
		map[string]any{"body": "See " + named.Ref + " and " + inText + ".\n"}, nil)
	f.must(http.StatusCreated, "POST", "/api/v1/tasks/"+f.task+"/governed-by", f.person, model.GovernInput{Rule: governs}, nil)
	// An agent's own commit can name any rule in a Spec: trailer.
	cited := f.rule("elsewhere", "be cited by an agent")
	if _, _, err := f.st.RecordEvent(t.Context(), "cli", "cited", "task.governed", []byte(`{}`), func(tx *sql.Tx, eventID int64) error {
		var id int64
		if err := tx.QueryRow(`SELECT r.id FROM rules r JOIN rule_versions v ON v.rule_id = r.id WHERE v.heading = 'be cited by an agent'`).Scan(&id); err != nil {
			return err
		}
		return store.Govern(tx, f.task, id, "gate", false, eventID)
	}); err != nil {
		t.Fatal(err)
	}
	f.launch()

	for _, ref := range []string{governs, below, wayBelow, amends, inText, ofOurs, ours, inNamed} {
		f.open("/api/v1/rules/"+ref, "/api/v1/rules/"+ref+"/closure", "/api/v1/rules/"+ref+"/versions")
	}
	for _, ref := range []string{above, beside, amended, other, cited} {
		f.closed("/api/v1/rules/"+ref, "/api/v1/rules/"+ref+"/closure")
	}
	f.closed("/api/v1/rules/" + governs + "/threads")
	path := func(d model.Doc) string { return fmt.Sprintf("/api/v1/docs/%d", d.ID) }
	f.open(path(named), path(named)+"/versions", "/api/v1/docs/resolve?ref="+named.Ref, "/api/v1/docs/resolve?ref=named-spec")
	f.closed(path(unnamed), path(named)+"/notes", path(named)+"/threads")
	for _, ref := range []string{unnamed.Ref, "unnamed-spec"} {
		rr := doReq(t, f.h, "GET", "/api/v1/docs/resolve?ref="+ref, f.token, nil)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "outside project proj") {
			t.Errorf("resolve %s = %d %s, want 403", ref, rr.Code, rr.Body)
		}
	}
}

// TestRunResolvesInItsProject: a number that two projects use means the
// agent's own document, and what it cannot mean is not listed.
func TestRunResolvesInItsProject(t *testing.T) {
	t.Parallel()
	f := newRunReadsAPI(t, "")
	own := f.spec("proj", "007-same")
	f.spec("elsewhere", "007-same")
	f.launch()
	for _, ref := range []string{"007-same", own.Ref, fmt.Sprintf("%03d", own.Number), "docs/specs/007-same.md"} {
		var got model.Doc
		f.must(http.StatusOK, "GET", "/api/v1/docs/resolve?ref="+ref, f.token, nil, &got)
		if got.ID != own.ID {
			t.Errorf("%s = %+v, want document %d", ref, got, own.ID)
		}
	}
	rr := doReq(t, f.h, "GET", "/api/v1/docs/resolve?ref=nothing-like-it", f.token, nil)
	if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), "007") {
		t.Errorf("resolve = %d %s, want 404", rr.Code, rr.Body)
	}
}

// TestRunSeesSkillsForItsProject: an agent is offered the organization's
// skills, its project's, and those its task pins from elsewhere.
func TestRunSeesSkillsForItsProject(t *testing.T) {
	t.Parallel()
	f := newRunReadsAPI(t, "Handle the quokka.")
	hidden := ""
	for name, repo := range map[string]string{"org-quokka": "acme/skills", "our-quokka": "Sunstone/Proj",
		"their-quokka": "sunstone/elsewhere", "pinned-quokka": "sunstone/elsewhere"} {
		id, _, err := f.st.UpsertSkill(t.Context(), store.SkillUpsert{Qualifier: "p", Name: name, Description: "quokka", SourceRepo: repo,
			SourcePath: name, GitCommit: "x", ContentHash: "h-" + name, SkillMD: name, Frontmatter: json.RawMessage(`{}`), Archive: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		seedChunk(t, f.st, store.ChunkSubject{Kind: store.SubjectSkill, SkillID: id}, "Fix the thing. Handle the quokka.", nil)
		if name == "their-quokka" {
			hidden = name
		}
	}
	f.must(http.StatusOK, "PUT", "/api/v1/tasks/"+f.task+"/skills", f.person, map[string]any{"skills": []string{"pinned-quokka"}}, nil)
	other := f.runAPI.task("Other")
	f.launch()

	shown := func(method, path string, body any) {
		t.Helper()
		rr := doReq(t, f.h, method, path, f.token, body)
		for _, name := range []string{"org-quokka", "our-quokka", "pinned-quokka"} {
			if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), name) {
				t.Errorf("%s %s = %d %s, want %s in it", method, path, rr.Code, rr.Body, name)
			}
		}
		if strings.Contains(rr.Body.String(), hidden) {
			t.Errorf("%s %s = %s, want no skill of another project", method, path, rr.Body)
		}
	}
	shown("GET", "/api/v1/skills", nil)
	shown("GET", "/api/v1/search?q=quokka&kind=skill", nil)
	shown("GET", "/api/v1/tasks/"+f.task+"/brief", nil)
	shown("POST", "/api/v1/skills/recommend", map[string]any{"task_id": f.task})
	shown("POST", "/api/v1/skills/recommend", map[string]any{"text": "quokka"})
	f.open("/api/v1/skills/our-quokka", "/api/v1/skills/pinned-quokka/archive/h-pinned-quokka")
	f.closed("/api/v1/skills/their-quokka", "/api/v1/skills/p:their-quokka/archive/h-their-quokka")
	f.must(http.StatusForbidden, "POST", "/api/v1/skills/recommend", f.token, map[string]any{"task_id": other}, nil)
	if rr := doReq(t, f.h, "GET", "/api/v1/skills", f.person, nil); !strings.Contains(rr.Body.String(), hidden) {
		t.Errorf("skills of a person = %s, want all", rr.Body)
	}
}
