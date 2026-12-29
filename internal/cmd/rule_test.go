package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRuleEditRequiresFile covers the one required flag: no --file, no
// network call, straight refusal.
func TestRuleEditRequiresFile(t *testing.T) {
	out, err := runLode(t, "rule", "edit", "WL-RULE-1")
	if err == nil {
		t.Fatalf("lode rule edit WL-RULE-1 (no --file) succeeded\noutput: %s", out)
	}
	want := `no file: pass a path, or "-" to read the body from stdin`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestRuleEditOnAcceptedNamesTheAccept: the edit added a draft version the
// arranging spec does not show yet (WL-REQ-1298), so the command names
// the accept that moves it.
func TestRuleEditOnAcceptedNamesTheAccept(t *testing.T) {
	accepted := model.Rule{
		Ref: "WL-RULE-1", Heading: "Sub", Body: "\nNew text.\n",
		Status: "draft", Version: 2,
		ArrangedIn: []model.RuleArrangement{{DocRef: "WL-SPEC-12", Anchor: "sec-1.1", Depth: 3, RuleVersion: 1}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(accepted)
	})
	mux.HandleFunc("PUT /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(accepted)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	file := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(file, []byte("New text.\n"), 0o600); err != nil {
		t.Fatalf("write fixture body: %v", err)
	}

	out, err := runLode(t, "rule", "edit", "WL-RULE-1", "--file", file)
	if err != nil {
		t.Fatalf("lode rule edit: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "lode rule accept WL-RULE-1") {
		t.Fatalf("output = %q; want it to name the accept that moves the specs", out)
	}

	out, err = runLode(t, "rule", "edit", "WL-RULE-1", "--file", file, "--json")
	if err != nil {
		t.Fatalf("lode rule edit --json: %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "lode rule accept") {
		t.Fatalf("--json output carries the notice: %q", out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatalf("--json output is not valid JSON: %q", out)
	}
}

// TestRuleEditDraftSaysNothingExtra: a draft spec arranging the draft
// version shows the write at once, so the notice above must not appear.
func TestRuleEditDraftSaysNothingExtra(t *testing.T) {
	mux := http.NewServeMux()
	reply := model.Rule{
		Ref: "WL-RULE-1", Heading: "Sub", Body: "\nNew text.\n\n", Status: "draft", Version: 1,
		ArrangedIn: []model.RuleArrangement{{DocRef: "WL-SPEC-12", Anchor: "sec-1.1", Depth: 3, RuleVersion: 1}},
	}
	mux.HandleFunc("GET /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reply)
	})
	mux.HandleFunc("PUT /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reply)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	file := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(file, []byte("New text.\n"), 0o600); err != nil {
		t.Fatalf("write fixture body: %v", err)
	}
	out, err := runLode(t, "rule", "edit", "WL-RULE-1", "--file", file)
	if err != nil {
		t.Fatalf("lode rule edit: %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "lode rule accept") {
		t.Fatalf("draft edit printed the accept notice: %q", out)
	}
}

// TestRuleEditReadsStdin: --file - reads the body from stdin, the way
// every sibling body-taking command does.
func TestRuleEditReadsStdin(t *testing.T) {
	var putBody model.EditRuleInput
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-1", Heading: "Sub", Status: "draft", Version: 1})
	})
	mux.HandleFunc("PUT /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
			t.Fatalf("decode PUT body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-1", Heading: putBody.Heading, Body: putBody.Body, Status: "draft", Version: 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLodeIn(t, strings.NewReader("Piped body.\n"), "rule", "edit", "WL-RULE-1", "--file", "-")
	if err != nil {
		t.Fatalf("lode rule edit --file -: %v\noutput: %s", err, out)
	}
	if putBody.Body != "Piped body.\n" {
		t.Fatalf("PUT body = %q; want the piped text", putBody.Body)
	}
}

// TestRuleEditResolvesHeadingLocally covers the decided fix: when
// --heading is omitted, the current heading is fetched and used, and that
// resolution never leaks into a later invocation. Two calls in the same
// process, against two different current headings, must each pick up their
// own server response rather than the first call's.
func TestRuleEditResolvesHeadingLocally(t *testing.T) {
	heading := "Heading A"
	var putBody model.EditRuleInput
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-1", Heading: model.Markdown(heading), Status: "draft", Version: 1})
	})
	mux.HandleFunc("PUT /api/v1/rules/WL-RULE-1", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
			t.Fatalf("decode PUT body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-1", Heading: putBody.Heading, Body: putBody.Body, Status: "draft", Version: 2})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	file := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(file, []byte("New body text.\n"), 0o600); err != nil {
		t.Fatalf("write fixture body: %v", err)
	}

	out, err := runLode(t, "rule", "edit", "WL-RULE-1", "--file", file)
	if err != nil {
		t.Fatalf("lode rule edit WL-RULE-1 --file %s: %v\noutput: %s", file, err, out)
	}
	if putBody.Heading != "Heading A" {
		t.Fatalf("PUT heading = %q; want %q", putBody.Heading, "Heading A")
	}
	if !strings.Contains(out, "Heading A") {
		t.Fatalf("output = %q; want it to render the resolved heading", out)
	}

	heading = "Heading B"
	out, err = runLode(t, "rule", "edit", "WL-RULE-1", "--file", file)
	if err != nil {
		t.Fatalf("lode rule edit WL-RULE-1 --file %s (2nd run): %v\noutput: %s", file, err, out)
	}
	if putBody.Heading != "Heading B" {
		t.Fatalf("2nd run PUT heading = %q; want %q (not the 1st run's leaked value)", putBody.Heading, "Heading B")
	}
}

// TestRuleVersionsCommand covers `lode rule versions <ref>` rendering
// the version-history table.
func TestRuleVersionsCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/rules/WL-RULE-1/versions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[{"version":2,"heading":"Sub","created_at":"2026-09-22T10:00:00Z"},{"version":1,"heading":"Sub","created_at":"2026-09-21T10:00:00Z"}]`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "rule", "versions", "WL-RULE-1")
	if err != nil {
		t.Fatalf("lode rule versions WL-RULE-1: %v\noutput: %s", err, out)
	}
	if !strings.HasPrefix(out, "VERSION") || !strings.Contains(out, "2") || !strings.Contains(out, "1") {
		t.Fatalf("output = %q; want a version table with both versions", out)
	}
}

// TestRuleReferrersCommand covers `lode rule referrers <ref>`: one row per edge,
// with the substantive entries marked (WL-REQ-1974).
func TestRuleReferrersCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/rules/WL-REQ-1/referrers" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"referrers":[
			{"kind":"rule","ref":"WL-REQ-2","edge":"amends","title":"Newer","status":"accepted","substantive":true},
			{"kind":"task","ref":"WL-7","edge":"governedBy","title":"Build it","status":"ready","substantive":false}]}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "rule", "referrers", "WL-REQ-1")
	if err != nil {
		t.Fatalf("lode rule referrers WL-REQ-1: %v\noutput: %s", err, out)
	}
	var rows []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		rows = append(rows, strings.Join(strings.Fields(l), " "))
	}
	want := []string{"KIND REF EDGE STATUS SUBSTANTIVE TITLE", "rule WL-REQ-2 amends accepted yes Newer", "task WL-7 governedBy ready - Build it"}
	if !slices.Equal(rows, want) {
		t.Errorf("rows = %q, want %q", rows, want)
	}
}

// TestRuleSupersedeCommand covers `lode rule supersede --map <file>
// --project <p>` end to end: it reads the map, posts it to the project's
// supersede route, and renders the result.
func TestRuleSupersedeCommand(t *testing.T) {
	var posted model.SupersedeInput
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects/cow/rules/supersede" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
			t.Fatalf("decode POST body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.SupersedeResult{
			Entries:   []model.SupersedeResolved{{Old: "WL-RULE-2", New: []string{"WL-RULE-4", "WL-RULE-5"}}, {Old: "WL-RULE-3"}},
			Withdrawn: 2, Edges: 2,
		})
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	file := filepath.Join(t.TempDir(), "map.txt")
	mapBody := "# a comment\nWL-RULE-2 -> WL-RULE-4 WL-RULE-5\nWL-RULE-3 ->\n"
	if err := os.WriteFile(file, []byte(mapBody), 0o600); err != nil {
		t.Fatalf("write fixture map: %v", err)
	}

	out, err := runLode(t, "rule", "supersede", "--map", file, "--project", "cow")
	if err != nil {
		t.Fatalf("lode rule supersede: %v\noutput: %s", err, out)
	}
	if len(posted.Entries) != 2 || posted.Entries[0].Old != "WL-RULE-2" || len(posted.Entries[0].New) != 2 {
		t.Fatalf("posted entries = %+v", posted.Entries)
	}
	if posted.DryRun {
		t.Errorf("posted DryRun = true, want false")
	}
	if !strings.Contains(out, "WL-RULE-2 -> WL-RULE-4, WL-RULE-5") || !strings.Contains(out, "WL-RULE-3 ->") ||
		!strings.Contains(out, "withdrawn 2, edges 2") {
		t.Fatalf("output = %q; want the rendered entries and counts", out)
	}
	if strings.Contains(out, "dry run:") {
		t.Fatalf("output = %q; want no dry-run prefix on an applied map", out)
	}

	out, err = runLode(t, "rule", "supersede", "--project", "cow")
	if err == nil {
		t.Fatalf("supersede with no --map succeeded\noutput: %s", out)
	}
	want := `no map: pass --map <file>, or "-" to read it from stdin`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestRuleLinkDependencyKinds covers --build-depends-on, --spec-depends-on
// and --deploy-depends-on on link and unlink, and --needs refused before any request (WL-REQ-1901).
func TestRuleLinkDependencyKinds(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in model.RuleEdgeInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got = append(got, r.Method+" "+r.URL.Path+" "+in.Type+" "+in.To)
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(in)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	for _, verb := range []string{"link", "unlink"} {
		for _, flag := range []string{"--build-depends-on", "--spec-depends-on", "--deploy-depends-on"} {
			if out, err := runLode(t, "rule", verb, "WL-REQ-1", flag, "WL-REQ-3"); err != nil {
				t.Fatalf("lode rule %s %s: %v\noutput: %s", verb, flag, err, out)
			}
		}
		for _, args := range [][]string{{"--needs", "WL-REQ-3"}, {"--needs=WL-REQ-3"}} {
			_, err := runLode(t, append([]string{"rule", verb, "WL-REQ-1"}, args...)...)
			if err == nil || !strings.Contains(err.Error(), "--spec-depends-on") {
				t.Errorf("lode rule %s %v: %v, want an error naming --spec-depends-on", verb, args, err)
			}
		}
		if _, err := runLode(t, "rule", verb, "WL-REQ-1", "--bogus", "x"); err == nil || strings.Contains(err.Error(), "--spec-depends-on") {
			t.Errorf("lode rule %s --bogus: %v, want the plain unknown-flag error", verb, err)
		}
	}
	want := []string{
		"POST /api/v1/rules/WL-REQ-1/edges buildDependsOn WL-REQ-3",
		"POST /api/v1/rules/WL-REQ-1/edges specDependsOn WL-REQ-3",
		"POST /api/v1/rules/WL-REQ-1/edges deployDependsOn WL-REQ-3",
		"DELETE /api/v1/rules/WL-REQ-1/edges buildDependsOn WL-REQ-3",
		"DELETE /api/v1/rules/WL-REQ-1/edges specDependsOn WL-REQ-3",
		"DELETE /api/v1/rules/WL-REQ-1/edges deployDependsOn WL-REQ-3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

// TestParseSupersedeMap covers the map parser: a comment line, a blank line,
// a many-successor entry, a withdraw-only entry, and a malformed line naming
// its line number.
func TestParseSupersedeMap(t *testing.T) {
	in := "# a comment\n\nWL-RULE-1 -> WL-RULE-2 WL-RULE-3\nWL-RULE-4 ->\n  # indented comment\n"
	entries, err := parseSupersedeMap(in)
	if err != nil {
		t.Fatalf("parseSupersedeMap: %v", err)
	}
	want := []model.SupersedeEntry{
		{Old: "WL-RULE-1", New: []string{"WL-RULE-2", "WL-RULE-3"}},
		{Old: "WL-RULE-4", New: nil},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("entries = %+v, want %+v", entries, want)
	}

	_, err = parseSupersedeMap("WL-RULE-1 -> WL-RULE-2\nWL-RULE-3 WL-RULE-4\n")
	if err == nil {
		t.Fatal("malformed line (no \"->\") did not error")
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error = %q, want it to name line 2", err.Error())
	}

	_, err = parseSupersedeMap(" -> WL-RULE-2\n")
	if err == nil {
		t.Fatal("empty left side did not error")
	}
}

// TestRuleAddAndAcceptCommands: add posts the heading, body, tags, kind and
// resolved project; accept posts to the rule's accept route.
func TestRuleAddAndAcceptCommands(t *testing.T) {
	var posted model.AddRuleInput
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/api/v1/rules" {
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Fatalf("decode POST body: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-7", Heading: "H", Kind: "invariant", Status: "draft", Version: 1})
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	file := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(file, []byte("Body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runLode(t, "rule", "add", "--heading", "H", "--file", file, "--tag", "a", "--tag", "b", "--kind", "invariant", "--project", "cow")
	if err != nil {
		t.Fatalf("lode rule add: %v\noutput: %s", err, out)
	}
	want := model.AddRuleInput{Project: "cow", Heading: "H", Body: "Body.\n", Tags: []string{"a", "b"}, Kind: "invariant"}
	if !reflect.DeepEqual(posted, want) {
		t.Errorf("posted = %+v, want %+v", posted, want)
	}
	if !strings.Contains(out, "WL-RULE-7") {
		t.Errorf("output = %q, want the rule ref", out)
	}
	if _, err := runLode(t, "rule", "accept", "WL-RULE-7"); err != nil {
		t.Fatal(err)
	}
	if last := paths[len(paths)-1]; last != "POST /api/v1/rules/WL-RULE-7/accept" {
		t.Errorf("accept called %s", last)
	}
	if _, err := runLode(t, "rule", "add", "--file", file, "--project", "cow"); err == nil || err.Error() != "no heading: pass --heading <text>" {
		t.Errorf("add without heading: err = %v", err)
	}
}

// TestRuleLint covers `lode rule lint` end to end: a positional reference is
// named with its rule in both human and --json output, and the command exits
// non-zero while such a finding exists; a clean project exits zero
// (WL-REQ-1367).
func TestRuleLint(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	specFile := writeDocFile(t, "---\nstatus: draft\n---\n# S\n\n## 1. A {#sec-1}\n\nAs said above.\n")
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec", "--slug", "s", "--file", specFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}
	out, err := runLode(t, "rule", "lint", "--project", "proj")
	if err == nil {
		t.Fatalf("rule lint: err = nil, want non-zero exit\noutput: %s", out)
	}
	if !strings.Contains(out, "positional-reference") || !strings.Contains(out, "REQ-1") || !strings.Contains(out, "above") {
		t.Errorf("rule lint output = %q, want the positional reference named with its rule", out)
	}
	out, _ = runLode(t, "rule", "lint", "--project", "proj", "--json")
	var l model.RuleLint
	if err := json.Unmarshal([]byte(out), &l); err != nil || l.Rules != 1 || len(l.Findings) != 1 {
		t.Errorf("rule lint --json = %q (%v)", out, err)
	}
	if _, _, err := c.CreateProject(context.Background(), model.CreateProjectInput{ID: "clean", Name: "Clean", Key: "CLEAN"}); err != nil {
		t.Fatalf("create project clean: %v", err)
	}
	if out, err := runLode(t, "rule", "lint", "--project", "clean"); err != nil {
		t.Errorf("rule lint (clean project): %v\noutput: %s", err, out)
	}
}

// TestRuleArrangeAndUnarrangeCommands: arrange posts the rule and position
// to the spec's rules route; unarrange deletes the rule from it.
func TestRuleArrangeAndUnarrangeCommands(t *testing.T) {
	var posted model.ArrangeRuleInput
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				t.Fatalf("decode POST body: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-REQ-3", Heading: "H", Status: "accepted", Version: 1})
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	if out, err := runLode(t, "rule", "arrange", "7", "WL-REQ-3", "--under", "sec-2"); err != nil {
		t.Fatalf("lode rule arrange: %v\noutput: %s", err, out)
	}
	if want := (model.ArrangeRuleInput{Rule: "WL-REQ-3", Under: "sec-2"}); posted != want {
		t.Errorf("posted = %+v, want %+v", posted, want)
	}
	if _, err := runLode(t, "rule", "unarrange", "7", "WL-REQ-3"); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/v1/docs/7/rules", "DELETE /api/v1/docs/7/rules/WL-REQ-3"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("called %v, want %v", paths, want)
	}
	if _, err := runLode(t, "rule", "arrange", "7", "WL-REQ-3", "--after", "sec-1", "--under", "sec-2"); err == nil {
		t.Error("--after with --under did not error")
	}
}

// TestRuleTermsCommand covers `lode rule terms --project <p>`: it reads the
// project's terms route and prints each slug with its rule.
func TestRuleTermsCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects/cow/terms" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]model.Term{{Slug: "edge-agent", Rule: model.Rule{Ref: "WL-RULE-7", Status: "accepted", Heading: "Edge Agent",
			ConceptIRI: "https://worklode.io/ns/concept/runtime"}}})
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "rule", "terms", "--project", "cow")
	if err != nil {
		t.Fatalf("lode rule terms: %v\noutput: %s", err, out)
	}
	for _, want := range []string{"SLUG", "edge-agent", "WL-RULE-7", "Edge Agent", "https://worklode.io/ns/concept/runtime"} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q; want %q", out, want)
		}
	}
}

