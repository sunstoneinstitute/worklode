package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		arg  string
		kind targetKind
		typ  string
	}{
		{"12", targetTask, ""},
		{"WL-12", targetTask, ""},
		{"WL-SPEC-23", targetDoc, ""},
		{"WL-ADR-7", targetDoc, ""},
		{"WL-SPEC-14#sec-2.1", targetDoc, ""},
		{"WL-SPEC-14#sec-a_b", targetDoc, ""},
		{"WL-PLAN-7", targetDoc, ""},
		{"WL-MILE-2", targetMilestone, ""},
		{"WL-DEL-3", targetDeliverable, ""},
		{"WL-RULE-12", targetRule, ""},
		{"XX-FOO-3", targetUnknownType, "FOO"},
		{"WL-SPEC-0", targetDoc, ""},
		// Doc-ref shapes: slugs, number forms, paths — resolveDocRef owns
		// the grammar, classify only the silhouette, so a lowercase
		// near-miss ("wl-12", "garbage") is a doc lookup that misses, not a
		// grammar error here.
		{"design-doc-queries", targetDoc, ""},
		{"025-documents-in-the-backbone", targetDoc, ""},
		{"docs/specs/025-documents-in-the-backbone.md", targetDoc, ""},
		{"014-fixture.md#sec-2", targetDoc, ""},
		{"wl-12", targetDoc, ""},
		{"garbage", targetDoc, ""},
		{"NO-SPEC", targetUnclassified, ""},
		{"WL_12", targetUnclassified, ""},
	}
	for _, tc := range cases {
		t.Run(tc.arg, func(t *testing.T) {
			got := classify(tc.arg)
			if got.Kind != tc.kind {
				t.Fatalf("classify(%q).Kind = %v; want %v", tc.arg, got.Kind, tc.kind)
			}
			if got.Type != tc.typ {
				t.Fatalf("classify(%q).Type = %q; want %q", tc.arg, got.Type, tc.typ)
			}
		})
	}
}

// docFixtureNumber reads a document's corpus number off the leading digits of
// its slug, the same way the corpus import did.
var docFixtureNumber = regexp.MustCompile(`^(\d+)-`)

// setupDocServer stands up everything a SPEC/ADR `lode show` needs: a fake
// $HOME holding a repo whose .worklode/config.toml sets current_project (and,
// when projectKey is non-empty, project_key), chdir'd into, plus a stub
// backbone serving GET /api/v1/docs and GET /api/v1/docs/{id}. It returns the
// repo path.
//
// files is keyed by the corpus filename a document once had on disk, because
// that name minus ".md" is exactly the slug the backbone stores (docimport.go)
// — so the ref forms that key off a filename and off a slug are the same
// strings here. Kind comes from the body's frontmatter and the number from the
// filename, as the import derived them. Nothing is written to disk: `lode
// show` must work in a checkout with no documents in it.
func setupDocServer(t *testing.T, projectKey string, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir repo config dir: %v", err)
	}
	content := "current_project = \"proj\"\n"
	if projectKey != "" {
		content += "project_key = \"" + projectKey + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
	t.Chdir(repo)

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	docs := make([]model.Doc, 0, len(names))
	bodies := make(map[int64]string, len(names))
	for i, name := range names {
		id := int64(i + 1)
		slug := strings.TrimSuffix(name, ".md")
		kind := "spec"
		parsed, err := designdoc.Parse([]byte(files[name]))
		if err != nil {
			t.Fatalf("parse fixture %s: %v", name, err)
		}
		number := 0
		if m := docFixtureNumber.FindStringSubmatch(slug); m != nil {
			number, _ = strconv.Atoi(m[1])
		}
		// A `kind: adr` fixture stands for a former ADR: a spec 100 past its
		// old number, reachable by <KEY>-ADR-<n> (WL-REQ-1357).
		formerADR := 0
		if parsed.Frontmatter != nil && parsed.Frontmatter.Kind == "adr" {
			formerADR, number = number, number+100
		}
		docs = append(docs, model.Doc{
			ID: id, Project: "proj", Kind: kind, Number: number, FormerADR: formerADR,
			Slug: slug, Title: model.Markdown(slug), Status: "accepted", Version: 1,
		})
		bodies[id] = files[name]
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/docs", func(w http.ResponseWriter, r *http.Request) {
		// The real list blanks bodies (withoutDocBodies); a resolver that
		// leaned on them would pass here otherwise.
		listed := make([]model.Doc, len(docs))
		copy(listed, docs)
		writeTestJSON(t, w, model.DocListResponse{Docs: listed})
	})
	// Tier 2 (WL-REQ-199, WL-276) resolves a foreign key through the project
	// list; this stub knows only its own project, so any foreign key stays
	// tier-3 unresolved, which is what the single-project tests assert.
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(t, w, model.ProjectListResponse{Projects: []model.Project{
			{ID: "proj", Name: "proj", Key: projectKey},
		}})
	})
	mux.HandleFunc("GET /api/v1/docs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		for _, d := range docs {
			if d.ID != id {
				continue
			}
			d.Body = model.Markdown(bodies[id])
			// One outgoing and one incoming ref, so `show --json` has both to carry.
			writeTestJSON(t, w, model.DocDetail{Doc: d, InlineRefs: model.InlineRefs{
				Out: []model.InlineRef{{FromKind: model.NodeKind("doc"), FromID: strconv.FormatInt(id, 10), Field: "body", ToKind: model.NodeKind("rule"), ToID: "1", ToRef: "WL-REQ-1", Lines: []int{3}, Source: "manual"}},
				In:  []model.InlineRef{{FromKind: model.NodeKind("task"), FromID: "WL-9", Field: "body", ToKind: model.NodeKind("doc"), ToID: strconv.FormatInt(id, 10), Lines: []int{1}, Source: "manual"}},
			}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "test-token")
	return repo
}

// writeTestJSON serializes v as a stub server's JSON response body.
func writeTestJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode stub response: %v", err)
	}
}

