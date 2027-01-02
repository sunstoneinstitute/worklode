package api_test

// docpage_test.go covers a document's row in the documents list, its
// addresses, and the answers its page and version page in the web app read
// (GET /api/v1/docs/page and /docs/page/version).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestListDocsNamesEachPage: a list row carries its citable ref and the page to
// link it at, and the list carries the statuses the /docs filter offers.
func TestListDocsNamesEachPage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	// The plan is the point: since WL-REQ-122 it carries a number, so the index
	// links it by shorthand like every other kind rather than by database id.
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "025-part-2", Body: docPlanBody,
	})
	if plan.Number == 0 {
		t.Fatal("plan created without a number; 029 §4 allocates one")
	}

	list := listDocs(t, h, token, "hide_terminal=true")
	var got []string
	for _, d := range list.Docs {
		got = append(got, strings.Join([]string{d.Ref, d.URL, string(d.Title), d.Project, d.Status}, " | "))
	}
	want := []string{
		"WL-PLAN-1 | /projects/proj/plan/1 | Documents in the backbone, part 2 | proj | draft",
		"WL-SPEC-25 | /projects/proj/spec/25 | Documents in the backbone | proj | accepted",
	}
	if !slices.Equal(got, want) {
		t.Errorf("docs = %q, want %q", got, want)
	}
	if !slices.Equal(list.Statuses, ns.DesignDocStatuses) {
		t.Errorf("statuses = %q, want %q", list.Statuses, ns.DesignDocStatuses)
	}

	// A tombstone's slug and number may be reused, so it is linked by id.
	if rr := doReq(t, h, "DELETE", docPath(plan.ID, ""), token,
		model.DeleteInput{Justification: "x"}); rr.Code >= 300 {
		t.Fatalf("delete status = %d, body %s", rr.Code, rr.Body.String())
	}
	deleted := listDocs(t, h, token, "deleted=true").Docs
	if len(deleted) != 1 || deleted[0].URL != model.DocPageURL(plan.ID) {
		t.Errorf("deleted docs = %+v, want one at %s", deleted, model.DocPageURL(plan.ID))
	}
}

// readDocPage is the page of the document at path (/projects/proj/spec/25) as
// token's actor sees it.
func readDocPage(t *testing.T, h http.Handler, token, path string) model.DocPage {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/docs/page?"+docPageQuery(t, path), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("page of %s = %d, body %s", path, rr.Code, rr.Body.String())
	}
	var page model.DocPage
	decodeInto(t, rr, &page)
	return page
}

// readDocVersion is one version's page.
func readDocVersion(t *testing.T, h http.Handler, token, path string, version int) model.DocVersionPage {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/docs/page/version?version="+strconv.Itoa(version)+"&"+docPageQuery(t, path), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("version %d of %s = %d, body %s", version, path, rr.Code, rr.Body.String())
	}
	var page model.DocVersionPage
	decodeInto(t, rr, &page)
	return page
}

func docPageQuery(t *testing.T, path string) string {
	t.Helper()
	address, extra, _ := strings.Cut(path, "?")
	parts := strings.Split(strings.Trim(address, "/"), "/")
	if len(parts) != 4 {
		t.Fatalf("%s is no document address", path)
	}
	return url.Values{"project": {parts[1]}, "kind": {parts[2]}, "number": {parts[3]}}.Encode() + "&" + extra
}

// shownText is every character of prose v shows, in order.
func shownText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			if s, ok := v["text"].(string); ok {
				b.WriteString(s)
			}
			for _, k := range []string{"preamble", "sections", "heading", "blocks", "content", "children", "amendments"} {
				walk(v[k])
			}
		}
	}
	walk(tree)
	return b.String()
}

func section(t *testing.T, text model.DocText, anchor string) model.DocTextSection {
	t.Helper()
	for _, sec := range text.Sections {
		if sec.Anchor == anchor {
			return sec
		}
	}
	t.Fatalf("no section %s in %+v", anchor, text.Sections)
	return model.DocTextSection{}
}

