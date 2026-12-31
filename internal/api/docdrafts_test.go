package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDocPageDrafts walks a spec's page through the drafts of its rules
// (WL-REQ-1924): which text it opens on for whom, what each view holds, and
// accepting them together (WL-REQ-1925).
func TestDocPageDrafts(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "a", Body: ruleDocV1})
	tokens := map[string]string{"nobody": ""}
	for _, name := range []string{"ada", "bob", "cy"} {
		if err := st.CreateActor(context.Background(), name, "human", name, false); err != nil {
			t.Fatal(err)
		}
		var err error
		if tokens[name], err = st.CreateToken(context.Background(), name, "t", nil); err != nil {
			t.Fatal(err)
		}
	}
	path := "/projects/" + projID + "/spec/1"
	as := func(name, view string) model.DocPage {
		t.Helper()
		if view != "" {
			view = "?view=" + view
		}
		return readDocPage(t, h, tokens[name], path+view)
	}

	// A draft spec shows its own first drafts as its text.
	if p := as("ada", "drafts"); p.Drafts != nil || p.View != "published" {
		t.Errorf("a draft spec: view %s, drafts %+v", p.View, p.Drafts)
	}
	if rr := doReq(t, h, http.MethodPost, docPath(spec.ID, "/accept"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept the spec = %d, body %s", rr.Code, rr.Body)
	}
	if p := as("ada", ""); p.Drafts != nil || p.View != "published" {
		t.Errorf("a spec without drafts: view %s, drafts %+v", p.View, p.Drafts)
	}

	edit := func(rule, heading, body, by string) {
		t.Helper()
		if rr := doReq(t, h, http.MethodPut, "/api/v1/rules/"+rule, tokens[by], model.EditRuleInput{Heading: model.Markdown(heading), Body: model.Markdown(body)}); rr.Code != http.StatusOK {
			t.Fatalf("edit %s = %d, body %s", rule, rr.Code, rr.Body)
		}
	}
	own := func(rule, owner string) {
		t.Helper()
		if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/"+rule, token, model.RuleMetaInput{Owner: &owner}); rr.Code != http.StatusOK {
			t.Fatalf("own %s = %d, body %s", rule, rr.Code, rr.Body)
		}
	}
	own("WL-REQ-1", "ada")
	own("WL-REQ-2", "bob")
	edit("WL-REQ-1", "First again", "First draft text.", "cy")
	edit("WL-REQ-1", "First again", "First draft text, twice.", "ada")
	edit("WL-REQ-2", "Second", "Second draft text.", "cy")

	// Who opens on what, and what the page lets them accept.
	for _, tc := range []struct{ who, view, mine, reason string }{
		{"cy", "drafts", "", "you own none of these rules"},
		{"ada", "drafts", "WL-REQ-1", ""},
		{"bob", "published", "WL-REQ-2", ""},
		{"nobody", "published", "", "sign in to accept"},
	} {
		p := as(tc.who, "")
		if p.View != tc.view || p.Drafts == nil || len(p.Drafts.Rules) != 2 {
			t.Fatalf("%s opens on %s with drafts %+v, want %s and two drafts", tc.who, p.View, p.Drafts, tc.view)
		}
		mine := ""
		for _, d := range p.Drafts.Rules {
			if d.Mine {
				mine += d.Rule
			}
		}
		if mine != tc.mine || p.Drafts.Accept.Allowed != (tc.reason == "") || !strings.Contains(p.Drafts.Accept.Reason, tc.reason) {
			t.Errorf("%s may accept %q: %+v", tc.who, mine, p.Drafts.Accept)
		}
	}
	first := as("bob", "").Drafts.Rules[0]
	if first.Version != 2 || first.Owner != "ada" || !slices.Equal(first.Authors, []string{"cy", "ada"}) ||
		first.Heading != "First again" || first.Path != "/projects/"+projID+"/rule/1" || first.SHA256 == "" {
		t.Errorf("first draft = %+v", first)
	}

	// The texts of the views.
	published, drafts, changes := as("bob", "published"), as("bob", "drafts"), as("bob", "changes")
	if got := shownText(t, published.Text); strings.Contains(got, "draft text") {
		t.Errorf("published text shows a draft: %s", got)
	}
	if r := section(t, published.Text, first.Anchor).Rule; r == nil || r.Draft != 2 || r.ShowsDraft || r.Status != "accepted" || !slices.Equal(r.Authors, first.Authors) {
		t.Errorf("published section's rule = %+v", r)
	}
	if got := shownText(t, drafts.Text); !strings.Contains(got, "First draft text, twice.") || !strings.Contains(got, "Second draft text.") {
		t.Errorf("text with drafts: %s", got)
	}
	if r := section(t, drafts.Text, first.Anchor).Rule; r == nil || r.Draft != 2 || !r.ShowsDraft || r.Status != "draft" {
		t.Errorf("drafts section's rule = %+v", r)
	}
	if r := drafts.Text.Sections[2].Rule; r == nil || r.Draft != 0 || r.ShowsDraft || r.Status != "accepted" {
		t.Errorf("a rule with no draft = %+v", r)
	}
	if drafts.Contents[0].Heading != "First again" || published.Contents[0].Heading == "First again" {
		t.Errorf("contents: %q with drafts, %q published", drafts.Contents[0].Heading, published.Contents[0].Heading)
	}
	if strings.Contains(string(drafts.Body), "draft text") || changes.View != "changes" || !strings.Contains(shownText(t, changes.Text), "A.") {
		t.Errorf("body with drafts %q, changes view %s", drafts.Body, changes.View)
	}
	var doc model.DocDetail
	decodeInto(t, doReq(t, h, http.MethodGet, docPath(spec.ID, "?as=blocks&reading=true&body=drafts"), tokens["bob"], nil), &doc)
	if !strings.Contains(string(doc.Body), "First draft text, twice.") || !strings.Contains(shownText(t, doc.Blocks), "Second draft text.") {
		t.Errorf("GET ?body=drafts:\n%s", doc.Body)
	}
	for _, bad := range []string{"view=all", "view=Drafts"} {
		if rr := doReq(t, h, http.MethodGet, "/api/v1/docs/page?"+docPageQuery(t, path)+"&"+bad, token, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422", bad, rr.Code)
		}
	}

	// Accepting them.
	accept := func(who string, rules ...model.DocDraft) (int, string) {
		t.Helper()
		var in model.AcceptDocRulesInput
		for _, d := range rules {
			in.Rules = append(in.Rules, model.AcceptDocRule{Rule: d.Rule, Version: d.Version, SHA256: d.SHA256})
		}
		rr := doReq(t, h, http.MethodPost, docPath(spec.ID, "/rules/accept"), tokens[who], in)
		return rr.Code, rr.Body.String()
	}
	read := drafts.Drafts.Rules
	if code, body := accept("bob", read...); code != http.StatusForbidden || !strings.Contains(body, "WL-REQ-1 is owned by ada") {
		t.Errorf("another owner's draft among them = %d %s", code, body)
	}
	if code, _ := accept("bob"); code != http.StatusUnprocessableEntity {
		t.Errorf("no rules = %d, want 422", code)
	}
	edit("WL-REQ-2", "Second", "Second draft text, changed.", "cy")
	if code, body := accept("bob", read[1]); code != http.StatusConflict || !strings.Contains(body, `"rules":["WL-REQ-2"]`) {
		t.Errorf("a draft changed since = %d %s", code, body)
	}
	if code, body := accept("bob", as("bob", "drafts").Drafts.Rules[1]); code != http.StatusOK || !strings.Contains(body, `"rules":["WL-REQ-2"]`) || !strings.Contains(body, `"version":2`) {
		t.Errorf("accept = %d %s", code, body)
	}
	if p := as("bob", ""); p.Version != 2 || len(p.Drafts.Rules) != 1 || p.Drafts.Accept.Allowed {
		t.Errorf("after: version %d, drafts %+v", p.Version, p.Drafts)
	}
	if code, body := accept("ada", read[0]); code != http.StatusOK {
		t.Errorf("accept = %d %s", code, body)
	}
	if p := as("ada", "drafts"); p.Version != 3 || p.Drafts != nil || p.View != "published" {
		t.Errorf("no drafts left: version %d, view %s, drafts %+v", p.Version, p.View, p.Drafts)
	}
}