const fixtureSpec = `---
status: accepted
covers: NO-SPEC
---
# Spec 14 — Fixture

Intro text.

## 1. First {#sec-1}

Body of section 1.

### 1.1 Nested {#sec-1.1}

Body of nested section.

## 2. Second {#sec-2}

Body of section 2.
`

func TestShowTaskDispatch(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Shown via dispatcher")
	setupRepoConfig(t, "proj")

	// Full id.
	out, err := runLode(t, "show", task.ID, "--json")
	if err != nil {
		t.Fatalf("lode show %s: %v\noutput: %s", task.ID, err, out)
	}
	var got model.Task
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if got.ID != task.ID {
		t.Fatalf("lode show %s = %+v; want id %s", task.ID, got, task.ID)
	}

	// Bare number, scoped by current_project.
	number := task.ID[strings.LastIndex(task.ID, "-")+1:]
	out, err = runLode(t, "show", number, "--json")
	if err != nil {
		t.Fatalf("lode show %s: %v\noutput: %s", number, err, out)
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if got.ID != task.ID {
		t.Fatalf("lode show %s = %+v; want id %s", number, got, task.ID)
	}
}

// TestShowSpecFlagEquivalence covers the rework's central equivalence claim:
// `--spec <n>` must produce exactly what the typed positional id produces.
func TestShowSpecFlagEquivalence(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	outFlag, err := runLode(t, "show", "--spec", "14")
	if err != nil {
		t.Fatalf("lode show --spec 14: %v\noutput: %s", err, outFlag)
	}
	if outFlag != fixtureSpec {
		t.Fatalf("show --spec 14 output = %q; want the fixture verbatim (%q)", outFlag, fixtureSpec)
	}

	outPositional, err := runLode(t, "show", "WL-SPEC-14")
	if err != nil {
		t.Fatalf("lode show WL-SPEC-14: %v\noutput: %s", err, outPositional)
	}
	if outFlag != outPositional {
		t.Fatalf("show --spec 14 = %q; want it to match positional WL-SPEC-14 = %q", outFlag, outPositional)
	}

	outKind, err := runLode(t, "show", "--kind", "spec", "14")
	if err != nil {
		t.Fatalf("lode show --kind spec 14: %v\noutput: %s", err, outKind)
	}
	if outKind != outFlag {
		t.Fatalf("show --kind spec 14 = %q; want it to match --spec 14 = %q", outKind, outFlag)
	}
}

func TestShowDispatchesSpecToDocShow(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14")
	if err != nil {
		t.Fatalf("lode show WL-SPEC-14: %v\noutput: %s", err, out)
	}
	if out != fixtureSpec {
		t.Fatalf("show output = %q; want the fixture verbatim", out)
	}
}

// setupCrossProjectDocServer stands up a backbone stub knowing two projects
// — "proj" (key WL) with fixture spec 14, and "cms" (key CMS) with fixture
// spec 4 — filtering GET /api/v1/docs by ?project= and serving GET
// /api/v1/projects, which is what WL-REQ-199's tier 2 resolves through. The
// repo config binds the checkout to "proj"/WL.
func setupCrossProjectDocServer(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"),
		[]byte("current_project = \"proj\"\nproject_key = \"WL\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	docs := []model.Doc{
		{ID: 1, Project: "proj", Kind: "spec", Number: 14, Slug: "014-fixture", Title: "014-fixture", Status: "accepted", Version: 1},
		{ID: 2, Project: "cms", Kind: "spec", Number: 4, Slug: "004-cms-doc", Title: "004-cms-doc", Status: "accepted", Version: 1},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(t, w, model.ProjectListResponse{Projects: []model.Project{
			{ID: "proj", Name: "Proj", Key: "WL"},
			{ID: "cms", Name: "CMS", Key: "CMS"},
		}})
	})
	mux.HandleFunc("GET /api/v1/docs", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		var listed []model.Doc
		for _, d := range docs {
			if project == "" || d.Project == project {
				listed = append(listed, d)
			}
		}
		writeTestJSON(t, w, model.DocListResponse{Docs: listed})
	})
	mux.HandleFunc("GET /api/v1/docs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		for _, d := range docs {
			if d.ID == id {
				d.Body = fixtureSpec
				// One outgoing and one incoming ref, so `show --json` has both to carry.
				writeTestJSON(t, w, model.DocDetail{Doc: d, InlineRefs: model.InlineRefs{
					Out: []model.InlineRef{{FromKind: model.NodeKind("doc"), FromID: strconv.FormatInt(id, 10), Field: "body", ToKind: model.NodeKind("rule"), ToID: "1", ToRef: "WL-REQ-1", Lines: []int{3}, Source: "manual"}},
					In:  []model.InlineRef{{FromKind: model.NodeKind("task"), FromID: "WL-9", Field: "body", ToKind: model.NodeKind("doc"), ToID: strconv.FormatInt(id, 10), Lines: []int{1}, Source: "manual"}},
				}})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "test-token")
}

