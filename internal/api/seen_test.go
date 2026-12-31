package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const seenPlanBody = "# A plan\n\nFirst.\n\n## Tasks\n\n### Task 1 — Do it\n\n```yaml\nkind: feature\n```\n\nDo it.\n"

// wantStale fails unless rr refuses an act because what changed after it was
// read (WL-REQ-1925, WL-REQ-124).
func wantStale(t *testing.T, name string, rr *httptest.ResponseRecorder, what, sentence string) {
	t.Helper()
	if rr.Code != http.StatusConflict {
		t.Errorf("%s = %d, want 409; body %s", name, rr.Code, rr.Body)
		return
	}
	var got model.ErrorResponse
	decodeInto(t, rr, &got)
	if got.Changed != what || got.Error != sentence {
		t.Errorf("%s answers %+v, want %q changed and %q", name, got, what, sentence)
	}
}

func wantOK(t *testing.T, name string, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Errorf("%s = %d, want 200; body %s", name, rr.Code, rr.Body)
	}
}

// TestAcceptWhatThePageShowed reads the page of a rule, a draft spec, a plan and
// a spec's revision, changes each behind it, and accepts with what the page gave.
func TestAcceptWhatThePageShowed(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "a", Body: ruleDocV1})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "plan", Slug: "p", Body: seenPlanBody})
	do := func(method, path string, body any) {
		t.Helper()
		if rr := doReq(t, h, method, path, token, body); rr.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, body %s", method, path, rr.Code, rr.Body)
		}
	}
	read := func(kind string) model.DocPage { return readDocPage(t, h, token, "/projects/"+projID+"/"+kind+"/1") }
	asRead := func(p model.DocPage) model.AcceptDocInput {
		if p.Accept == nil {
			return model.AcceptDocInput{Version: p.Version}
		}
		return model.AcceptDocInput{Version: p.Version, SHA256: p.Accept.SHA256}
	}
	accept := func(id int64, suffix string, in any) *httptest.ResponseRecorder {
		return doReq(t, h, http.MethodPost, docPath(id, suffix), token, in)
	}

	// A plan, edited, and then edited and accepted by someone else.
	old := read("plan")
	do(http.MethodPut, docPath(plan.ID, "/body"), model.UpdateDocBodyInput{Body: model.Markdown(strings.Replace(seenPlanBody, "First.", "Second.", 1))})
	refused := "nothing was accepted, because someone changed WL-PLAN-1 after you read it"
	wantStale(t, "accept of an edited plan", accept(plan.ID, "/accept", asRead(old)), "WL-PLAN-1", refused)
	if p := read("plan"); p.Status != "draft" {
		t.Errorf("the refused plan is %s", p.Status)
	}
	wantOK(t, "accept of the plan as it is", accept(plan.ID, "/accept", asRead(read("plan"))))
	wantStale(t, "accept of a plan edited and accepted", accept(plan.ID, "/accept", asRead(old)), "WL-PLAN-1", refused)
	wantOK(t, "a second accept of the same text", accept(plan.ID, "/accept", asRead(read("plan"))))

	// A draft spec keeps its version while a rule of it is rewritten.
	old = read("spec")
	do(http.MethodPut, "/api/v1/rules/WL-REQ-2", model.EditRuleInput{Heading: "Second", Body: "Another text."})
	if now := read("spec"); now.Version != old.Version || now.Accept.SHA256 == old.Accept.SHA256 {
		t.Errorf("a rule edit took the page from version %d to %d and its hash from %s to %s", old.Version, now.Version, old.Accept.SHA256, now.Accept.SHA256)
	}
	refused = "nothing was accepted, because someone changed WL-SPEC-1 after you read it"
	wantStale(t, "accept of a spec with another rule text", accept(spec.ID, "/accept", asRead(old)), "WL-SPEC-1", refused)
	if p := read("spec"); p.Status != "draft" {
		t.Errorf("the refused spec is %s", p.Status)
	}
	wantOK(t, "accept of the spec as it is", accept(spec.ID, "/accept", asRead(read("spec"))))

	// A rule's draft, rewritten in place.
	rule := func() model.RuleDetail {
		t.Helper()
		var d model.RuleDetail
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-1", token, nil), &d)
		return d
	}
	do(http.MethodPut, "/api/v1/rules/WL-REQ-1", model.EditRuleInput{Heading: "First", Body: "Read."})
	shown := rule()
	do(http.MethodPut, "/api/v1/rules/WL-REQ-1", model.EditRuleInput{Heading: "First", Body: "Not read."})
	acceptRule := func(d model.RuleDetail, substantive bool) *httptest.ResponseRecorder {
		if d.Accept == nil {
			t.Fatalf("no Accept on %+v", d)
		}
		return doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/accept", token,
			model.AcceptRuleInput{Substantive: substantive, Version: d.Version, SHA256: d.Accept.SHA256})
	}
	for _, substantive := range []bool{true, false} {
		wantStale(t, fmt.Sprintf("accept of a rewritten rule, substantive %t", substantive), acceptRule(shown, substantive),
			"WL-REQ-1", "nothing was accepted, because someone changed WL-REQ-1 after you read it")
	}
	if d := rule(); d.Status != "draft" || d.Version != shown.Version {
		t.Errorf("the refused rule is %s v%d", d.Status, d.Version)
	}
	wantOK(t, "accept of the rule as it is", acceptRule(rule(), false))

	// A revision, edited beneath its page and then discarded.
	do(http.MethodPost, docPath(spec.ID, "/revise"), nil)
	revised := func(text string) {
		do(http.MethodPut, docPath(spec.ID, "/revision"), model.UpdateDocBodyInput{Body: model.Markdown(strings.Replace(string(read("spec").Body), "Intro.", text, 1))})
	}
	revised("One intro.")
	old = read("spec")
	if old.Candidate == nil {
		t.Fatal("no candidate on the page")
	}
	candidate := func(p model.DocPage) model.AcceptDocInput {
		return model.AcceptDocInput{Version: p.Version, SHA256: p.Candidate.Accept.SHA256}
	}
	revised("Another intro.")
	wantStale(t, "accept of an edited revision", accept(spec.ID, "/revision/accept", candidate(old)), "WL-SPEC-1", refused)
	if p := read("spec"); p.Candidate == nil || p.Version != old.Version {
		t.Errorf("after the refusal the spec is at version %d with candidate %+v", p.Version, p.Candidate)
	}
	wantOK(t, "accept of the revision as it is", accept(spec.ID, "/revision/accept", candidate(read("spec"))))
	wantStale(t, "accept of a revision that has landed", accept(spec.ID, "/revision/accept", candidate(old)), "WL-SPEC-1",
		"nothing was accepted, because someone accepted or discarded the change to WL-SPEC-1 after you read it")
}