// assertAppShell checks path answers the web app's shell.
func assertAppShell(t *testing.T, h http.Handler, path string) {
	t.Helper()
	rr := doReq(t, h, "GET", path, "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Security-Policy"), "'sha256-") {
		t.Errorf("%s = %d, body %s; want the web app", path, rr.Code, rr.Body.String())
	}
}

func TestDocPage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	spec := acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "025-part-2", Body: docPlanBody,
	})

	assertAppShell(t, h, "/projects/proj/spec/25")
	page := readDocPage(t, h, token, "/projects/proj/spec/25")
	if page.Title != "Documents in the backbone" || page.Status != "accepted" || page.Ref != "WL-SPEC-25" ||
		page.Path != "/projects/proj/spec/25" || page.EditPath != "" {
		t.Errorf("facts = %+v", page.Doc)
	}
	if len(page.Contents) == 0 || page.Contents[0].Anchor != "sec-1" || !strings.Contains(page.Contents[0].Heading, "Scope") {
		t.Errorf("contents = %+v", page.Contents)
	}
	if got := shownText(t, page.Text); !strings.Contains(got, "Model body.") {
		t.Errorf("text = %q", got)
	}
	// Each section shows its rule, with the way to edit it (WL-REQ-1300).
	rule := section(t, page.Text, "sec-2").Rule
	if rule == nil || rule.Ref != "WL-REQ-2" || rule.Kind != "requirement" || rule.Status != "accepted" ||
		rule.Path != "/projects/proj/rule/2" || rule.EditPath != "/projects/proj/rule/2/edit" {
		t.Errorf("sec-2's rule = %+v", rule)
	}
	// The plan's covers, read backward, names the far end by its citable id
	// and title at its canonical URL.
	want := model.DocRelation{Type: "isCoveredBy", Label: "WL-PLAN-1 Documents in the backbone, part 2", URL: "/projects/proj/plan/1"}
	if !slices.ContainsFunc(page.Relations.In, func(r model.DocRelation) bool {
		return r.Type == want.Type && r.Label == want.Label && r.URL == want.URL
	}) {
		t.Errorf("relations in = %+v, want %+v", page.Relations.In, want)
	}

	plan := readDocPage(t, h, token, "/projects/proj/plan/1")
	if plan.EditPath != "/projects/proj/plan/1/edit" {
		t.Errorf("plan edit path = %q", plan.EditPath)
	}
	// A covers edge names the rule it covers and links to it; the section
	// arranging the rule follows in brackets (WL-1665).
	coversRule := regexp.MustCompile(`^WL-(?:REQ|RULE)-\d+ \(WL-SPEC-25#sec-1 Documents in the backbone\)$`)
	if !slices.ContainsFunc(plan.Relations.Out, func(r model.DocRelation) bool {
		return coversRule.MatchString(r.Label) && r.URL == "/"+strings.Fields(r.Label)[0]
	}) {
		t.Errorf("plan does not name the covered rule: %+v", plan.Relations.Out)
	}

	// A document with an address is reached there and nowhere else.
	for path, want := range map[string]int{
		"/docs/" + strconv.FormatInt(spec.ID, 10): http.StatusNotFound,
		"/docs/025-x":            http.StatusNotFound,
		"/projects/proj/spec/26": http.StatusNotFound,
		"/api/v1/docs/page?id=" + strconv.FormatInt(spec.ID, 10):     http.StatusNotFound,
		"/api/v1/docs/page?project=proj&kind=spec&number=26":         http.StatusNotFound,
		"/api/v1/docs/page?project=nope&kind=spec&number=25":         http.StatusNotFound,
		"/api/v1/docs/page?project=proj&kind=feature&number=25":      http.StatusNotFound,
		"/api/v1/docs/page?project=proj&kind=spec&number=25&body=xy": http.StatusUnprocessableEntity,
	} {
		if rr := doReq(t, h, "GET", path, token, nil); rr.Code != want {
			t.Errorf("%s = %d, want %d", path, rr.Code, want)
		}
	}
}