// TestShowResolvesForeignShorthand covers WL-REQ-199 tier 2 going live
// (WL-276): a shorthand whose key belongs to another registered project
// resolves against that project's backbone docs; a known key with a missing
// document is a defect; only an unknown key still prints tier 3's
// unresolved line.
func TestShowResolvesForeignShorthand(t *testing.T) {
	setupCrossProjectDocServer(t)

	out, err := runLode(t, "show", "CMS-SPEC-4")
	if err != nil {
		t.Fatalf("lode show CMS-SPEC-4: %v\noutput: %s", err, out)
	}
	if out != fixtureSpec {
		t.Fatalf("show CMS-SPEC-4 = %q; want the fixture verbatim", out)
	}

	// Kind check still applies across projects.
	if out, err := runLode(t, "show", "CMS-ADR-4"); err == nil || !strings.Contains(err.Error(), "ADR") {
		t.Fatalf("CMS-ADR-4 on a spec: err = %v, out = %q; want a kind mismatch", err, out)
	}

	// Known key, no such document: a defect, not a tier-3 print.
	if out, err := runLode(t, "show", "CMS-SPEC-99"); err == nil {
		t.Fatalf("CMS-SPEC-99 resolved: %q; want an error", out)
	}

	// Unknown key: tier 3 — printed, exit code unaffected.
	out, err = runLode(t, "show", "ZZ-SPEC-1")
	if err != nil {
		t.Fatalf("lode show ZZ-SPEC-1: %v", err)
	}
	if !strings.Contains(out, "unresolved: project ZZ not known here") {
		t.Fatalf("ZZ-SPEC-1 output = %q; want the tier-3 unresolved line", out)
	}
}

// TestShowDocBySlugAndPath covers the positional doc-ref shapes beyond the
// typed shorthand (WL-129): a backbone slug with no number prefix, its
// prefix, and a corpus path — all rendering the same way `lode doc show`
// would resolve the name.
func TestShowDocBySlugAndPath(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{
		"014-fixture.md":    fixtureSpec,
		"naming-fixture.md": fixtureSpec,
	})

	for _, ref := range []string{
		"naming-fixture",            // exact slug
		"naming",                    // slug prefix
		"docs/specs/014-fixture.md", // corpus path
		"014-fixture",               // number-and-slug form
	} {
		out, err := runLode(t, "show", ref)
		if err != nil {
			t.Fatalf("lode show %s: %v\noutput: %s", ref, err, out)
		}
		if out != fixtureSpec {
			t.Fatalf("show %s = %q; want the fixture verbatim", ref, out)
		}
	}
}

func TestDocShowSectionFragmentSugar(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14#sec-1")
	if err != nil {
		t.Fatalf("lode doc show #sec-1: %v\noutput: %s", err, out)
	}
	want := "## 1. First {#sec-1}\n\nBody of section 1.\n\n### 1.1 Nested {#sec-1.1}\n\nBody of nested section.\n"
	if out != want {
		t.Fatalf("doc show #sec-1 = %q; want %q (heading, body, and its whole subtree)", out, want)
	}
}

func TestDocShowSectionFlag(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14", "--section", "sec-2")
	if err != nil {
		t.Fatalf("lode doc show --section sec-2: %v\noutput: %s", err, out)
	}
	want := "## 2. Second {#sec-2}\n\nBody of section 2.\n"
	if out != want {
		t.Fatalf("doc show --section sec-2 = %q; want %q", out, want)
	}

	// Every equivalent spelling of section 2 yields the same output: a
	// leading #, the bare-number shortcut, and the -s short flag (with both
	// the anchor and shortcut forms).
	for _, args := range [][]string{
		{"show", "WL-SPEC-14", "--section", "#sec-2"},
		{"show", "WL-SPEC-14", "--section", "2"},
		{"show", "WL-SPEC-14", "-s", "sec-2"},
		{"show", "WL-SPEC-14", "-s", "2"},
	} {
		out, err = runLode(t, args...)
		if err != nil {
			t.Fatalf("lode %v: %v\noutput: %s", args, err, out)
		}
		if out != want {
			t.Fatalf("lode %v = %q; want %q", args, out, want)
		}
	}
}

func TestDocShowFragmentAndFlagDisagree(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14#sec-1", "--section", "sec-2")
	if err == nil {
		t.Fatalf("fragment #sec-1 with --section sec-2 succeeded; want an error\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("err = %v; want it to say the two disagree", err)
	}
}

func TestDocShowUnknownSection(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14", "--section", "sec-9")
	if err == nil {
		t.Fatalf("--section sec-9 (no such section) succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "no section sec-9 in") {
		t.Fatalf("err = %v; want it to say no section sec-9", err)
	}
}

func TestDocShowJSON(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "WL-SPEC-14", "--section", "sec-2", "--json")
	if err != nil {
		t.Fatalf("lode doc show --json: %v\noutput: %s", err, out)
	}
	var got struct {
		Doc     int64  `json:"doc"`
		Slug    string `json:"slug"`
		Section string `json:"section"`
		Content string `json:"content"`
		model.InlineRefs
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	// The whole doc's refs, though --section narrowed the content (WL-REQ-1852).
	if len(got.Out) != 1 || len(got.In) != 1 {
		t.Fatalf("inline refs out/in = %d/%d; want 1/1\noutput: %s", len(got.Out), len(got.In), out)
	}
	if got.Section != "sec-2" {
		t.Fatalf("section = %q; want sec-2", got.Section)
	}
	if got.Doc != 1 || got.Slug != "014-fixture" {
		t.Fatalf("doc/slug = %d/%q; want the fixture document's id and slug", got.Doc, got.Slug)
	}
	want := "## 2. Second {#sec-2}\n\nBody of section 2.\n"
	if got.Content != want {
		t.Fatalf("content = %q; want %q", got.Content, want)
	}
}

func TestDocShowForeignKeyUnresolvedExitsZero(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "OT-SPEC-14")
	if err != nil {
		t.Fatalf("lode doc show OT-SPEC-14: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "unresolved: project OT not known here") {
		t.Fatalf("output = %q; want the tier-3 unresolved message", out)
	}
}

// anchorlessBoundarySpec has, right after WL-SPEC-14's #sec-1 subtree, a
// heading with no number and no anchor — the boundary section that
// terminates #sec-1's subtree must never need one (a regression fixture for
// the anchorless-boundary bug).
const anchorlessBoundarySpec = `---
status: accepted
covers: NO-SPEC
---
# Spec 15 — Anchorless boundary fixture

Intro text.

## 1. First {#sec-1}

Body of section 1.

### 1.1 Nested {#sec-1.1}

Body of nested section.

## Unanchored trailer

Trailer body, must not be included.
`

func TestDocShowSectionStopsAtAnchorlessBoundary(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"015-fixture.md": anchorlessBoundarySpec})

	out, err := runLode(t, "show", "WL-SPEC-15", "--section", "sec-1")
	if err != nil {
		t.Fatalf("lode doc show --section sec-1: %v\noutput: %s", err, out)
	}
	want := "## 1. First {#sec-1}\n\nBody of section 1.\n\n### 1.1 Nested {#sec-1.1}\n\nBody of nested section.\n"
	if out != want {
		t.Fatalf("doc show --section sec-1 = %q; want %q (stopping at the anchorless boundary heading, not over-printing to EOF)", out, want)
	}
	if strings.Contains(out, "Unanchored trailer") || strings.Contains(out, "Trailer body") {
		t.Fatalf("doc show --section sec-1 leaked the anchorless boundary section's text:\n%s", out)
	}
}