// TestAcceptNamesTheNewerDrafts: accepting a draft spec or landing a revision
// accepts the newer drafts of the rules it arranges too (WL-REQ-1296). The page
// names them, and an accept is refused when one was added or changed since.
func TestAcceptNamesTheNewerDrafts(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	must := func(method, path string, body any) {
		t.Helper()
		if rr := doReq(t, h, method, path, token, body); rr.Code/100 != 2 {
			t.Fatalf("%s %s = %d, body %s", method, path, rr.Code, rr.Body)
		}
	}
	draft := func(rule, text string) {
		t.Helper()
		must(http.MethodPut, "/api/v1/rules/"+rule, model.EditRuleInput{Heading: "First", Body: model.Markdown(text)})
	}
	shared := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "a", Body: ruleDocV1})
	must(http.MethodPost, docPath(shared.ID, "/accept"), nil)
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "b", Body: "# B\n\nIntro.\n\n## 1. Its own {#sec-1}\n\nY.\n"})
	must(http.MethodPost, docPath(spec.ID, "/rules"), model.ArrangeRuleInput{Rule: "WL-REQ-1"})

	read := func(n int) model.DocPage {
		return readDocPage(t, h, token, fmt.Sprintf("/projects/%s/spec/%d", projID, n))
	}
	accept := func(id int64, suffix string, version int, a *model.DocAccept) *httptest.ResponseRecorder {
		return doReq(t, h, http.MethodPost, docPath(id, suffix), token, model.AcceptDocInput{Version: version, SHA256: a.SHA256})
	}
	names := func(name string, a *model.DocAccept, want ...string) {
		t.Helper()
		if a == nil || !a.Allowed || !slices.Equal(a.Drafts, want) {
			t.Fatalf("%s: Accept is %+v, want it to name %v", name, a, want)
		}
	}
	rule := func(want string) {
		t.Helper()
		var d model.RuleDetail
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-1", token, nil), &d)
		if got := fmt.Sprintf("%s v%d", d.Status, d.Version); got != want {
			t.Errorf("WL-REQ-1 is %s, want %s", got, want)
		}
	}

	// A draft spec
	old := read(2)
	names("no newer draft", old.Accept)
	if old.Accept.SHA256 != store.TextSHA256(string(old.Body)) {
		t.Error("without newer drafts the hash is not of the text the page shows")
	}
	refused := "nothing was accepted, because someone changed WL-SPEC-2 after you read it"
	draft("WL-REQ-1", "Newer.")
	wantStale(t, "accept with a draft added since", accept(spec.ID, "/accept", old.Version, old.Accept), "WL-SPEC-2", refused)
	old = read(2)
	names("a newer draft", old.Accept, "WL-REQ-1")
	draft("WL-REQ-1", "Newer still.")
	wantStale(t, "accept with a draft changed since", accept(spec.ID, "/accept", old.Version, old.Accept), "WL-SPEC-2", refused)
	rule("draft v2")
	now := read(2)
	if now.Status != "draft" {
		t.Errorf("the refused spec is %s", now.Status)
	}
	wantOK(t, "accept of the spec as it is", accept(spec.ID, "/accept", now.Version, now.Accept))
	rule("accepted v2")

	// A revision of an accepted spec
	must(http.MethodPost, docPath(shared.ID, "/revise"), nil)
	old = read(1)
	names("a revision without newer drafts", &old.Candidate.Accept)
	refused = "nothing was accepted, because someone changed WL-SPEC-1 after you read it"
	draft("WL-REQ-1", "Third.")
	wantStale(t, "landing with a draft added since", accept(shared.ID, "/revision/accept", old.Version, &old.Candidate.Accept), "WL-SPEC-1", refused)
	old = read(1)
	names("a revision with a newer draft", &old.Candidate.Accept, "WL-REQ-1")
	draft("WL-REQ-1", "Third, again.")
	wantStale(t, "landing with a draft changed since", accept(shared.ID, "/revision/accept", old.Version, &old.Candidate.Accept), "WL-SPEC-1", refused)
	rule("draft v3")
	now = read(1)
	wantOK(t, "accept of the revision as it is", accept(shared.ID, "/revision/accept", now.Version, &now.Candidate.Accept))
	rule("accepted v3")
}