// TestDocPageDegradesWithoutVersions pins WL-345 (I3): a ListDocVersions
// failure must not take down the whole page. Forces the failure by dropping
// doc_versions out from under a live store, the cross-package DBForTests seam
// other packages already use for this (e.g. internal/hooks/github_test.go).
func TestDocPageDegradesWithoutVersions(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)

	if _, err := st.DBForTests().Exec(`DROP TABLE doc_versions`); err != nil {
		t.Fatalf("drop doc_versions: %v", err)
	}
	page := readDocPage(t, h, token, "/projects/proj/spec/25")
	if page.Title != "Documents in the backbone" || len(page.Versions) != 0 {
		t.Errorf("page = %q with versions %+v", page.Title, page.Versions)
	}
}

// TestDocVersionPage covers a version page (WL-REQ-164): a plan stays freely
// mutable (WL-REQ-172), so editing its body once leaves version 1 superseded
// and version 2 current, and says which is which.
func TestDocVersionPage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "025-part-2", Body: docPlanBody,
	})
	edited := strings.Replace(docPlanBody, "Do the thing.", "Do it now.", 1)
	if rr := doReq(t, h, "PUT", docPath(plan.ID, "/body"), token, model.UpdateDocBodyInput{Body: model.Markdown(noHeader(t, edited))}); rr.Code != http.StatusOK {
		t.Fatalf("update body status = %d, body %s", rr.Code, rr.Body.String())
	}
	address := "/projects/proj/plan/1"

	current := readDocVersion(t, h, token, address, 2)
	if text := shownText(t, current.Text); !current.Current || current.Path != address || !strings.Contains(text, "Do it now.") {
		t.Errorf("current version = %+v, text %q", current, text)
	}
	old := readDocVersion(t, h, token, address, 1)
	if text := shownText(t, old.Text); old.Current || old.Title != "Documents in the backbone, part 2" || !strings.Contains(text, "Do the thing.") || strings.Contains(text, "Do it now.") {
		t.Errorf("superseded version = %+v, text %q", old, text)
	}
	if versions := readDocPage(t, h, token, address).Versions; len(versions) != 2 || versions[0].Version != 2 {
		t.Errorf("versions = %+v, want both, newest first", versions)
	}

	// Every spelling of a version's address, WL-345 I1's int4 guard included.
	byID := fmt.Sprintf("/docs/versions/%d/", plan.ID)
	for path, want := range map[string]int{
		address + "/1":           http.StatusOK,
		address + "/2":           http.StatusOK,
		address + "/3":           http.StatusNotFound,
		address + "/x":           http.StatusNotFound,
		address + "/0":           http.StatusNotFound,
		address + "/99999999999": http.StatusNotFound,
		byID + "x":               http.StatusBadRequest,
		byID + "99999999999":     http.StatusBadRequest,
		"/docs/versions/999/1":   http.StatusNotFound,
		"/api/v1/docs/page/version?project=proj&kind=plan&number=1&version=3":           http.StatusNotFound,
		"/api/v1/docs/page/version?project=proj&kind=plan&number=1&version=99999999999": http.StatusBadRequest,
		"/api/v1/docs/page/version?project=proj&kind=plan&number=1":                     http.StatusBadRequest,
	} {
		if rr := doReq(t, h, "GET", path, token, nil); rr.Code != want {
			t.Errorf("%s = %d, want %d", path, rr.Code, want)
		}
	}
	ref := fmt.Sprintf("/docs/WL-PLAN-%d", plan.Number)
	for path, want := range map[string]int{
		byID + "1":       http.StatusOK,
		byID + "3":       http.StatusNotFound,
		ref:              http.StatusOK,
		ref + "?v=1":     http.StatusOK,
		ref + "?v=3":     http.StatusNotFound,
		ref + "?v=x":     http.StatusNotFound,
		address + "?v=1": http.StatusOK,
	} {
		if rr := getCanonical(t, h, path); rr.Code != want {
			t.Errorf("%s = %d after its redirect, want %d", path, rr.Code, want)
		}
	}
	assertAppShell(t, h, address+"/1")
}