// anchorlessNestedSpec has a legal anchorless H5 ("##### Deep unanchored
// aside", docs/authoring-design-docs.md §on H5/H6 content sitting inside
// their nearest anchored ancestor) nested INSIDE WL-SPEC-16's #sec-1
// subtree — extracting #sec-1 must still return that whole subtree rather
// than erroring because the H5 has no anchor of its own.
const anchorlessNestedSpec = `---
status: accepted
covers: NO-SPEC
---
# Spec 16 — Anchorless nested fixture

Intro text.

## 1. First {#sec-1}

Body of section 1.

##### Deep unanchored aside

Aside body text.

## 2. Second {#sec-2}

Body of section 2.
`

func TestDocShowSectionIncludesAnchorlessDescendant(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"016-fixture.md": anchorlessNestedSpec})

	out, err := runLode(t, "show", "WL-SPEC-16", "--section", "sec-1")
	if err != nil {
		t.Fatalf("lode doc show --section sec-1: %v\noutput: %s", err, out)
	}
	want := "## 1. First {#sec-1}\n\nBody of section 1.\n\n##### Deep unanchored aside\n\nAside body text.\n"
	if out != want {
		t.Fatalf("doc show --section sec-1 = %q; want %q (the anchorless H5 aside included, stopping before #sec-2)", out, want)
	}
}

// anchorlessBeforeTargetSpec has a legal anchorless H5 BEFORE WL-SPEC-17's
// #sec-1 — locating #sec-1 must not depend on that earlier heading carrying
// an anchor either.
const anchorlessBeforeTargetSpec = `---
status: accepted
covers: NO-SPEC
---
# Spec 17 — Anchorless before fixture

Intro text.

##### Unanchored intro aside

Aside body before the target.

## 1. First {#sec-1}

Body of section 1.
`

func TestDocShowFindsTargetPastAnchorlessSection(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"017-fixture.md": anchorlessBeforeTargetSpec})

	out, err := runLode(t, "show", "WL-SPEC-17", "--section", "sec-1")
	if err != nil {
		t.Fatalf("lode doc show --section sec-1: %v\noutput: %s", err, out)
	}
	want := "## 1. First {#sec-1}\n\nBody of section 1.\n"
	if out != want {
		t.Fatalf("doc show --section sec-1 = %q; want %q (found past the earlier anchorless heading)", out, want)
	}
}

func TestDocShowForeignKeyUnresolvedJSON(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "OT-SPEC-14", "--json")
	if err != nil {
		t.Fatalf("lode doc show OT-SPEC-14 --json: %v\noutput: %s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if len(got) != 1 {
		t.Fatalf("json = %v; want exactly one key (unresolved)", got)
	}
	if got["unresolved"] != "unresolved: project OT not known here" {
		t.Fatalf("unresolved = %v; want the tier-3 message", got["unresolved"])
	}
}