// TestRuleSetConcept: --concept sends the IRI, and --concept "" sends an
// empty one, which clears it.
func TestRuleSetConcept(t *testing.T) {
	var got []model.RuleMetaInput
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in model.RuleMetaInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatalf("decode PATCH body: %v", err)
		}
		got = append(got, in)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model.Rule{Ref: "WL-RULE-1"})
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	const iri = "https://worklode.io/ns/concept/requirement"
	for _, arg := range []string{iri, ""} {
		if out, err := runLode(t, "rule", "set", "WL-RULE-1", "--concept", arg); err != nil {
			t.Fatalf("lode rule set --concept %q: %v\noutput: %s", arg, err, out)
		}
	}
	if len(got) != 2 || got[0].Concept == nil || *got[0].Concept != iri || got[0].Kind != nil ||
		got[1].Concept == nil || *got[1].Concept != "" {
		t.Errorf("patched = %+v", got)
	}
}

// TestDocAndRuleEditNormalise: a draft written through `lode doc edit` and
// `lode rule edit` reads back normalised (WL-REQ-1867).
func TestDocAndRuleEditNormalise(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	const raw, norm = "para one\nwrapped here\n\n* star bullet\n", "para one wrapped here\n\n- star bullet\n"

	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec", "--slug", "norm",
		"--file", writeDocFile(t, "# Norm\n\n## 1. One {#sec-1}\n\nx\n"), "--json")
	if err != nil {
		t.Fatalf("doc add: %v\n%s", err, out)
	}
	id := strconv.FormatInt(docJSON(t, out).ID, 10)

	if out, err := runLode(t, "doc", "edit", id, "--file", writeDocFile(t, "# Norm\n\n"+raw+"\n## 1. One {#sec-1}\n\nx\n")); err != nil {
		t.Fatalf("doc edit: %v\n%s", err, out)
	}
	out, err = runLode(t, "doc", "show", id, "--json")
	if err != nil {
		t.Fatalf("doc show: %v\n%s", err, out)
	}
	if body := string(docJSON(t, out).Body); !strings.Contains(body, "# Norm\n\n"+norm+"\n## 1.") {
		t.Errorf("doc body after edit:\n%q", body)
	}

	if out, err := runLode(t, "rule", "edit", "PROJ-REQ-1", "--file", writeDocFile(t, raw)); err != nil {
		t.Fatalf("rule edit: %v\n%s", err, out)
	}
	out, err = runLode(t, "rule", "show", "PROJ-REQ-1", "--json")
	if err != nil {
		t.Fatalf("rule show: %v\n%s", err, out)
	}
	var r model.Rule
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("decode rule %q: %v", out, err)
	}
	if string(r.Body) != "\n"+norm {
		t.Errorf("rule body after edit = %q", r.Body)
	}
}