// TestDocPageShowsNotes: the anchored notes WL-REQ-171 stores are on the page
// (WL-716), beside the text and beside its stored source.
func TestDocPageShowsNotes(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	base := acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	if rr := doReq(t, h, "POST", docPath(base.ID, "/notes"), token,
		model.AddDocNoteInput{Anchor: "sec-2", Body: "this *needs* an example"}); rr.Code != http.StatusOK {
		t.Fatalf("add note: status = %d, body %s", rr.Code, rr.Body.String())
	}

	for _, query := range []string{"", "?body=source"} {
		page := readDocPage(t, h, token, "/projects/proj/spec/25"+query)
		if len(page.Notes) != 1 || page.Notes[0].Anchor != "sec-2" || shownText(t, page.Notes[0]) != "this needs an example" {
			t.Errorf("notes%s = %+v", query, page.Notes)
		}
		if page.Text.Folded != (query == "") || !strings.Contains(shownText(t, page.Text), "Model body.") {
			t.Errorf("text%s folded = %v", query, page.Text.Folded)
		}
	}
}

// inlineOf is the text `lode show --inline` prints for document id.
func inlineOf(t *testing.T, h http.Handler, token string, id int64) string {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	c := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: token})
	d, _, err := c.GetDoc(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	text, err := cli.DocShowText(t.Context(), c, d, "", true)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestDocPageFoldsRuleAmendments: a rule amends edge onto a section's rule
// folds the amending rule's text beneath that section, attributed to the
// amending rule and where it is arranged (WL-REQ-165). Before the amending
// rule is accepted the section only names it (WL-REQ-192).
func TestDocPageFoldsRuleAmendments(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	amended25 := acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25) // WL-REQ-1, WL-REQ-2 (sec-2)
	amender := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 46, Slug: "046-tighter",
		Body: "---\nstatus: draft\n---\n\n# Tighter\n\n## 1. Tighter model {#sec-1}\n\nThe model now says ten.\n",
	}) // WL-REQ-3
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-3/edges", token,
		model.RuleEdgeInput{Type: "amends", To: "WL-REQ-2"}); rr.Code != http.StatusCreated {
		t.Fatalf("link amends: %d %s", rr.Code, rr.Body)
	}
	amended := section(t, readDocPage(t, h, token, "/projects/proj/spec/25").Text, "sec-2")
	if len(amended.Amendments) != 0 || len(amended.Pending) != 1 || amended.Pending[0].Ref != "WL-REQ-3" {
		t.Errorf("draft amender: amendments %+v, pending %+v", amended.Amendments, amended.Pending)
	}

	if rr := doReq(t, h, "POST", docPath(amender.ID, "/accept"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept amender: status = %d, body %s", rr.Code, rr.Body.String())
	}
	amended = section(t, readDocPage(t, h, token, "/projects/proj/spec/25").Text, "sec-2")
	if len(amended.Pending) != 0 || len(amended.Amendments) != 1 {
		t.Fatalf("accepted amender: amendments %+v, pending %+v", amended.Amendments, amended.Pending)
	}
	a := amended.Amendments[0]
	if a.Ref != "WL-REQ-3" || a.ArrangedAt != "WL-SPEC-46#sec-1" || shownText(t, a) != "Tighter modelThe model now says ten." {
		t.Errorf("amendment = %+v, text %q", a, shownText(t, a))
	}
	if got := shownText(t, amended.Blocks); got != "Model body." {
		t.Errorf("the section's own text = %q", got)
	}

	// A new draft of the amending rule changes nothing here until it is accepted,
	// on the page and in what `lode show --inline` prints (WL-REQ-1298). It shows
	// in the drafts of the spec that arranges it (WL-REQ-1924).
	if rr := doReq(t, h, http.MethodPut, "/api/v1/rules/WL-REQ-3", token,
		model.EditRuleInput{Heading: "Tighter model", Body: "The model now says eleven.\n"}); rr.Code != http.StatusOK {
		t.Fatalf("draft of the amending rule = %d %s", rr.Code, rr.Body)
	}
	amended = section(t, readDocPage(t, h, token, "/projects/proj/spec/25").Text, "sec-2")
	if len(amended.Pending) != 0 || len(amended.Amendments) != 1 || shownText(t, amended.Amendments[0]) != "Tighter modelThe model now says ten." {
		t.Errorf("with a new draft: amendments %+v, pending %+v, want the accepted text", amended.Amendments, amended.Pending)
	}
	if got := inlineOf(t, h, token, amended25.ID); !strings.Contains(got, "The model now says ten.") || strings.Contains(got, "eleven") || strings.Contains(got, "Pending") {
		t.Errorf("lode show --inline with a new draft:\n%s", got)
	}
	if got := shownText(t, section(t, readDocPage(t, h, token, "/projects/proj/spec/46?view=drafts").Text, "sec-1").Blocks); got != "The model now says eleven." {
		t.Errorf("the amending spec's drafts show %q, want the draft", got)
	}
	if rr := doReq(t, h, "POST", "/api/v1/rules/WL-REQ-3/accept", token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept the draft = %d %s", rr.Code, rr.Body)
	}
	amended = section(t, readDocPage(t, h, token, "/projects/proj/spec/25").Text, "sec-2")
	if len(amended.Amendments) != 1 || shownText(t, amended.Amendments[0]) != "Tighter modelThe model now says eleven." {
		t.Errorf("after the accept: amendments %+v, want the new text", amended.Amendments)
	}

	source := readDocPage(t, h, token, "/projects/proj/spec/25?body=source").Text
	if source.Folded || len(section(t, source, "sec-2").Amendments) != 0 {
		t.Errorf("the stored source folds amendments in")
	}
}