// TestShowMilestoneDispatch covers the classify-and-dispatch path for a full
// milestone id (WL-REQ-122, WL-536): `lode show WL-MILE-2` fetches through
// Client.GetMilestone and renders it via cli.MilestoneRender, the same as
// every other show arm.
func TestShowMilestoneDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/milestones/WL-MILE-2" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"WL-MILE-2","project":"proj","title":"Publication",`+
			`"position":2,"created_by":"ada","created_at":"2026-09-03T10:00:00Z",`+
			`"updated_at":"2026-09-03T10:00:00Z",`+
			`"progress":{"tasks_total":4,"tasks_closed":1}}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")
	t.Setenv("HOME", t.TempDir())

	out, err := runLode(t, "show", "WL-MILE-2")
	if err != nil {
		t.Fatalf("lode show WL-MILE-2: %v\noutput: %s", err, out)
	}
	for _, want := range []string{"WL-MILE-2", "Publication", "1/4"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// TestShowDeliverableDispatch covers the classify-and-dispatch path for a
// full deliverable id (WL-RULE-121, WL-715): `lode show WL-DEL-3` fetches through
// Client.GetDeliverable and renders it via cli.DeliverableRender, the same as
// every other show arm.
func TestShowDeliverableDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/deliverables/WL-DEL-3" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"WL-DEL-3","project":"proj","name":"Casualty dataset",`+
			`"description":"","url":"","created_by":"ada","created_at":"2026-09-03T10:00:00Z",`+
			`"updated_at":"2026-09-03T10:00:00Z","artifact":"bigquery://sunstone-prod/cow/casualties",`+
			`"milestone":"WL-MILE-2","reported_state":"published","reported_at":"2026-09-04T09:00:00Z"}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")
	t.Setenv("HOME", t.TempDir())

	out, err := runLode(t, "show", "WL-DEL-3")
	if err != nil {
		t.Fatalf("lode show WL-DEL-3: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"WL-DEL-3", "Casualty dataset", "bigquery://sunstone-prod/cow/casualties",
		"WL-MILE-2", "published",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// TestShowDeliverableFlagEquivalence covers --deliverable <ordinal> and
// --kind deliverable <ordinal> building the same full id (<KEY>-DEL-<n>) the
// positional path classifies directly, the same equivalence
// TestShowMilestoneFlagEquivalence checks for --milestone.
func TestShowDeliverableFlagEquivalence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir repo config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"),
		[]byte("current_project = \"proj\"\nproject_key = \"WL\"\n"), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
	t.Chdir(repo)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/deliverables/WL-DEL-3" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"WL-DEL-3","project":"proj","name":"Casualty dataset"}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	outFlag, err := runLode(t, "show", "--deliverable", "3")
	if err != nil {
		t.Fatalf("lode show --deliverable 3: %v\noutput: %s", err, outFlag)
	}
	if !strings.Contains(outFlag, "WL-DEL-3") || !strings.Contains(outFlag, "Casualty dataset") {
		t.Fatalf("show --deliverable 3 output = %q; want it to name the deliverable", outFlag)
	}

	outPositional, err := runLode(t, "show", "WL-DEL-3")
	if err != nil {
		t.Fatalf("lode show WL-DEL-3: %v\noutput: %s", err, outPositional)
	}
	if outFlag != outPositional {
		t.Fatalf("show --deliverable 3 = %q; want it to match positional WL-DEL-3 = %q", outFlag, outPositional)
	}

	outKind, err := runLode(t, "show", "--kind", "deliverable", "3")
	if err != nil {
		t.Fatalf("lode show --kind deliverable 3: %v\noutput: %s", err, outKind)
	}
	if outKind != outFlag {
		t.Fatalf("show --kind deliverable 3 = %q; want it to match --deliverable 3 = %q", outKind, outFlag)
	}
}

// TestShowDeliverableFlagNoProjectKey covers --deliverable <ordinal> with no
// project key configured: like a milestone id, a deliverable id has no
// bare-number fallback form to fall back to, so this is refused outright
// rather than silently reaching for one.
func TestShowDeliverableFlagNoProjectKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())

	out, err := runLode(t, "show", "--deliverable", "3")
	if err == nil {
		t.Fatalf("lode show --deliverable 3 succeeded\noutput: %s", out)
	}
	want := "no project key configured; pass the full id (e.g. WL-DEL-3) positionally"
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

func TestShowUnknownTypeErrors(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "XX-FOO-3")
	if err == nil {
		t.Fatalf("lode show XX-FOO-3 succeeded\noutput: %s", out)
	}
	want := `unknown entity type "FOO" in XX-FOO-3; known types: SPEC, ADR, PLAN, MILE, DEL, REQ, RULE, US (a task id has no type segment: WL-12)`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestDocShowNeedsAServer: documents come from the backbone now, so a
// checkout with no server configured cannot render one — where the old
// disk-corpus path failed with "not inside a worklode repo".
func TestDocShowNeedsAServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LODE_SERVER", "")
	dir := filepath.Join(home, "outside")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Chdir(dir)

	out, err := runLode(t, "show", "WL-SPEC-14")
	if err == nil {
		t.Fatalf("doc show with no server succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "server URL not set") {
		t.Fatalf("err = %v; want the no-server message", err)
	}
}

// fixtureADR is a minimal former ADR (see setupDocServer), so a retired
// WL-ADR-* ref has a real successor to exercise the show -> runDocShow
// wiring end to end.
const fixtureADR = `---
status: accepted
kind: adr
---
# ADR 18 — Fixture decision

