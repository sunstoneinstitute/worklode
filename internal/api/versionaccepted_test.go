package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// acceptedOf reads a version list as version -> accepted.
func acceptedOf(t *testing.T, h http.Handler, token, path string) map[int]bool {
	t.Helper()
	var list []struct {
		Version  int   `json:"version"`
		Accepted *bool `json:"accepted"`
	}
	decodeInto(t, doReq(t, h, http.MethodGet, path, token, nil), &list)
	out := map[int]bool{}
	for _, v := range list {
		if v.Accepted == nil {
			t.Fatalf("%s: version %d does not say whether it was accepted", path, v.Version)
		}
		out[v.Version] = *v.Accepted
	}
	return out
}

// TestRuleVersionsSayAccepted: a rule with an accepted version and a newer
// draft says which was accepted, in the list, in each version and as the
// rule's last_accepted_version, which a first draft leaves out (WL-REQ-1910).
func TestRuleVersionsSayAccepted(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})
	const rule = "/api/v1/rules/WL-REQ-2"
	if rr := doReq(t, h, http.MethodGet, rule, token, nil); rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "last_accepted_version") {
		t.Errorf("first draft = %d %s, want no last_accepted_version", rr.Code, rr.Body)
	}
	if got := acceptedOf(t, h, token, rule+"/versions"); len(got) != 1 || got[1] {
		t.Errorf("first draft versions = %v", got)
	}

	acceptDocViaAPI(t, h, token, doc.ID)
	if rr := doReq(t, h, http.MethodPut, rule, token, model.EditRuleInput{Heading: "Sub", Body: "\nB changed.\n\n"}); rr.Code != http.StatusOK {
		t.Fatalf("edit rule = %d %s", rr.Code, rr.Body)
	}
	if got := acceptedOf(t, h, token, rule+"/versions"); len(got) != 2 || !got[1] || got[2] {
		t.Errorf("versions = %v, want 1 accepted and 2 not", got)
	}
	var d model.RuleDetail
	decodeInto(t, doReq(t, h, http.MethodGet, rule, token, nil), &d)
	if d.Version != 2 || d.LastAcceptedVersion != 1 {
		t.Errorf("rule version %d, last accepted %d, want 2 and 1", d.Version, d.LastAcceptedVersion)
	}
	for n, want := range map[int]bool{1: true, 2: false} {
		var v model.RuleVersionDetail
		decodeInto(t, doReq(t, h, http.MethodGet, fmt.Sprintf("%s/versions/%d", rule, n), token, nil), &v)
		if v.Accepted != want {
			t.Errorf("version %d accepted = %v, want %v", n, v.Accepted, want)
		}
	}
}