// TestDocPageShowsReviewState is WL-716's third gap: the reviewer roster
// (WL-REQ-170) and the open approval rows (WL-REQ-124) are on the document's
// page itself, so a reviewer decides where they read.
func TestDocPageShowsReviewState(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	if err := st.CreateActor(context.Background(), "bob", "human", "bob", false); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	d := draftSpecForReview(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	other := draftSpecForReview(t, h, token, "proj", "026-another", 26)
	for _, id := range []int64{d.ID, other.ID} {
		setReviewers(t, h, token, id, []string{"bob"})
		if rr := doReq(t, h, "POST", docPath(id, "/request-approval"), token, nil); rr.Code != http.StatusOK {
			t.Fatalf("request approval: status = %d, body %s", rr.Code, rr.Body.String())
		}
	}
	open := awaitingFor(t, st, d.ID)
	if len(open) != 1 {
		t.Fatalf("awaiting rows = %d, want 1", len(open))
	}

	page := readDocPage(t, h, token, "/projects/proj/spec/25")
	if !slices.Equal(page.Reviewers, []string{"bob"}) || !slices.Equal(page.ReviewersAwaiting, []string{"bob"}) {
		t.Errorf("reviewers = %v awaiting %v, want bob in both", page.Reviewers, page.ReviewersAwaiting)
	}
	if len(page.Approvals) != 1 || page.Approvals[0].ID != open[0].ID || page.Approvals[0].SubjectRevision == "" {
		t.Errorf("approvals = %+v, want only this document's row %d", page.Approvals, open[0].ID)
	}
}

// TestDocPageSaysHowEachReviewerStands: an answer counts for the version it was
// given on, one that is no approval never reads as one, and its note is on the
// page.
func TestDocPageSaysHowEachReviewerStands(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, actor := range []string{"ann", "bob", "cat"} {
		if err := st.CreateActor(t.Context(), actor, "human", actor, false); err != nil {
			t.Fatal(err)
		}
	}
	d := draftSpecForReview(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	reviewers := []string{"ann", "bob", "cat"}
	setReviewers(t, h, token, d.ID, reviewers)
	stands := func() []string {
		t.Helper()
		var out []string
		for _, r := range readDocPage(t, h, token, "/projects/proj/spec/25").Reviews {
			out = append(out, fmt.Sprintf("%s:%s v%s older=%v by %s: %s", r.Reviewer, r.State, r.Version, r.Older, r.By, r.Note))
		}
		return out
	}
	want := func(when string, want ...string) {
		t.Helper()
		if got := stands(); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", when, got, want)
		}
	}
	const unasked = ": v older=false by : "
	want("before anybody is asked", "ann"+unasked, "bob"+unasked, "cat"+unasked)

	if rr := doReq(t, h, "POST", docPath(d.ID, "/request-approval"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("request approval = %d %s", rr.Code, rr.Body)
	}
	seedAwaitingApprovalRow(t, st, "doc", store.DocEntityID(d.ID), "1", "") // what a submission asks for
	answer := func(lane, state, by, note string) {
		t.Helper()
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE approvals SET state = $2, resolving_actor = $3, decision_note = nullif($4, ''), resolved_at = now() WHERE lane = $1`, lane, state, by, note)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	answer("ann", "approved", "ann", "")
	answer("bob", "changes_requested", "bob", "Say when.")
	answer("", "rejected", "cat", "Not ours to do.")
	want("once they have answered",
		"ann:approved v1 older=false by ann: ", "bob:changes_requested v1 older=false by bob: Say when.",
		"cat:awaiting v1 older=false by : ", ":rejected v1 older=false by cat: Not ours to do.")

	setVersion := func(version int, status string) {
		t.Helper()
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE docs SET version = $2, status = $3 WHERE id = $1`, d.ID, version, status)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setVersion(2, "draft")
	want("on a newer version",
		"ann:approved v1 older=true by ann: ", "bob:changes_requested v1 older=true by bob: Say when.",
		"cat:awaiting v1 older=true by : ", ":rejected v1 older=true by cat: Not ours to do.")
	if rr := doReq(t, h, "POST", docPath(d.ID, "/request-approval"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("request approval again = %d %s", rr.Code, rr.Body)
	}
	setVersion(2, "accepted")
	want("asked again, and accepted since",
		"ann:awaiting v2 older=false by : ", "bob:awaiting v2 older=false by : ", "cat:awaiting v2 older=false by : ")
}

// TestDocPageNamesMintedTasks: a plan page's task headings carry the id of the
// task that declaration minted, so a reader does not have to match titles by
// hand. The source view stays the stored text.
func TestDocPageNamesMintedTasks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")

	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "mint-plan", Body: docPlanMintBody,
	})
	rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("accept plan status = %d, body %s", rr.Code, rr.Body.String())
	}
	var accepted model.AcceptDocResponse
	decodeInto(t, rr, &accepted)
	if len(accepted.Tasks) != 2 {
		t.Fatalf("tasks = %v, want 2 minted tasks", accepted.Tasks)
	}

	named := func(query string) []string {
		var ids []string
		for _, sec := range readDocPage(t, h, token, model.DocCanonicalURL(plan)+query).Text.Sections {
			if sec.Task != "" {
				ids = append(ids, sec.Task)
			}
		}
		slices.Sort(ids)
		return ids
	}
	want := []string{accepted.Tasks[0].ID, accepted.Tasks[1].ID}
	slices.Sort(want)
	if got := named(""); !slices.Equal(got, want) {
		t.Errorf("task headings name %v, want %v", got, want)
	}
	if got := named("?body=source"); len(got) != 0 {
		t.Errorf("source view names %v; it must show the stored body", got)
	}
}