Decision body.
`

func TestShowRetiredADRShowsSuccessor(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"018-fixture-adr.md": fixtureADR})

	out, errOut, err := runLodeOutErr(t, "show", "WL-ADR-18")
	if err != nil {
		t.Fatalf("lode show WL-ADR-18: %v\noutput: %s", err, out)
	}
	if out != fixtureADR {
		t.Fatalf("show output = %q; want the successor's text verbatim", out)
	}
	if !strings.Contains(errOut, "WL-ADR-18 is retired; showing its successor") {
		t.Fatalf("stderr = %q; want the retired-ref notice", errOut)
	}

	if out, err := runLode(t, "show", "--spec", "118"); err != nil || out != fixtureADR {
		t.Fatalf("lode show --spec 118 = %q, %v; want the successor", out, err)
	}
}

// TestShowNoSpecSentinelIsNamed covers WL-SPEC-0, both as a typed positional
// id and via --spec 0 (which builds the same WL-SPEC-0 shorthand, per
// runDocShowByOrdinal). The bare "NO-SPEC" string itself is no longer
// reachable through `lode show`: with `lode doc show` gone, nothing routes an
// untyped ref straight to runDocShow, and "NO-SPEC" does not classify as a
// task or a typed id (TestClassify's targetUnclassified case).
func TestShowNoSpecSentinelIsNamed(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"014-fixture.md": fixtureSpec})

	for _, args := range [][]string{
		{"show", "WL-SPEC-0"},
		{"show", "--spec", "0"},
	} {
		out, err := runLode(t, args...)
		if err == nil {
			t.Fatalf("lode %s succeeded\noutput: %s", strings.Join(args, " "), out)
		}
		if !strings.Contains(err.Error(), "WL-SPEC-0") || !strings.Contains(err.Error(), "no-governing-spec sentinel") {
			t.Fatalf("err = %v; want it to name WL-SPEC-0 and explain the sentinel", err)
		}
	}
}

// trailingSpaceFrontmatterSpec closes its frontmatter with "--- " (a
// trailing space) and later has an exact "---" thematic break in the body.
// The frontmatter split must still recognise the real close and stop
// scanning there — a regression fixture for the bug where the trailing space
// made the scan run past every earlier heading looking for an exact "---"
// match, finding the later thematic break instead and reporting "no section"
// for a section that plainly exists.
const trailingSpaceFrontmatterSpec = "---\nstatus: accepted\nimplements: NO-SPEC\n--- \n" +
	"# Spec 18 — Frontmatter trailing space fixture\n\n" +
	"Intro text.\n\n" +
	"## 1. First {#sec-1}\n\n" +
	"Body of section 1.\n\n" +
	"---\n\n" +
	"Trailing thematic break, not a frontmatter delimiter.\n"

func TestDocShowSectionSurvivesTrailingSpaceFrontmatterClose(t *testing.T) {
	setupDocServer(t, "WL", map[string]string{"018-fixture.md": trailingSpaceFrontmatterSpec})

	out, err := runLode(t, "show", "WL-SPEC-18", "--section", "sec-1")
	if err != nil {
		t.Fatalf("lode doc show --section sec-1: %v\noutput: %s", err, out)
	}
	want := "## 1. First {#sec-1}\n\nBody of section 1.\n\n---\n\nTrailing thematic break, not a frontmatter delimiter.\n"
	if out != want {
		t.Fatalf("doc show --section sec-1 = %q; want %q", out, want)
	}
}

// --- lode show <kind flags> -------------------------------------------

// newShowTaskStubServer serves the two routes `lode show --task`/a bare
// number positional need, without a real store: GET /api/v1/projects (for
// cli.ProjectKey's project-key lookup, GetProject's own implementation) and
// GET /api/v1/tasks/{id} (GetTask), both returning a fixed canned body.
func newShowTaskStubServer(t *testing.T, taskBody string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects":[{"id":"proj","name":"Project","key":"PROJ","repos":[],"focus":[]}]}`))
	})
	mux.HandleFunc("GET /api/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(taskBody))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "test-token")
}

// TestShowTaskFlagEquivalence covers `--task 1` == positional `1`, against a
// stub server rather than a real store-backed one (internal/cmd tests need
// no Postgres).
func TestShowTaskFlagEquivalence(t *testing.T) {
	const taskBody = `{"id":"PROJ-1","project":"proj","title":"Fixture task","state":"ready","priority":"medium","kind":"feature"}`
	newShowTaskStubServer(t, taskBody)
	setupRepoConfig(t, "proj")

	outFlag, err := runLode(t, "show", "--task", "1", "--json")
	if err != nil {
		t.Fatalf("lode show --task 1: %v\noutput: %s", err, outFlag)
	}
	outPositional, err := runLode(t, "show", "1", "--json")
	if err != nil {
		t.Fatalf("lode show 1: %v\noutput: %s", err, outPositional)
	}
	if outFlag != outPositional {
		t.Fatalf("show --task 1 = %q; want it to match positional 1 = %q", outFlag, outPositional)
	}
	if !strings.Contains(outFlag, `"PROJ-1"`) {
		t.Fatalf("output = %q; want the fixture task id", outFlag)
	}
}

// TestShowProjectFlag covers `lode show --project <id>` against the same
// canned-response stub `lode project show` itself tests (project_test.go).
func TestShowProjectFlag(t *testing.T) {
	d := newDetailServer(t, projectDetailBody)
	setupRepoConfig(t, "worklode")

	out, err := runLode(t, "show", "--project", "worklode")
	if err != nil {
		t.Fatalf("lode show --project worklode: %v\noutput: %s", err, out)
	}
	want := "worklode (WL) — Worklode\n" +
		"focus: correctness, throughput\n" +
		"repos:\n" +
		"  sunstoneinstitute/worklode  done: merged\n" +
		"\n" +
		"cost, last 30 days: 11.29 USD\n" +
		"  2026-07-30  0.41   in 1.2k  cache-w 40.1k   cache-r 900.3k  out 3.1k\n" +
		"  2026-07-31  10.88  in 2.0k  cache-w 354.0k  cache-r 11.8M   out 57.6k\n"
	if out != want {
		t.Fatalf("show --project worklode output:\n%s\nwant:\n%s", out, want)
	}
	if d.id != "worklode" {
		t.Fatalf("server saw project id %q, want worklode", d.id)
	}

	// --kind project <id> is the same routine.
	outKind, err := runLode(t, "show", "--kind", "project", "worklode")
	if err != nil {
		t.Fatalf("lode show --kind project worklode: %v\noutput: %s", err, outKind)
	}
	if outKind != want {
		t.Fatalf("show --kind project worklode = %q; want it to match --project worklode = %q", outKind, want)
	}
}