// TestDocPageDraftsAndCandidate: a spec with an open candidate and drafts of
// its rules opens on the candidate for a reader who wrote none of them
// (WL-REQ-1926), and a closed spec lets nobody accept from its page.
func TestDocPageDraftsAndCandidate(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "a", Body: ruleDocV1})
	for _, act := range []string{"/accept", "/revise"} {
		if rr := doReq(t, h, http.MethodPost, docPath(spec.ID, act), token, nil); rr.Code >= 300 {
			t.Fatalf("%s = %d, body %s", act, rr.Code, rr.Body)
		}
	}
	if err := st.CreateActor(context.Background(), "ada", "human", "ada", false); err != nil {
		t.Fatal(err)
	}
	ada, err := st.CreateToken(context.Background(), "ada", "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rr := doReq(t, h, http.MethodPut, "/api/v1/rules/WL-REQ-1", ada, model.EditRuleInput{Heading: "One", Body: "New."}); rr.Code != http.StatusOK {
		t.Fatalf("edit = %d, body %s", rr.Code, rr.Body)
	}
	path := "/projects/" + projID + "/spec/1"
	for query, want := range map[string]string{"": "revision", "?view=published": "published", "?view=drafts": "drafts", "?view=revision": "revision", "?body=source": "published"} {
		if p := readDocPage(t, h, token, path+query); p.View != want || p.Compare == nil || !p.Compare.Candidate || p.Drafts == nil {
			t.Errorf("%q shows %s, want %s; compare %+v, drafts %+v", query, p.View, want, p.Compare, p.Drafts)
		}
	}
	if p := readDocPage(t, h, ada, path); p.View != "drafts" {
		t.Errorf("the draft's author opens on %s, want drafts", p.View)
	}
	if _, err := st.DBForTests().Exec(`UPDATE docs SET status = 'withdrawn' WHERE id = $1`, spec.ID); err != nil {
		t.Fatal(err)
	}
	if a := readDocPage(t, h, token, path).Drafts.Accept; a.Allowed || !strings.Contains(a.Reason, "WL-SPEC-1 is withdrawn") {
		t.Errorf("a withdrawn spec's accept = %+v", a)
	}
}