// TestDocPageWithoutAddress: a deleted document leaves its address, keeps a
// page by id that says who deleted it, and offers nothing to do.
func TestDocPageWithoutAddress(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	d := draftSpecForReview(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	if rr := doReq(t, h, "DELETE", docPath(d.ID, ""), token, model.DeleteInput{Justification: "a double"}); rr.Code != http.StatusOK {
		t.Fatalf("delete = %d, body %s", rr.Code, rr.Body.String())
	}
	id := strconv.FormatInt(d.ID, 10)
	if rr := doReq(t, h, "GET", "/projects/proj/spec/25", "", nil); rr.Code != http.StatusNotFound {
		t.Errorf("a deleted document's address = %d, want 404", rr.Code)
	}
	assertAppShell(t, h, "/docs/"+id)
	assertAppShell(t, h, "/docs/versions/"+id+"/1")

	rr := doReq(t, h, "GET", "/api/v1/docs/page?id="+id, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("page = %d, body %s", rr.Code, rr.Body.String())
	}
	var page model.DocPage
	decodeInto(t, rr, &page)
	if page.Path != "/docs/"+id || page.Tombstone == nil || page.Tombstone.Justification != "a double" || page.Accept != nil {
		t.Errorf("page = %+v", page)
	}
}

// docPost is a write to /api/v1 as the page sends one for session
// (WL-REQ-1770).
func docPost(t *testing.T, h http.Handler, path, session string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Requested-With", "lode-web")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// TestDocPageActsJourney: who may accept a draft, who may publish a plan's
// draft tasks, and what a click does, through a live OIDC session.
func TestDocPageActsJourney(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj")
	session := func(name string) string {
		return sessionFor(t, h, iss, map[string]any{
			"preferred_username": name, "name": name + " Berg", "groups": []string{"user"}, "githubUsername": name + "h",
		})
	}
	dana, erin := session("dana"), session("erin")
	token, err := st.CreateToken(context.Background(), "dana", "journey token", nil)
	if err != nil {
		t.Fatalf("create token for dana: %v", err)
	}
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "acts-plan", Body: progressPlanBody,
	})
	as := func(session string) model.DocPage {
		t.Helper()
		rr := withSession(t, h, "GET", "/api/v1/docs/page?project=proj&kind=plan&number="+strconv.Itoa(plan.Number), session, "")
		if rr.Code != http.StatusOK {
			t.Fatalf("page = %d, body %s", rr.Code, rr.Body.String())
		}
		var page model.DocPage
		decodeInto(t, rr, &page)
		return page
	}

	// The owner may accept; anyone else sees why not.
	if a := as(dana).Accept; a == nil || !a.Allowed || a.Reason != "" {
		t.Errorf("the owner's Accept = %+v", a)
	}
	if a := as(erin).Accept; a == nil || a.Allowed || a.Reason != plan.FormatRef()+" is owned by dana Berg" {
		t.Errorf("another reader's Accept = %+v", a)
	}
	accept := docPath(plan.ID, "/accept")
	if rr := docPost(t, h, accept, erin); rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner accept = %d, body %s; want 403", rr.Code, rr.Body.String())
	}
	if rr := docPost(t, h, accept, dana); rr.Code != http.StatusOK {
		t.Fatalf("accept = %d, body %s", rr.Code, rr.Body.String())
	}
	if page := as(dana); page.Accept != nil || page.Publish != nil || page.Status != "accepted" {
		t.Errorf("accepted plan offers accept %+v, publish %+v", page.Accept, page.Publish)
	}

	// Accepting mints ready tasks, so the drafts Publish takes are linked to
	// the plan afterwards.
	for _, title := range []string{"Draft one", "Draft two"} {
		id := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "medium", "kind": "chore", "draft": true})["id"].(string)
		if rr := doReq(t, h, "PATCH", "/api/v1/tasks/"+id, token, map[string]any{"plan": "acts-plan"}); rr.Code != http.StatusOK {
			t.Fatalf("link %s to the plan = %d, body %s", id, rr.Code, rr.Body.String())
		}
	}
	if p := as(erin).Publish; p == nil || !p.Allowed || len(p.Tasks) != 2 {
		t.Errorf("Publish = %+v, want 2 tasks any signed-in reader may publish", p)
	}
}