// TestDecideWhatThePageShowed: a verdict is about the commit or the text the
// row had when it was read.
func TestDecideWhatThePageShowed(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	ada := humanToken(t, st, "ada", "adal", []string{"user"})
	seedAwaitingPRApproval(t, st, "acme/site#7", "Another commit")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "plan", Slug: "p", Body: seenPlanBody})
	setReviewers(t, h, token, doc.ID, []string{"ada"})
	wantOK(t, "request approval", doReq(t, h, http.MethodPost, docPath(doc.ID, "/request-approval"), token, nil))

	row := func(entity string) model.AwaitingApproval {
		t.Helper()
		var list model.ApprovalListResponse
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/approvals", ada, nil), &list)
		for _, a := range list.Approvals {
			if a.EntityID == entity {
				var one model.ApprovalDetail
				decodeInto(t, doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/approvals/%d", a.ID), ada, nil), &one)
				if one.TextSHA256 != a.TextSHA256 || (a.TextSHA256 != "") != (a.EntityKind == "doc") {
					t.Errorf("%s: text %q in the list, %q on its page", entity, a.TextSHA256, one.TextSHA256)
				}
				return a
			}
		}
		t.Fatalf("no approval of %s among %+v", entity, list.Approvals)
		return model.AwaitingApproval{}
	}
	decide := func(a model.AwaitingApproval, verdict string) *httptest.ResponseRecorder {
		return doReq(t, h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", a.ID), ada,
			model.DecideApprovalInput{Verdict: verdict, Note: "read it", Revision: a.SubjectRevision, TextSHA256: a.TextSHA256})
	}
	docID := store.DocEntityID(doc.ID)
	oldPR, oldDoc := row("acme/site#7"), row(docID)
	seedEvent(t, st, "new-commit", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.DesignateRevision(tx, st.Now(), "pr", "acme/site#7", "a-new-commit")
		return err
	})
	wantOK(t, "edit the plan", doReq(t, h, http.MethodPut, docPath(doc.ID, "/body"), token,
		model.UpdateDocBodyInput{Body: model.Markdown(strings.Replace(seenPlanBody, "First.", "Second.", 1))}))
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		wantStale(t, verdict+" a pull request with new commits", decide(oldPR, verdict), "acme/site#7",
			"nothing was decided, because acme/site#7 got new commits after you read it")
		wantStale(t, verdict+" an edited plan", decide(oldDoc, verdict), doc.FormatRef(),
			"nothing was decided, because someone changed "+doc.FormatRef()+" after you read it")
	}
	for _, a := range []model.AwaitingApproval{oldPR, oldDoc} {
		if got := approvalState(t, st, a.ID); got != "awaiting" {
			t.Errorf("after the refusals %s is %s", a.EntityID, got)
		}
	}
	wantOK(t, "approve the new commit", decide(row("acme/site#7"), "approve"))
	wantOK(t, "approve the new text", decide(row(docID), "approve"))
	body := doReq(t, admin, http.MethodGet, "/metrics", "", nil).Body.String()
	if want := `worklode_approval_decisions_total{decision="approve",outcome="conflict"} 2`; !strings.Contains(body, want) {
		t.Errorf("metrics lack %s", want)
	}
}