// TestBodyEditsSendNoEditorChecks: `lode rule edit` and `lode task edit` send
// no if_body_sha256 and no lock_session, so a held lock never refuses them
// (WL-REQ-1868).
func TestBodyEditsSendNoEditorChecks(t *testing.T) {
	var sent []string
	record := func(reply any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			sent = append(sent, r.Method+" "+string(b))
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(reply)
		}
	}
	rule := model.Rule{Ref: "WL-RULE-1", Heading: "H", Body: "\nx\n", Status: "draft", Version: 1}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/rules/WL-RULE-1", record(rule))
	mux.HandleFunc("PUT /api/v1/rules/WL-RULE-1", record(rule))
	mux.HandleFunc("PATCH /api/v1/tasks/WL-1", record(model.Task{ID: "WL-1", Title: "T"}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	if out, err := runLode(t, "rule", "edit", "WL-RULE-1", "--file", writeDocFile(t, "x\n")); err != nil {
		t.Fatalf("rule edit: %v\n%s", err, out)
	}
	if out, err := runLode(t, "task", "edit", "WL-1", "--body", "y"); err != nil {
		t.Fatalf("task edit: %v\n%s", err, out)
	}
	writes := 0
	for _, s := range sent {
		if strings.HasPrefix(s, "GET") {
			continue
		}
		writes++
		if strings.Contains(s, "if_body_sha256") || strings.Contains(s, "lock_session") {
			t.Errorf("edit carries an editor check: %s", s)
		}
	}
	if writes != 2 {
		t.Fatalf("writes = %d, want 2: %q", writes, sent)
	}
}

// TestRuleListHidesTerminalByDefault: only a list with no --status asks the
// server to hide withdrawn and superseded rules (WL-REQ-1639).
func TestRuleListHidesTerminalByDefault(t *testing.T) {
	var query url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/rules" {
			query = r.URL.Query()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	for _, tc := range []struct{ status, hide string }{{"", "true"}, {"all", ""}, {"withdrawn", ""}} {
		args := []string{"rule", "list", "--project", "cow"}
		if tc.status != "" {
			args = append(args, "--status", tc.status)
		}
		if out, err := runLode(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if query.Get("status") != tc.status || query.Get("hide_terminal") != tc.hide {
			t.Errorf("%v sent %v", args, query)
		}
	}
}