// TestDocPageActsOnlyOnDraft: a document past draft offers no Accept, whatever
// it became.
func TestDocPageActsOnlyOnDraft(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	d := draftSpecForReview(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	if readDocPage(t, h, token, "/projects/proj/spec/25").Accept == nil {
		t.Error("a draft offers no Accept")
	}
	for _, status := range []string{"accepted", "stale", "withdrawn", "superseded"} {
		if _, err := st.DBForTests().Exec(`UPDATE docs SET status = $1 WHERE id = $2`, status, d.ID); err != nil {
			t.Fatal(err)
		}
		if a := readDocPage(t, h, token, "/projects/proj/spec/25").Accept; a != nil {
			t.Errorf("a %s document offers Accept: %+v", status, a)
		}
	}
}

// TestDocPageOpensOnTheCandidate: LODE_SPEC_OPEN_CANDIDATE decides what a spec
// with an open candidate opens on, and an address that names a view shows it
// whatever the setting.
func TestDocPageOpensOnTheCandidate(t *testing.T) {
	t.Parallel()
	for setting, opens := range map[string]string{"": "revision", "always": "revision", "never": "published"} {
		t.Run("set to "+setting, func(t *testing.T) {
			t.Parallel()
			st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, SpecOpenCandidate: setting})
			createProject(t, st, "proj")
			d := acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)
			if rr := doReq(t, h, "POST", docPath(d.ID, "/revise"), token, nil); rr.Code/100 != 2 {
				t.Fatalf("open a candidate = %d, body %s", rr.Code, rr.Body)
			}
			const at = "/projects/proj/spec/25"
			for asked, want := range map[string]string{"": opens, "?view=revision": "revision", "?view=published": "published"} {
				page := readDocPage(t, h, token, at+asked)
				if page.View != want {
					t.Errorf("%q shows %s, want %s", asked, page.View, want)
				}
				if c := page.Compare; c == nil || !c.Candidate || c.OnRequest != (opens == "published") {
					t.Errorf("%q compares %+v", asked, c)
				}
			}
		})
	}
}