// TestDocVersionsAsBlocks: every version of a document and its open candidate
// read as the blocks of their own Markdown, and each version says whether it
// was accepted (WL-REQ-1910, WL-REQ-1911).
func TestDocVersionsAsBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	first := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "spec", Number: 26, Slug: "026-y", Body: docSpecBody})
	if rr := doReq(t, h, http.MethodGet, docPath(first.ID, ""), token, nil); strings.Contains(rr.Body.String(), "last_accepted_version") {
		t.Errorf("first draft says last_accepted_version: %s", rr.Body)
	}

	spec := acceptedSpec(t, h, token, "proj", "025-x", 25)
	revise := func(body string) {
		t.Helper()
		if rr := doReq(t, h, http.MethodPost, docPath(spec.ID, "/revise"), token, nil); rr.Code != http.StatusOK {
			t.Fatalf("revise = %d %s", rr.Code, rr.Body)
		}
		if rr := doReq(t, h, http.MethodPut, docPath(spec.ID, "/revision"), token, model.UpdateDocBodyInput{Body: model.Markdown(noHeader(t, body))}); rr.Code != http.StatusOK {
			t.Fatalf("update revision = %d %s", rr.Code, rr.Body)
		}
	}
	added := docSpecBody + "\n## 3. Added {#sec-3}\n\n- Added\n- body\n"
	revise(added)
	if rr := doReq(t, h, http.MethodPost, docPath(spec.ID, "/revision/accept"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept revision = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodGet, docPath(spec.ID, "?body=candidate"), token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("candidate with none open = %d, want 404", rr.Code)
	}
	revise(added + "\nOpen words.\n")

	check := func(path string) string {
		t.Helper()
		rr := doReq(t, h, http.MethodGet, path, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rr.Code, rr.Body)
		}
		var got struct {
			model.BlocksBody
			Body string `json:"body"`
		}
		decodeInto(t, rr, &got)
		want, err := mdblocks.Parse([]byte(got.Body), mdblocks.Subject("doc"))
		if err != nil {
			t.Fatal(err)
		}
		g, _ := json.Marshal(got.Blocks)
		w, _ := json.Marshal(want)
		if len(got.Blocks) == 0 || string(g) != string(w) || got.BodySHA256 != sha(got.Body) {
			t.Errorf("%s: blocks\n%s\nwant\n%s", path, g, w)
		}
		return got.Body
	}
	v1, v2 := check(docPath(spec.ID, "/versions/1?as=blocks")), check(docPath(spec.ID, "/versions/2?as=blocks"))
	candidate, current := check(docPath(spec.ID, "?as=blocks&body=candidate")), check(docPath(spec.ID, "?as=blocks"))
	if strings.Contains(v1, "Added") || !strings.Contains(v2, "Added") || strings.Contains(current, "Open words") || !strings.Contains(candidate, "Open words") {
		t.Errorf("bodies: v1 %q\nv2 %q\ncurrent %q\ncandidate %q", v1, v2, current, candidate)
	}
	// Nothing but the new words may differ, or a comparison marks every heading
	if got := strings.Replace(candidate, "\nOpen words.\n", "", 1); got != current {
		t.Errorf("candidate %q\nwant %q and the new words", candidate, current)
	}

	if got := acceptedOf(t, h, token, docPath(spec.ID, "/versions")); len(got) != 2 || !got[1] || !got[2] {
		t.Errorf("versions = %v, want both accepted", got)
	}
	var d model.DocDetail
	decodeInto(t, doReq(t, h, http.MethodGet, docPath(spec.ID, ""), token, nil), &d)
	if d.LastAcceptedVersion != 2 {
		t.Errorf("last accepted = %d, want 2", d.LastAcceptedVersion)
	}
	for path, want := range map[string]int{
		"/versions/3?as=blocks": http.StatusNotFound,
		"/versions/1?as=html":   http.StatusUnprocessableEntity,
		"?body=draft":           http.StatusUnprocessableEntity,
	} {
		if rr := doReq(t, h, http.MethodGet, docPath(spec.ID, path), token, nil); rr.Code != want {
			t.Errorf("%s = %d, want %d", path, rr.Code, want)
		}
	}
}

// TestCandidateShowsRulesAsTheyLand: a rule accepted after the candidate
// opened, which the candidate left alone, reads as its new text in the
// candidate too, so a comparison does not show it reverted (WL-REQ-1298).
func TestCandidateShowsRulesAsTheyLand(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	spec := acceptedSpec(t, h, token, "proj", "025-x", 25)
	do := func(method, path string, in any) {
		t.Helper()
		if rr := doReq(t, h, method, path, token, in); rr.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, rr.Code, rr.Body)
		}
	}
	read := func(query string) string {
		t.Helper()
		var d model.DocDetail
		decodeInto(t, doReq(t, h, http.MethodGet, docPath(spec.ID, query), token, nil), &d)
		return string(d.Body)
	}
	do(http.MethodPost, docPath(spec.ID, "/revise"), nil)
	stored := noHeader(t, docSpecBody)
	do(http.MethodPut, docPath(spec.ID, "/revision"), model.UpdateDocBodyInput{Body: model.Markdown(strings.Replace(stored, "Model body.", "Model body, revised.", 1))})
	refs := regexp.MustCompile(`\((WL-[A-Z]+-\d+)\)`).FindAllStringSubmatch(read(""), -1)
	if len(refs) != 2 {
		t.Fatalf("refs = %v in\n%s", refs, read(""))
	}
	do(http.MethodPut, "/api/v1/rules/"+refs[0][1], model.EditRuleInput{Heading: "Reach", Body: "Scope body, wider."})
	do(http.MethodPost, "/api/v1/rules/"+refs[0][1]+"/accept", nil)

	want := strings.Replace(read(""), "Model body.", "Model body, revised.", 1)
	if !strings.Contains(want, "## 1. Reach (") || !strings.Contains(want, "Scope body, wider.") {
		t.Fatalf("the document does not show the accepted rule:\n%s", want)
	}
	if got := read("?body=candidate"); got != want {
		t.Errorf("candidate\n%s\nwant\n%s", got, want)
	}
	do(http.MethodPost, docPath(spec.ID, "/revision/accept"), nil)
	if got := read(""); got != want {
		t.Errorf("landed\n%s\nwant\n%s", got, want)
	}
}