// TestDecideKnowsTheEarlierDecision: a reviewer whose page does not show what
// another one has decided meanwhile is told, and replaces nothing. One who has
// seen it may still change it, and a caller who does not say what it saw is not
// checked.
func TestDecideKnowsTheEarlierDecision(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")
	tokens := map[string]string{}
	for id, name := range map[string]string{"ada": "Ada Lovelace", "bob": "Bob Bobson"} {
		if err := st.UpsertHumanActor(t.Context(), id, name, false, "", "", []string{"user"}); err != nil {
			t.Fatal(err)
		}
		token, err := st.CreateToken(t.Context(), id, "test token", nil)
		if err != nil {
			t.Fatal(err)
		}
		tokens[id] = token
	}
	owner := humanToken(t, st, "owner", "", []string{"user"})
	n := 0
	open := func(kind string) (id int64, ref string) {
		t.Helper()
		n++
		entity, revision := "", "1"
		switch kind {
		case "pr":
			ref = fmt.Sprintf("acme/site#%d", n)
			return seedAwaitingPRApproval(t, st, ref, "A change").ID, ref
		case "doc":
			doc := createDocViaAPI(t, h, owner, model.CreateDocInput{Project: "proj", Kind: "plan", Slug: fmt.Sprintf("p%d", n), Body: seenPlanBody})
			entity, ref = store.DocEntityID(doc.ID), doc.FormatRef()
		case "task":
			ref = createTaskViaAPI(t, h, owner, map[string]any{"project": "proj", "title": "Do it", "priority": "medium", "kind": "chore"})["id"].(string)
			entity, revision = ref, "2026-10-01T09:00:00Z"
		}
		seedEvent(t, st, "ask-"+entity, func(tx *sql.Tx, _ int64) error {
			if _, err := store.InsertAwaitingApproval(tx, st.Now(), kind, entity, revision, "", nil, nil, nil); err != nil {
				return err
			}
			a, err := store.OpenApprovalForLane(tx, kind, entity, "")
			if err == nil {
				id = a.ID
			}
			return err
		})
		return id, ref
	}
	read := func(id int64) model.ApprovalDetail {
		t.Helper()
		var d model.ApprovalDetail
		decodeInto(t, doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/approvals/%d", id), tokens["ada"], nil), &d)
		return d
	}
	decide := func(who string, id int64, in model.DecideApprovalInput) *httptest.ResponseRecorder {
		return doReq(t, h, http.MethodPost, fmt.Sprintf("/api/v1/approvals/%d/decide", id), tokens[who], in)
	}
	note := func(id int64) string {
		if d := read(id); d.DecisionNote != nil {
			return *d.DecisionNote
		}
		return ""
	}

	// stood is the decision an answer says is recorded
	stood := func(rr *httptest.ResponseRecorder) string {
		var a model.Approval
		if err := json.Unmarshal(rr.Body.Bytes(), &a); err != nil || a.ResolvedAt == nil || a.ResolvingActor == nil {
			return "none"
		}
		said := ""
		if a.DecisionNote != nil {
			said = *a.DecisionNote
		}
		return fmt.Sprint(a.ID, a.State, *a.ResolvingActor, said, a.ResolvedAt.UTC().Truncate(time.Millisecond))
	}

	recorded := 0
	for _, kind := range []string{"doc", "task", "pr"} {
		for _, first := range []struct{ verdict, note, says, own string }{
			{"request_changes", "Cite the\nsource.", "Bob Bobson asked for changes to %s after you read it: “Cite the source.”", "you already asked for changes to %s: “Cite the source.”"},
			{"reject", "Out of scope.", "Bob Bobson rejected %s after you read it: “Out of scope.”", "you already rejected %s: “Out of scope.”"},
			{"approve", "", "Bob Bobson approved %s after you read it", "you already approved %s"},
		} {
			id, ref := open(kind)
			old := read(id).DecisionSHA256
			if old == "" {
				t.Errorf("an open review of a %s says nothing of its decision", kind)
			}
			was := decide("bob", id, model.DecideApprovalInput{Verdict: first.verdict, Note: first.note, DecisionSHA256: old})
			wantOK(t, "the first decision", was)
			recorded++

			// Bob sends it again, because the answer got lost: it is done, once.
			// What he sends besides it is another decision than his own.
			again := decide("bob", id, model.DecideApprovalInput{Verdict: first.verdict, Note: first.note + "\n", DecisionSHA256: old, Revision: "older"})
			if again.Code != http.StatusOK || stood(again) != stood(was) {
				t.Errorf("%s of a %s sent again = %d %s, want 200 %s", first.verdict, kind, again.Code, again.Body, was.Body)
			}
			for _, verdict := range []string{"approve", "request_changes", "reject"} {
				wantStale(t, fmt.Sprintf("the decider's own %s after %s of a %s", verdict, first.verdict, kind),
					decide("bob", id, model.DecideApprovalInput{Verdict: verdict, Note: "Another one.", DecisionSHA256: old}),
					ref, "nothing was recorded, because "+fmt.Sprintf(first.own, ref))
			}
			for _, verdict := range []string{"approve", "request_changes", "reject"} {
				wantStale(t, fmt.Sprintf("%s after %s of a %s", verdict, first.verdict, kind),
					decide("ada", id, model.DecideApprovalInput{Verdict: verdict, Note: "Mine.", DecisionSHA256: old}),
					ref, "nothing was recorded, because "+fmt.Sprintf(first.says, ref))
			}
			if got := note(id); got != first.note {
				t.Errorf("after the refusals the %s says %q, want %q", kind, got, first.note)
			}
			if first.verdict != "request_changes" {
				continue
			}
			wantOK(t, "a decision over one that was read", decide("ada", id, model.DecideApprovalInput{Verdict: "request_changes", Note: "Mine.", DecisionSHA256: read(id).DecisionSHA256}))
			wantOK(t, "a decision that names nothing", decide("bob", id, model.DecideApprovalInput{Verdict: "request_changes", Note: "No, mine."}))
			recorded += 2
			if got := note(id); got != "No, mine." {
				t.Errorf("the %s says %q", kind, got)
			}
		}
	}

	if got := storeEventsOfType(t, st, "approval.decided", recorded); len(got) != recorded {
		t.Errorf("%d decisions left %d events", recorded, len(got))
	}

	// Two at once: one is recorded, and the other hears of it
	id, _ := open("pr")
	old := read(id).DecisionSHA256
	answers := map[string]*httptest.ResponseRecorder{"ada": nil, "bob": nil}
	var mu sync.Mutex
	var both sync.WaitGroup
	for who := range tokens {
		both.Go(func() {
			rr := decide(who, id, model.DecideApprovalInput{Verdict: "request_changes", Note: who, DecisionSHA256: old})
			mu.Lock()
			defer mu.Unlock()
			answers[who] = rr
		})
	}
	both.Wait()
	winner, loser := "ada", "bob"
	if answers["bob"].Code == http.StatusOK {
		winner, loser = loser, winner
	}
	if w, l := answers[winner].Code, answers[loser].Code; w != http.StatusOK || l != http.StatusConflict {
		t.Errorf("two at once answer %d and %d, want 200 and 409", w, l)
	}
	if got := note(id); got != winner {
		t.Errorf("after two at once the review says %q, want the recorded %q", got, winner)
	}
}

// TestAnswerAndPublishWhatThePageShowed: an answer is to the question as read,
// and a publish is of the task, or the plan's draft tasks, as the page showed
// them.
func TestAnswerAndPublishWhatThePageShowed(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	projID := seedProjectWithKey(t, st, "WL")
	session := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "dana", "name": "Dana", "groups": []string{"user"}, "githubUsername": "danah",
	})
	token, err := st.CreateToken(t.Context(), "dana", "test token", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/projects/"+projID+"/participants", token, map[string]any{"actor": "dana", "role": "editor"}); rr.Code != http.StatusCreated {
		t.Fatalf("add dana to the crew = %d, body %s", rr.Code, rr.Body)
	}
	create := func(kind, title string, draft bool) string {
		t.Helper()
		return createTaskViaAPI(t, h, token, map[string]any{"project": projID, "title": title, "priority": "medium", "kind": kind, "draft": draft})["id"].(string)
	}
	task := create("decision", "Which way", false)
	if rr := doReq(t, h, http.MethodPost, "/api/v1/tasks/"+task+"/decisions", token, poseBody("q1", "yes_no")); rr.Code != http.StatusCreated {
		t.Fatalf("pose = %d, body %s", rr.Code, rr.Body)
	}
	question := func() model.ProjectDecision {
		t.Helper()
		var ds []model.ProjectDecision
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/projects/"+projID+"/decisions", token, nil), &ds)
		if len(ds) != 1 {
			t.Fatalf("decisions = %+v", ds)
		}
		return ds[0]
	}
	answer := func(sha string) *httptest.ResponseRecorder {
		return doReq(t, h, http.MethodPost, "/api/v1/tasks/"+task+"/decisions/q1/decide", token, map[string]any{"value": "yes", "sha256": sha})
	}
	old := question().SHA256
	wantOK(t, "reword the question", doReq(t, h, http.MethodPatch, "/api/v1/tasks/"+task+"/decisions/q1", token, model.DecisionInput{Question: "The other way?"}))
	wantStale(t, "answer to a reworded question", answer(old), "the question",
		"nothing was recorded, because someone changed the question after you read it")
	if d := question(); d.Answer != nil {
		t.Errorf("the refused answer was recorded: %+v", d)
	}
	wantOK(t, "answer to the question as it is", answer(question().SHA256))

	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "plan", Slug: "p", Body: seenPlanBody})
	draft := func(title string) string {
		t.Helper()
		id := create("chore", title, true)
		wantOK(t, "link "+id, doReq(t, h, http.MethodPatch, "/api/v1/tasks/"+id, token, map[string]any{"plan": "p"}))
		return id
	}
	one := draft("One")
	publish := func(in model.TaskPublishInput) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return jsonPost(t, h, "/api/v1/projects/"+projID+"/tasks/publish", session, string(body))
	}
	edit := func(id string, fields map[string]any) {
		t.Helper()
		wantOK(t, "edit "+id, doReq(t, h, http.MethodPatch, "/api/v1/tasks/"+id, token, fields))
	}
	wantDraft := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if state := taskPageOf(t, h, token, id).State; state != "draft" {
				t.Errorf("after the refusal %s is %s", id, state)
			}
		}
	}

	// A task's own page shows its title and its body.
	asRead := func(id string) model.TaskPublishInput {
		return model.TaskPublishInput{Task: id, SHA256: taskPageOf(t, h, token, id).TextSHA256}
	}
	alone := create("chore", "Alone", true)
	for _, fields := range []map[string]any{{"title": "Not alone"}, {"body": "Do something else."}} {
		shown := asRead(alone)
		edit(alone, fields)
		wantStale(t, fmt.Sprintf("publish of a task changed to %v", fields), publish(shown), alone,
			"nothing was published, because someone changed "+alone+" after you read it")
	}
	wantDraft(alone)
	shown := asRead(alone)
	wantOK(t, "publish the task as it is", publish(shown))
	wantStale(t, "publish of a task someone published", publish(shown), alone, "nothing was published, because "+alone+" is ready, not draft")

	// The plan's page lists its draft tasks by id and title.
	listed := func(titles ...string) model.TaskPublishInput {
		t.Helper()
		p := readDocPage(t, h, token, "/projects/"+projID+"/plan/1").Publish
		if p == nil {
			t.Fatal("the plan's page offers no publish")
		}
		var got []string
		for _, task := range p.Tasks {
			got = append(got, task.Title)
		}
		if !slices.Equal(got, titles) {
			t.Errorf("the plan's page lists %v, want %v", got, titles)
		}
		return model.TaskPublishInput{Plan: plan.ID, SHA256: p.SHA256}
	}
	const planChanged = "nothing was published, because the draft tasks of WL-PLAN-1 changed after you read them"
	old1 := listed("One")
	two := draft("Two")
	wantStale(t, "publish with a new draft task", publish(old1), "WL-PLAN-1", planChanged)
	old2 := listed("One", "Two")
	edit(two, map[string]any{"title": "Two more"})
	wantStale(t, "publish with one of two retitled", publish(old2), "WL-PLAN-1", planChanged)
	wantDraft(one, two)
	now := listed("One", "Two more")
	wantOK(t, "publish "+one+" and "+two, publish(now))
	wantStale(t, "publish of tasks someone published", publish(now), "WL-PLAN-1", planChanged)
}