// TestSpecOpenCandidateIsRefused: a value the server does not know stops it
// from starting, and the message names the variable and what it takes.
func TestSpecOpenCandidateIsRefused(t *testing.T) {
	t.Parallel()
	st := store.OpenTestStore(t)
	_, _, err := api.NewServer(st, api.Config{SpecOpenCandidate: "sometimes"})
	if err == nil || !strings.Contains(err.Error(), `LODE_SPEC_OPEN_CANDIDATE: want always or never, got "sometimes"`) {
		t.Errorf("err = %v", err)
	}
}

// TestDocPageCandidate: an open candidate revision names who opened it and
// whether the reader may accept it, and leaves the accepted text in place
// (WL-REQ-219).
func TestDocPageCandidate(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	d := acceptedSpec(t, h, token, "proj", "025-documents-in-the-backbone", 25)
	if err := st.CreateActor(context.Background(), "bob", "human", "bob", false); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	bob, err := st.CreateToken(context.Background(), "bob", "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	rr := doReq(t, h, "POST", docPath(d.ID, "/revise"), token, nil)
	if rr.Code != http.StatusOK && rr.Code != http.StatusCreated {
		t.Fatalf("open a candidate = %d, body %s", rr.Code, rr.Body.String())
	}
	page := readDocPage(t, h, token, "/projects/proj/spec/25")
	if page.Candidate == nil || page.Candidate.CreatedBy == "" || page.Candidate.CreatedAt.IsZero() || !page.Candidate.Accept.Allowed {
		t.Errorf("the owner's candidate = %+v", page.Candidate)
	}
	if !strings.Contains(shownText(t, page.Text), "Model body.") {
		t.Error("the accepted text is gone")
	}
	c := readDocPage(t, h, bob, "/projects/proj/spec/25").Candidate
	if c == nil || c.Accept.Allowed || !strings.HasPrefix(c.Accept.Reason, "WL-SPEC-25 is owned by ") {
		t.Errorf("another reader's candidate = %+v", c)
	}
}