func TestShowErrorsTwoKindFlags(t *testing.T) {
	out, err := runLode(t, "show", "--spec", "1", "--plan", "2")
	if err == nil {
		t.Fatalf("lode show --spec 1 --plan 2 succeeded\noutput: %s", out)
	}
	if err.Error() != "pass only one kind flag" {
		t.Fatalf("err = %q; want %q", err.Error(), "pass only one kind flag")
	}
}

func TestShowErrorsKindFlagWithPositional(t *testing.T) {
	out, err := runLode(t, "show", "--spec", "1", "WL-SPEC-2")
	if err == nil {
		t.Fatalf("lode show --spec 1 WL-SPEC-2 succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err = %v; want it to say the flag and positional are mutually exclusive", err)
	}
}

func TestShowErrorsUnknownKind(t *testing.T) {
	out, err := runLode(t, "show", "--kind", "bogus", "1")
	if err == nil {
		t.Fatalf("lode show --kind bogus succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), `unknown kind "bogus"`) {
		t.Fatalf("err = %v; want it to name the unknown kind", err)
	}
	for _, k := range showKinds {
		if !strings.Contains(err.Error(), k) {
			t.Fatalf("err = %v; want it to list valid kind %q", err, k)
		}
	}
}

func TestShowErrorsKindWithoutPositional(t *testing.T) {
	out, err := runLode(t, "show", "--kind", "spec")
	if err == nil {
		t.Fatalf("lode show --kind spec succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "--kind spec requires exactly one positional argument") {
		t.Fatalf("err = %v; want it to say --kind spec needs a positional argument", err)
	}
}

func TestShowErrorsSpecFlagTakesIDNotOrdinal(t *testing.T) {
	out, err := runLode(t, "show", "--spec", "WL-SPEC-15")
	if err == nil {
		t.Fatalf("lode show --spec WL-SPEC-15 succeeded\noutput: %s", out)
	}
	want := "--spec takes a bare ordinal, not an id; pass either --spec 15 or the id WL-SPEC-15 positionally"
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestShowErrorsSpecFlagEmptyValue covers ordinalShapeError's fallback case:
// an empty value carries no recoverable ordinal, so the positional
// suggestion (which would otherwise read "...or the id  positionally", with
// a dangling double space) must not be offered at all.
func TestShowErrorsSpecFlagEmptyValue(t *testing.T) {
	out, err := runLode(t, "show", "--spec", "")
	if err == nil {
		t.Fatalf("lode show --spec '' succeeded\noutput: %s", out)
	}
	want := `--spec takes a bare ordinal (e.g. --spec 15); "" is not one`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestShowErrorsDeliverableFlagNonNumeric covers the same fallback for a
// non-numeric, non-typed-id value: suggesting "abc" positionally would just
// fail again, so the short form names the value instead.
func TestShowErrorsDeliverableFlagNonNumeric(t *testing.T) {
	out, err := runLode(t, "show", "--deliverable", "abc")
	if err == nil {
		t.Fatalf("lode show --deliverable abc succeeded\noutput: %s", out)
	}
	want := `--deliverable takes a bare ordinal (e.g. --deliverable 15); "abc" is not one`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

func TestShowErrorsSectionWithTask(t *testing.T) {
	out, err := runLode(t, "show", "--task", "1", "--section", "sec-1")
	if err == nil {
		t.Fatalf("lode show --task 1 --section sec-1 succeeded\noutput: %s", out)
	}
	if err.Error() != "--section applies only to documents" {
		t.Fatalf("err = %q; want %q", err.Error(), "--section applies only to documents")
	}
}

// TestShowErrorsVersionWithTask covers --version's target check on the
// positional path: a rule-only flag applied to a task is refused before
// any network call, the same way --section is.
func TestShowErrorsVersionWithTask(t *testing.T) {
	out, err := runLode(t, "show", "--task", "1", "--version", "2")
	if err == nil {
		t.Fatalf("lode show --task 1 --version 2 succeeded\noutput: %s", out)
	}
	if err.Error() != "--version applies only to rules" {
		t.Fatalf("err = %q; want %q", err.Error(), "--version applies only to rules")
	}
}

// TestShowErrorsVersionWithKindFlag covers --version's check on the
// kind-flag-routed path: no --kind value or --<kind> flag ever names a
// rule, so --version there is refused before the kind is even looked at.
func TestShowErrorsVersionWithKindFlag(t *testing.T) {
	out, err := runLode(t, "show", "--kind", "task", "1", "--version", "2")
	if err == nil {
		t.Fatalf("lode show --kind task 1 --version 2 succeeded\noutput: %s", out)
	}
	if err.Error() != "--version applies only to rules" {
		t.Fatalf("err = %q; want %q", err.Error(), "--version applies only to rules")
	}
}

// TestShowRuleVersionDispatch covers `lode show WL-RULE-2 --version 1`
// routing to GET /api/v1/rules/{ref}/versions/{n} instead of the plain
// rule GET.
func TestShowRuleVersionDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/rules/WL-RULE-2/versions/1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ref":"WL-RULE-2","heading":"Sub","status":"accepted","version":1}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "show", "WL-RULE-2", "--version", "1")
	if err != nil {
		t.Fatalf("lode show WL-RULE-2 --version 1: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "WL-RULE-2") || !strings.Contains(out, "version:  1") {
		t.Fatalf("show WL-RULE-2 --version 1 output = %q; want the version-1 render", out)
	}
}

// TestShowUserStoryRef: a US ref reads as a rule (WL-REQ-1642).
func TestShowUserStoryRef(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/rules/WL-US-2" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ref":"WL-US-2","heading":"Sign in","kind":"userstory","status":"accepted","version":1}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "show", "WL-US-2")
	if err != nil || !strings.Contains(out, "WL-US-2") || !strings.Contains(out, "Sign in") {
		t.Fatalf("lode show WL-US-2 = %q, %v; want the rule", out, err)
	}
}

// TestShowMilestoneFlagEquivalence covers --milestone <ordinal> and --kind
// milestone <ordinal> building the same full id (<KEY>-MILE-<n>) the
// positional path classifies directly, the same equivalence
// TestShowSpecFlagEquivalence checks for --spec.
func TestShowMilestoneFlagEquivalence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir repo config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"),
		[]byte("current_project = \"proj\"\nproject_key = \"WL\"\n"), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
	t.Chdir(repo)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/milestones/WL-MILE-2" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"WL-MILE-2","project":"proj","title":"Publication","position":2}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	outFlag, err := runLode(t, "show", "--milestone", "2")
	if err != nil {
		t.Fatalf("lode show --milestone 2: %v\noutput: %s", err, outFlag)
	}
	if !strings.Contains(outFlag, "WL-MILE-2") || !strings.Contains(outFlag, "Publication") {
		t.Fatalf("show --milestone 2 output = %q; want it to name the milestone", outFlag)
	}

	outPositional, err := runLode(t, "show", "WL-MILE-2")
	if err != nil {
		t.Fatalf("lode show WL-MILE-2: %v\noutput: %s", err, outPositional)
	}
	if outFlag != outPositional {
		t.Fatalf("show --milestone 2 = %q; want it to match positional WL-MILE-2 = %q", outFlag, outPositional)
	}

	outKind, err := runLode(t, "show", "--kind", "milestone", "2")
	if err != nil {
		t.Fatalf("lode show --kind milestone 2: %v\noutput: %s", err, outKind)
	}
	if outKind != outFlag {
		t.Fatalf("show --kind milestone 2 = %q; want it to match --milestone 2 = %q", outKind, outFlag)
	}
}

// TestShowMilestoneFlagNoProjectKey covers --milestone <ordinal> with no
// project key configured: unlike --spec/--adr, a milestone id has no
// bare-number fallback form to fall back to, so this is refused outright
// rather than silently reaching for one.
func TestShowMilestoneFlagNoProjectKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())

	out, err := runLode(t, "show", "--milestone", "2")
	if err == nil {
		t.Fatalf("lode show --milestone 2 succeeded\noutput: %s", out)
	}
	want := "no project key configured; pass the full id (e.g. WL-MILE-2) positionally"
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestShowPlanFlagTakesABareOrdinal: a plan's number is one per-project
// sequence like every other kind's (WL-REQ-122), so the two-part "4-1" form the
// flag used to accept is refused with the same message every kind gives.
func TestShowPlanFlagTakesABareOrdinal(t *testing.T) {
	out, err := runLode(t, "show", "--plan", "4-1")
	if err == nil {
		t.Fatalf("lode show --plan 4-1 succeeded\noutput: %s", out)
	}
	want := `--plan takes a bare ordinal (e.g. --plan 15); "4-1" is not one`
	if err.Error() != want {
		t.Fatalf("err = %q; want %q", err.Error(), want)
	}
}

// TestShowPlanFlagKeylessStillChecksKind: with no project_key configured,
// --spec/--plan fall back to resolveDocRef's bare-number form, which never
// kind-checks on its own, so runDocShow's expectedKind must. --plan pointing
// at a spec errors with the kind mismatch, and --spec still renders.
func TestShowPlanFlagKeylessStillChecksKind(t *testing.T) {
	setupDocServer(t, "", map[string]string{"014-fixture.md": fixtureSpec})

	out, err := runLode(t, "show", "--plan", "14")
	if err == nil {
		t.Fatalf("lode show --plan 14 (a spec) succeeded\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "ref names a plan, document is a spec") {
		t.Fatalf("err = %v; want the kind-mismatch message", err)
	}

	out, err = runLode(t, "show", "--spec", "14")
	if err != nil {
		t.Fatalf("lode show --spec 14: %v\noutput: %s", err, out)
	}
	if out != fixtureSpec {
		t.Fatalf("show --spec 14 output = %q; want the fixture verbatim", out)
	}
}

// TestShowRuleClosure covers `lode show WL-REQ-1 --closure` reading GET
// /api/v1/rules/{ref}/closure and printing each member with the edge that
// reached it, and --closure on a non-rule being refused (WL-REQ-1367).
func TestShowRuleClosure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/rules/WL-REQ-1/closure" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"rule":"WL-REQ-1","words":5,"members":[
			{"ref":"WL-REQ-1","kind":"requirement","heading":"Root","words":3},
			{"ref":"WL-RULE-4","kind":"definition","heading":"Term","words":2,"edge":"specDependsOn","from":"WL-REQ-1"},
			{"ref":"WL-RULE-5","kind":"definition","heading":"Old","words":0,"edge":"needs","from":"WL-REQ-1"}]}`)
	}))
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "show", "WL-REQ-1", "--closure")
	if err != nil {
		t.Fatalf("lode show WL-REQ-1 --closure: %v\noutput: %s", err, out)
	}
	for _, want := range []string{"WL-REQ-1", "Root", "WL-RULE-4", "definition", "Term", "specDependsOn WL-REQ-1", "WL-RULE-5", "needs WL-REQ-1", "5 words"} {
		if !strings.Contains(out, want) {
			t.Errorf("closure output missing %q:\n%s", want, out)
		}
	}
	if _, err := runLode(t, "show", "WL-12", "--closure"); err == nil || !strings.Contains(err.Error(), "--closure applies only to rules") {
		t.Errorf("--closure on a task: err = %v", err)
	}
}