// decision is a decide body that says what its sender was shown of the row.
func decision(verdict, note string, a model.Approval) model.DecideApprovalInput {
	return model.DecideApprovalInput{Verdict: verdict, Note: note, Revision: a.SubjectRevision, DecisionSHA256: a.DecisionSHA256}
}

// sameAnswer checks that the answer to a decision sent again is the first one.
func sameAnswer(t *testing.T, name string, again, first *httptest.ResponseRecorder) {
	t.Helper()
	wantOK(t, name, again)
	var a, b model.DecideApprovalResponse
	decodeInto(t, first, &a)
	decodeInto(t, again, &b)
	for _, r := range []*model.DecideApprovalResponse{&a, &b} {
		if r.ResolvedAt != nil {
			at := r.ResolvedAt.UTC().Truncate(time.Millisecond)
			r.ResolvedAt = &at
		}
		r.CreatedAt = r.CreatedAt.UTC().Truncate(time.Millisecond)
	}
	if got, want := fmt.Sprintf("%+v", mustJSON(t, b)), fmt.Sprintf("%+v", mustJSON(t, a)); got != want {
		t.Errorf("%s answers\n%s\nwant the first answer\n%s", name, got, want)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSignOffKnowsTheEarlierDecision: two people hold the role a deliverable's
// sign-off asks for. Whoever decides from a page that is older than the other's
// decision hears of that one, and it stays (WL-REQ-1925).
func TestSignOffKnowsTheEarlierDecision(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	e := newSignoffEnvOn(t, st, h, token)
	ana, ann := e.person["analysis-reviewers"], humanToken(t, st, "ann", "annh", []string{"user", "analysis-reviewers"})
	if err := st.UpsertHumanActor(t.Context(), "ana", "Ana Lund", false, "anah", "", []string{"user", "analysis-reviewers"}); err != nil {
		t.Fatal(err)
	}
	e.enter("research")
	e.submit(dataset, "d1")
	version, recorded := 0, 0
	for _, first := range []struct{ verdict, note, says, own string }{
		{"request_changes", "Cite the\nsource.", "asked for changes to Reproducible analysis%s: “Cite the source.”", ""},
		{"reject", "Out of scope.", "rejected Reproducible analysis%s: “Out of scope.”", ""},
		{"approve", "", "approved Reproducible analysis%s", ""},
	} {
		version++
		e.submit(analysis, commit(version))
		read := e.row(analysis, "analysis/peer", fmt.Sprint("v", version))

		// Every place that gives the sign-off for deciding says what stands on it.
		var page model.ApprovalDetail
		e.want(http.StatusOK, "GET", fmt.Sprintf("/api/v1/approvals/%d", read.ID), ana, nil, &page)
		var stage model.ProjectStage
		e.want(http.StatusOK, "GET", "/api/v1/projects/heat/stage", ana, nil, &stage)
		places := map[string]string{"list": read.DecisionSHA256, "page": page.DecisionSHA256}
		for name, g := range map[string]model.PublishGate{"gate": e.gate(analysis, ""), "stage": stage.Deliverables[slices.IndexFunc(stage.Deliverables,
			func(g model.PublishGate) bool { return g.Name == analysis })]} {
			for _, a := range g.SignOffs {
				if a.ID == read.ID {
					places[name] = a.DecisionSHA256
				}
			}
		}
		if len(places) != 4 {
			t.Fatalf("the sign-off is only in %v", places)
		}
		for name, sha := range places {
			if sha == "" || sha != read.DecisionSHA256 {
				t.Errorf("the %s says %q stands on an open sign-off, the list %q", name, sha, read.DecisionSHA256)
			}
		}

		decide := func(who string, in model.DecideApprovalInput) *httptest.ResponseRecorder {
			return doReq(t, h, "POST", decidePath(read.ID), who, in)
		}
		was := decide(ana, decision(first.verdict, first.note, read.Approval))
		wantOK(t, "the first decision", was)
		recorded++
		stands := e.row(analysis, "analysis/peer", read.SubjectRevision)
		if open := first.verdict == "request_changes"; open != (stands.DecisionSHA256 != "") || stands.DecisionSHA256 == read.DecisionSHA256 {
			t.Errorf("after %s the row says %q stands", first.verdict, stands.DecisionSHA256)
		}
		sameAnswer(t, first.verdict+" sent again", decide(ana, decision(first.verdict, first.note, read.Approval)), was)
		for _, verdict := range []string{"approve", "request_changes", "reject"} {
			wantStale(t, verdict+" after "+first.verdict, decide(ann, decision(verdict, "Mine.", read.Approval)), e.id[analysis],
				"nothing was recorded, because Ana Lund "+fmt.Sprintf(first.says, " after you read it"))
			wantStale(t, "the decider's own "+verdict+" after "+first.verdict, decide(ana, decision(verdict, "Another one.", read.Approval)), e.id[analysis],
				"nothing was recorded, because you already "+fmt.Sprintf(first.says, ""))
		}
		if now := e.row(analysis, "analysis/peer", read.SubjectRevision); !sameRow(now, stands) || *now.ResolvingActor != "ana" {
			t.Errorf("after the refusals the row is %+v, want %+v", now, stands)
		}
		if first.verdict != "request_changes" {
			continue
		}
		wantOK(t, "a decision over one that was read", decide(ann, decision("request_changes", "Mine.", stands.Approval)))
		wantOK(t, "a decision that names none", decide(ana, model.DecideApprovalInput{Verdict: "request_changes", Note: "No, mine.", Revision: read.SubjectRevision}))
		recorded += 2
	}
	if got := storeEventsOfType(t, st, "approval.decided", recorded); len(got) != recorded {
		t.Errorf("%d decisions left %d events", recorded, len(got))
	}

	// The new version asks again, and that is what somebody hears who still has
	// the decision on the one before in front of them.
	e.submit(analysis, commit(98))
	read := e.row(analysis, "analysis/peer", "v4")
	wantOK(t, "changes", doReq(t, h, "POST", decidePath(read.ID), ana, decision("request_changes", "Cite it.", read.Approval)))
	read = e.row(analysis, "analysis/peer", "v4")
	e.submit(analysis, commit(99))
	wantStale(t, "a decision on the version before", doReq(t, h, "POST", decidePath(read.ID), ann, decision("approve", "", read.Approval)), e.id[analysis],
		"nothing was decided, because the version under review changed after you read it")

	metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_approval_decisions_total{decision="approve",outcome="repeated"} 1`,
		`worklode_approval_decisions_total{decision="reject",outcome="repeated"} 1`,
		`worklode_approval_decisions_total{decision="approve",outcome="conflict"} 7`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestImpactAnswerKnowsTheEarlierOne: two people may answer whether an approval
// still holds. The second hears of the first answer, and the first one's own
// answer sent again opens no sign-off a second time (WL-REQ-1925).
func TestImpactAnswerKnowsTheEarlierOne(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	e := newSignoffEnvOn(t, st, h, token)
	if err := st.UpsertHumanActor(t.Context(), "sol", "Sol Berg", false, "solh", "", []string{"user", "science-leads"}); err != nil {
		t.Fatal(err)
	}
	sol, dora := e.person["science-leads"], e.person["domain-experts"]
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")
	e.signOff(methodology, "v1")
	for i, tc := range []struct{ verdict, note, says string }{
		{"approve", "", "said%s that the approval of Methodology still holds"},
		{"request_changes", "The dams changed.", "said%s that the approval of Methodology no longer holds: “The dams changed.”"},
	} {
		e.submit(analysis, commit(i+2))
		e.explain(e.impact(methodology, "awaiting")[0].ID)
		read := e.impact(methodology, "awaiting")[0]
		if g := e.gate(methodology, ""); len(g.Impact) != 1 || g.Impact[0].DecisionSHA256 != read.DecisionSHA256 || read.DecisionSHA256 == "" {
			t.Fatalf("the gate gives %+v, the list %q", g.Impact, read.DecisionSHA256)
		}
		answer := func(who, verdict, note string) *httptest.ResponseRecorder {
			in := decision(verdict, note, read.Approval)
			in.NoteSHA256 = read.NoteSHA256
			return doReq(t, h, "POST", decidePath(read.ID), who, in)
		}
		was := answer(sol, tc.verdict, tc.note)
		wantOK(t, "the first answer", was)
		if tc.verdict == "request_changes" {
			// What it opened is signed off again meanwhile, and stays so.
			e.signOff(methodology, "v1")
		}
		before := e.rows(methodology)
		sameAnswer(t, tc.verdict+" sent again", answer(sol, tc.verdict, tc.note), was)
		for _, verdict := range []string{"approve", "request_changes"} {
			wantStale(t, verdict+" after "+tc.verdict, answer(dora, verdict, "Mine."), e.id[methodology],
				"nothing was recorded, because Sol Berg "+fmt.Sprintf(tc.says, " after you read it"))
			wantStale(t, "the same person's "+verdict+" after "+tc.verdict, answer(sol, verdict, "Another one."), e.id[methodology],
				"nothing was recorded, because you already "+fmt.Sprintf(tc.says, ""))
		}
		if after := e.rows(methodology); !slices.EqualFunc(after, before, sameRow) {
			t.Errorf("after the refusals: %+v, want %+v", after, before)
		}
	}
	// Three sign-offs, an answer, another, and the two it opened again.
	if got := storeEventsOfType(t, st, "approval.decided", 7); len(got) != 7 {
		t.Errorf("7 decisions left %d events", len(got))
	}
}

// TestEditorialSignOffKnowsTheEarlierDecision: two Editors hold the role an
// idea's sign-off asks for. The second one's decision never replaces the first
// unseen, and an answer that got lost can be asked for again: the approval that
// made the project names it once more, and makes no second one (WL-REQ-1925).
func TestEditorialSignOffKnowsTheEarlierDecision(t *testing.T) {
	t.Parallel()
	it := newIntakeTest(t)
	if err := it.st.UpsertHumanActor(t.Context(), "edda", "Edda Moe", false, "", "", []string{"editors"}); err != nil {
		t.Fatal(err)
	}
	decide := func(who string, a model.Approval, verdict, note string) *httptest.ResponseRecorder {
		t.Helper()
		return it.do(who, "POST", decidePath(a.ID), decision(verdict, note, a))
	}

	c := it.editorial("RIVERS")
	id, read := c.Task.ID, it.signOff(c, "editor")
	if d := approvalPage(t, it.h, "", read.ID); read.DecisionSHA256 == "" || d.DecisionSHA256 != read.DecisionSHA256 {
		t.Fatalf("the idea gives %q and the approval %q", read.DecisionSHA256, d.DecisionSHA256)
	}
	was := decide("edda", read, "request_changes", "Name the rivers.")
	wantOK(t, "the first decision", was)
	stands := it.get(id)
	sameAnswer(t, "changes asked for again", decide("edda", read, "request_changes", "Name the rivers."), was)
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		wantStale(t, verdict+" by the other Editor", decide("both", read, verdict, "Mine."), id,
			"nothing was recorded, because Edda Moe asked for changes to the idea “Rivers” after you read it: “Name the rivers.”")
		wantStale(t, "another "+verdict+" by the same Editor", decide("edda", read, verdict, "Another one."), id,
			"nothing was recorded, because you already asked for changes to the idea “Rivers”: “Name the rivers.”")
	}
	if now := it.get(id); mustJSON(t, now) != mustJSON(t, stands) {
		t.Errorf("after the refusals the idea is\n%+v\nwant\n%+v", now, stands)
	}

	// Another idea goes through, and each approval is sent twice.
	c = it.editorial("DAMS")
	editor, lead := it.signOff(c, "editor"), it.signOff(c, "science-lead")
	first := decide("edda", editor, "approve", "")
	wantOK(t, "the Editor's approval", first)
	last := decide("sig", lead, "approve", "Good.")
	wantOK(t, "the last approval", last)
	var out model.DecideApprovalResponse
	if decodeInto(t, last, &out); out.PromotedTo != "dams" {
		t.Fatalf("promoted to %q", out.PromotedTo)
	}
	for range 2 {
		sameAnswer(t, "the approval that made the project", decide("sig", lead, "approve", "Good."), last)
		sameAnswer(t, "the approval before it", decide("edda", editor, "approve", ""), first)
	}
	wantStale(t, "the other Editor's approval", decide("both", editor, "approve", ""), c.Task.ID,
		"nothing was recorded, because Edda Moe approved the idea “Rivers” after you read it")
	for typ, n := range map[string]int{"approval.decided": 3, "intake.promoted": 1} {
		if got := storeEventsOfType(t, it.st, typ, n); len(got) != n {
			t.Errorf("%d %s events, want %d", len(got), typ, n)
		}
	}
	metrics := doReq(t, it.metrics, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_approval_decisions_total{decision="approve",outcome="repeated"} 4`,
		`worklode_approval_decisions_total{decision="request_changes",outcome="repeated"} 1`,
		`worklode_approval_decisions_total{decision="request_changes",outcome="resolved"} 1`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// TestSignOffOpenedAgainIsAnotherQuestion: an impact answer opens a sign-off
// again, for a reason its approver has not read. Their approval sent again from
// the page before is no new one, and they hear who opened it and why; one from
// the page after counts. A sign-off nobody had given yet stays the question it
// was (WL-REQ-1925).
func TestSignOffOpenedAgainIsAnotherQuestion(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	e := newSignoffEnvOn(t, st, h, token)
	for id, name := range map[string]string{"sol": "Sol Berg", "dora": "Dora Vik"} {
		role := map[string]string{"sol": "science-leads", "dora": "domain-experts"}[id]
		if err := st.UpsertHumanActor(t.Context(), id, name, false, id+"h", "", []string{"user", role}); err != nil {
			t.Fatal(err)
		}
	}
	sol, dora := e.person["science-leads"], e.person["domain-experts"]
	decide := func(who string, a model.Approval, verdict, note string) *httptest.ResponseRecorder {
		return doReq(t, h, "POST", decidePath(a.ID), who, decision(verdict, note, a))
	}
	lead := func() model.Approval { return e.row(methodology, "methodology/science-lead", "v1").Approval }
	expert := func() model.Approval { return e.row(methodology, "methodology/domain-expert", "v1").Approval }
	n := 1
	// breaks puts the methodology's approvals in question, and who says that
	// they no longer hold.
	breaks := func(who, why string) {
		t.Helper()
		n++
		e.submit(analysis, commit(n))
		e.explain(e.impact(methodology, "awaiting")[0].ID)
		wantOK(t, "the impact answer", decide(who, e.impact(methodology, "awaiting")[0].Approval, "request_changes", why))
	}
	e.enter("research")
	e.submit(dataset, "d1")
	e.submit(analysis, commit(1))
	e.signOff(analysis, "v1")
	e.submit(methodology, "m1")

	first, waiting := lead(), expert()
	wantOK(t, "the first approval", decide(sol, first, "approve", ""))
	breaks(sol, "The dams changed.")
	if now := expert(); now.DecisionSHA256 != waiting.DecisionSHA256 {
		t.Errorf("a sign-off nobody had given became another question: %q, was %q", now.DecisionSHA256, waiting.DecisionSHA256)
	}
	wantOK(t, "the approval nobody had given before", decide(dora, waiting, "approve", ""))

	second := lead()
	if g := e.gate(methodology, ""); second.DecisionSHA256 == "" || second.DecisionSHA256 == first.DecisionSHA256 ||
		!slices.ContainsFunc(g.SignOffs, func(a model.Approval) bool { return a.ID == second.ID && a.DecisionSHA256 == second.DecisionSHA256 }) {
		t.Errorf("opened again the sign-off says %q, it said %q, and the gate gives %+v", second.DecisionSHA256, first.DecisionSHA256, g.SignOffs)
	}
	wantStale(t, "the approval from before", decide(sol, first, "approve", ""), e.id[methodology],
		"nothing was recorded, because you already said that the approval of Methodology no longer holds, so it is asked for again: “The dams changed.”")
	wantOK(t, "the approval given again", decide(sol, second, "approve", ""))

	// And once more, by somebody else: both earlier questions are old now.
	breaks(dora, "The rivers moved.")
	third := lead()
	for name, old := range map[string]model.Approval{"first": first, "second": second} {
		for _, verdict := range []string{"approve", "request_changes"} {
			wantStale(t, "an answer to the "+name+" question", decide(sol, old, verdict, "Again."), e.id[methodology],
				"nothing was recorded, because Dora Vik said after you read it that the approval of Methodology no longer holds, so it is asked for again: “The rivers moved.”")
		}
	}
	if now := lead(); now.State != "awaiting" || now.DecisionSHA256 != third.DecisionSHA256 {
		t.Errorf("after the refusals the sign-off is %+v", now)
	}
	wantOK(t, "the answer to the question as it stands", decide(sol, third, "approve", ""))
	// Five approvals, two impact answers.
	if got := storeEventsOfType(t, st, "approval.decided", 7); len(got) != 7 {
		t.Errorf("7 decisions left %d events", len(got))
	}
}

// TestDecisionOnAnApprovalThatIsGone: an approval that something else made
// pointless is deleted. Whoever still has it on their page hears what happened,
// and not only that there is no such thing.
func TestDecisionOnAnApprovalThatIsGone(t *testing.T) {
	t.Parallel()

	t.Run("a dossier that was sent back", func(t *testing.T) {
		t.Parallel()
		it := newIntakeTest(t)
		if err := it.st.UpsertHumanActor(t.Context(), "edda", "Edda Moe", false, "", "", []string{"editors"}); err != nil {
			t.Fatal(err)
		}
		c := it.editorial("RIVERS")
		editor, lead := it.signOff(c, "editor"), it.signOff(c, "science-lead")
		wantOK(t, "the Editor's decision", it.do("edda", "POST", decidePath(editor.ID), decision("request_changes", "Name the\nrivers.", editor)))
		for _, verdict := range []string{"approve", "request_changes", "reject"} {
			for _, in := range []model.DecideApprovalInput{decision(verdict, "Mine.", lead), {Verdict: verdict, Note: "Mine.", Revision: lead.SubjectRevision}} {
				wantStale(t, verdict, it.do("sig", "POST", decidePath(lead.ID), in), c.Task.ID,
					"nothing was recorded, because Edda Moe asked for changes to the idea “Rivers” after you read it, so this sign-off is no longer asked for: “Name the rivers.”")
			}
		}
		if got := storeEventsOfType(t, it.st, "approval.decided", 1); len(got) != 1 {
			t.Errorf("1 decision left %d events", len(got))
		}
	})

	t.Run("a deliverable", func(t *testing.T) {
		t.Parallel()
		st, h, admin, token := newTestServerWithAdmin(t)
		e := newSignoffEnvOn(t, st, h, token)
		if err := st.UpsertHumanActor(t.Context(), "bob", "Bob Lie", false, "bobh", "", []string{"user", "report-buddies"}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertHumanActor(t.Context(), "cora", "Cora Dahl", false, "corah", "", []string{"user"}); err != nil {
			t.Fatal(err)
		}
		bob, jo := e.person["report-buddies"], e.person["journalists"]
		decide := func(who string, a model.Approval, verdict, note string) *httptest.ResponseRecorder {
			return doReq(t, h, "POST", decidePath(a.ID), who, decision(verdict, note, a))
		}
		e.research()
		e.enter("report")
		e.submit(report, "r1")
		e.signOff(report, "v1")
		// Two changes ask about the report at once, and one answer settles both.
		e.submit(analysis, commit(50))
		e.submit(methodology, "m50")
		qs := e.impact(report, "awaiting")
		if len(qs) != 2 {
			t.Fatalf("the report's questions = %+v, want two", qs)
		}
		e.explain(qs[0].ID)
		e.explain(qs[1].ID)
		qs = e.impact(report, "awaiting")
		wantOK(t, "the first answer", decide(bob, qs[0].Approval, "request_changes", "Table 2 is wrong now."))
		wantStale(t, "the other question", decide(jo, qs[1].Approval, "approve", ""), e.id[report],
			"nothing was recorded, because Bob Lie said after you read it that the approval of Scientific report no longer holds, so nobody has to answer this question any more: “Table 2 is wrong now.”")
		wantStale(t, "the other question to who answered the first", decide(bob, qs[1].Approval, "approve", ""), e.id[report],
			"nothing was recorded, because you already said that the approval of Scientific report no longer holds, so nobody has to answer this question any more: “Table 2 is wrong now.”")

		// A new version of the report leaves nothing to ask about the old one.
		e.signOff(report, "v1")
		e.submit(analysis, commit(51))
		q := e.impact(report, "awaiting")[0]
		e.submit(report, "r2")
		wantStale(t, "a question about the version before", decide(jo, q.Approval, "approve", ""), e.id[report],
			"nothing was recorded, because there is a new version of Scientific report, so nobody has to answer this question any more")

		// A sign-off that was asked for by hand, and withdrawn.
		e.want(http.StatusCreated, "POST", "/api/v1/approvals", e.crew,
			model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[report], Lane: "legal", Role: "editors"}, nil)
		legal := e.row(report, "legal", "v2")
		e.want(http.StatusOK, "POST", fmt.Sprintf("/api/v1/approvals/%d/withdraw", legal.ID), e.crew, model.WithdrawApprovalInput{Reason: "The lawyer read it."}, nil)
		wantStale(t, "a sign-off that was withdrawn", decide(e.person["editors"], legal.Approval, "approve", ""), e.id[report],
			"nothing was recorded, because Cora Dahl withdrew this sign-off of Scientific report after you read it: “The lawyer read it.”")

		// One that never was leaves no trace to read.
		var got model.ErrorResponse
		rr := doReq(t, h, "POST", decidePath(987654), jo, model.DecideApprovalInput{Verdict: "approve", Revision: "v1"})
		if decodeInto(t, rr, &got); rr.Code != http.StatusNotFound || got.Changed != "" ||
			got.Error != "this approval was not found: it may no longer be asked for, so open the page again to see what is" {
			t.Errorf("an approval that never was = %d %+v", rr.Code, got)
		}
		metrics := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
		for _, want := range []string{
			`worklode_approval_decisions_total{decision="approve",outcome="conflict"} 4`,
			`worklode_approval_decisions_total{decision="approve",outcome="not_found"} 1`,
		} {
			if !strings.Contains(metrics, want+"\n") {
				t.Errorf("metrics lack %s", want)
			}
		}
	})
}
