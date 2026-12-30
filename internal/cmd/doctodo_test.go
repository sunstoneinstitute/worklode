package cmd

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// todoSpec is a two-section spec: sec-1 is covered by a plan, sec-2 by
// nothing, so one run exercises both a plan-level item and a collapsed
// planning gap.
const todoSpec = `---
status: accepted
covers: NO-SPEC
---
# Spec 1 — Example

Intro.

## 1. First {#sec-1}

Body.

## 2. Second {#sec-2}

Body.
`

// todoPlanOpen covers sec-1 in full. Its item type depends entirely on the
// tasks the backbone says its acceptance minted (WL-REQ-174) — this document is
// id 2 in every fixture that pairs it with one spec, so a task carrying
// "plan_doc":2 is one of its.
const todoPlanOpen = `---
status: accepted
covers:
  - WL-SPEC-1#sec-1
---
# Plan 1-1 — Build the first section

Body.
`

// todoServer counts what one `lode doc todo` run costs: the corpus is read
// through GET /docs plus one GET /docs/{id} per document, and task closure
// through a single GET /tasks. The body fetches run concurrently, so the
// counters are atomic.
type todoServer struct {
	listCalls, bodyCalls, taskCalls atomic.Int64
	// edgeOverrides replaces one document's GET /docs/{id} Edges outright,
	// keyed by its ref. It exists for a fixture whose body carries no header, so testDocDetail's own
	// header-derived Edges would be empty: the backbone can still hold
	// edges for such a document (set structurally, e.g. `lode doc link`,
	// never by parsing the body — WL-913), and this is how a test states
	// that fact without writing one.
	edgeOverrides map[string][]model.DocEdge
	// resolve is what GET /docs/resolve answers for each ref, the fallback for
	// a slug the checkout's own project does not hold.
	resolve map[string]model.Doc
}

// setupTodoCorpus stands up a repo and the backbone that serves its corpus:
// spec and plan bodies keyed by ref. tasks is the GET /tasks body the closure
// lookup reads.
func setupTodoCorpus(t *testing.T, specs, plans map[string]string, tasks string) *todoServer {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir repo config dir: %v", err)
	}
	cfg := "current_project = \"proj\"\nproject_key = \"WL\"\n"
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
	t.Chdir(repo)

	var docs []model.Doc
	bodies := map[int64]string{}
	add := func(kind string, byRef map[string]string) {
		for _, ref := range slices.Sorted(maps.Keys(byRef)) {
			sh, ok := designdoc.ParseShorthand(ref)
			if !ok {
				t.Fatalf("fixture key %q is not a document ref", ref)
			}
			id := int64(len(docs) + 1)
			slug := fmt.Sprintf("%s-fixture-%d", kind, sh.Number)
			docs = append(docs, model.Doc{
				ID: id, Project: "proj", ProjectKey: "WL", Kind: kind, Number: sh.Number,
				Slug: slug, Title: model.Markdown(slug), Status: "accepted", Version: 1,
			})
			bodies[id] = byRef[ref]
		}
	}
	add("spec", specs)
	add("plan", plans)
	// One document from another project, as `lode doc import` lands a
	// foreign corpus: a body with no frontmatter at all. The walk must
	// never read it — a target's corpus is its own project's (WL-722).
	foreign := int64(len(docs) + 1)
	docs = append(docs, model.Doc{
		ID: foreign, Project: "other", ProjectKey: "OTHR", Kind: "spec", Number: 1,
		Slug: "foreign", Title: "Foreign", Status: "accepted", Version: 1,
	})
	bodies[foreign] = "# Foreign\n\nNo frontmatter here.\n"

	srv := &todoServer{}
	mux := http.NewServeMux()
	// The org's projects, which WL-REQ-199's tier 2 resolves a shorthand key
	// through — the same path `lode show` takes.
	mux.HandleFunc("GET /api/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(t, w, model.ProjectListResponse{Projects: []model.Project{
			{ID: "proj", Name: "Proj", Key: "WL"},
			{ID: "other", Name: "Other", Key: "OTHR"},
		}})
	})
	mux.HandleFunc("GET /api/v1/docs", func(w http.ResponseWriter, r *http.Request) {
		srv.listCalls.Add(1)
		// The real list blanks bodies (withoutDocBodies); a walk that leaned
		// on them would pass here otherwise.
		project := r.URL.Query().Get("project")
		listed := make([]model.Doc, 0, len(docs))
		for _, d := range docs {
			if project == "" || d.Project == project {
				listed = append(listed, d)
			}
		}
		writeTestJSON(t, w, model.DocListResponse{Docs: listed})
	})
	mux.HandleFunc("GET /api/v1/docs/resolve", func(w http.ResponseWriter, r *http.Request) {
		d, ok := srv.resolve[r.URL.Query().Get("ref")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeTestJSON(t, w, d)
	})
	mux.HandleFunc("GET /api/v1/docs/{id}", func(w http.ResponseWriter, r *http.Request) {
		srv.bodyCalls.Add(1)
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		for _, d := range docs {
			if d.ID != id {
				continue
			}
			d.Body = model.Markdown(bodies[id])
			detail := model.DocDetail{Doc: d}
			detail.Sections, detail.Edges = testDocDetail(t, d, docs)
			if override, ok := srv.edgeOverrides[d.FormatRef()]; ok {
				detail.Edges = override
			}
			writeTestJSON(t, w, detail)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		srv.taskCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(tasks))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "test-token")
	return srv
}

// testDocDetail simulates the Sections and Edges a real GET /api/v1/docs/{id}
// serves, which the backbone derives from the header when the document is
// written: anchored sections, and covers/defers/requires edges, a defers
// edge carrying its owner the way store.ListDocEdges returns it. A
// reference names a fixture document only by its exact ref; anything
// else is kept verbatim in ToExternal. A fixture pinning a headerless body
// states its edges through todoServer.edgeOverrides instead.
func testDocDetail(t *testing.T, d model.Doc, docs []model.Doc) ([]model.DocSection, []model.DocEdge) {
	t.Helper()
	parsed, err := designdoc.Parse([]byte(d.Body))
	if err != nil {
		t.Fatalf("parse fixture body for %s: %v", d.Slug, err)
	}
	var sections []model.DocSection
	if d.Kind != "plan" {
		for _, s := range parsed.Sections {
			if s.Anchor != "" {
				sections = append(sections, model.DocSection{
					Anchor: s.Anchor, Heading: s.Title, Depth: s.Level, Position: len(sections),
				})
			}
		}
	}
	if parsed.Frontmatter == nil {
		return sections, nil
	}
	byRef := make(map[string]model.Doc, len(docs))
	for _, other := range docs {
		byRef[other.FormatRef()] = other
	}
	rels := []string{"requires"}
	if d.Kind == "plan" {
		rels = []string{"covers", "defers", "requires"}
	}
	var edges []model.DocEdge
	for _, r := range parsed.Frontmatter.RefsFor(rels...) {
		de := model.DocEdge{Type: r.Rel, FromAnchor: r.SrcAnchor}
		base, anchor := designdoc.SplitFragment(r.Ref)
		if target, ok := byRef[base]; ok {
			de.ToDoc, de.ToSlug, de.ToKind, de.ToAnchor = target.ID, target.Slug, target.Kind, anchor
			de.ToNumber, de.ToStatus, de.ToProject = target.Number, target.Status, target.Project
			de.ToKey = target.ProjectKey
		} else {
			de.ToExternal = r.Ref
		}
		if r.Deferral != nil {
			de.Owner = r.Deferral.To
		}
		edges = append(edges, de)
	}
	return sections, edges
}

// noTasks is the empty task list: no plan minted anything, which is the state
// a fixture that says nothing about tasks wants.
const noTasks = `{"tasks":[]}`

// TestDocTodoTable covers the table: both item shapes and the document
// header. The covering plan minted one open task, so its item stands and the
// detail names the task.
func TestDocTodoTable(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen},
		`{"tasks":[{"id":"WL-1","project":"proj","title":"one","state":"ready","closed":false,"plan_doc":2}]}`)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"WL-SPEC-1",
		"unplanned",
		"sec-2",
		"1 section has no covering plan",
		"unexecuted",
		"sec-1",
		"WL-PLAN-1",
		"1 task open: WL-1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\noutput:\n%s", want, out)
		}
	}
}

// TestDocTodoPlanTasksCostOneRequest covers the online path: one list call
// answers every plan's tasks, a plan whose tasks are all closed drops its
// item, and a plan whose minted tasks are still draft reports as minted
// rather than as missing (WL-616).
func TestDocTodoPlanTasksCostOneRequest(t *testing.T) {
	const plans = `---
status: accepted
covers:
  - WL-SPEC-1#sec-1
---
# Plan 1-1 — First

Body.
`
	const secondPlan = `---
status: accepted
covers:
  - WL-SPEC-1#sec-2
---
# Plan 1-2 — Second

Body.
`
	// The spec is document 1, the two plans 2 and 3, in the order
	// setupTodoCorpus assigns ids. WL-1's state does not look done and the
	// server calls it closed anyway: closure is the server's per-repo
	// predicate, never a state string (WL-REQ-191), so an implementation
	// reading `state` fails here. WL-2 belongs to no plan, so it must not
	// reach either item.
	srv := setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": plans, "WL-PLAN-2": secondPlan},
		`{"tasks":[`+
			`{"id":"WL-1","project":"proj","title":"one","state":"ready","closed":true,"plan_doc":2},`+
			`{"id":"WL-2","project":"proj","title":"two","state":"merged","closed":false},`+
			`{"id":"WL-9","project":"proj","title":"nine","state":"draft","closed":false,"plan_doc":3}`+
			`]}`)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	// One list, one body per document, one task list: the corpus costs a
	// request per document because only GET /docs/{id} carries frontmatter,
	// but the plans' tasks are asked for once for the whole project, never
	// per plan.
	list, body, task := srv.listCalls.Load(), srv.bodyCalls.Load(), srv.taskCalls.Load()
	if list != 1 || body != 3 || task != 1 {
		t.Errorf("requests = %d list, %d body, %d task; want 1, 3, 1",
			list, body, task)
	}
	// WL-1 is closed: its plan owes nothing and must not appear.
	if strings.Contains(out, "WL-PLAN-1") {
		t.Errorf("closed task's plan still reported:\n%s", out)
	}
	// The second plan's task is minted and unpublished, which is work to
	// publish — never "plan minted no execution task".
	if !strings.Contains(out, "1 task minted, still draft: WL-9") {
		t.Errorf("draft task not reported as minted:\n%s", out)
	}
	if strings.Contains(out, "no execution task") {
		t.Errorf("minted plan reported as having no task:\n%s", out)
	}
}

// todoPlanStaleDraftBody covers sec-1 exactly like todoPlanOpen, but its
// frontmatter still says draft: `doc accept` flips the backbone row and never
// rewrites the body, so an accepted plan's body can go on saying draft for
// its whole life (WL-478).
const todoPlanStaleDraftBody = `---
status: draft
covers:
  - WL-SPEC-1#sec-1
---
# Plan 1-1 — Build the first section

Body.
`

// TestDocTodoStatusFromRow pins the fix for WL-478: setupTodoCorpus's add()
// always serves the row status "accepted", so a plan whose body frontmatter
// still says draft exercises exactly the drift a stale `doc accept` leaves
// behind. The row is authoritative — the item must come back "unexecuted",
// never "plan-draft".
func TestDocTodoStatusFromRow(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanStaleDraftBody}, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	var got struct {
		Items []struct {
			Type string `json:"type"`
			Plan string `json:"plan"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode --json output: %v\noutput: %s", err, out)
	}
	var found bool
	for _, it := range got.Items {
		if it.Plan != "WL-PLAN-1" {
			continue
		}
		found = true
		if it.Type != "unexecuted" {
			t.Errorf("plan item type = %q; want %q (row status must win over a stale draft body)",
				it.Type, "unexecuted")
		}
	}
	if !found {
		t.Fatalf("no item named the plan\noutput: %s", out)
	}
}

// TestDocTodoUnreachableServerFails pins that an unreachable backbone is an
// error, not a narrower answer: the corpus lives in the backbone, so there is
// no half of this question a client can answer without it.
func TestDocTodoUnreachableServerFails(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen}, noTasks)
	t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
	t.Setenv("LODE_TOKEN", "test-token")

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1")
	if err == nil {
		t.Fatalf("doc todo against an unreachable server succeeded\noutput: %s", out)
	}
}

// TestDocTodoJSON pins the one-document shape: items and diagnostics as
// sibling keys, so a consumer reads both from one parse. It decodes into
// locally-declared mirrors rather than the production types, so a renamed
// json tag fails here instead of round-tripping through its own change.
func TestDocTodoJSON(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen},
		`{"tasks":[{"id":"WL-1","project":"proj","title":"one","state":"ready","closed":false,"plan_doc":2}]}`)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
	if err != nil {
		t.Fatalf("doc todo --json: %v\noutput: %s", err, out)
	}
	var got struct {
		Items []struct {
			Type    string   `json:"type"`
			Doc     string   `json:"doc"`
			Anchor  string   `json:"anchor"`
			Anchors []string `json:"anchors"`
			Heading string   `json:"heading"`
			Plan    string   `json:"plan"`
			Tasks   []string `json:"tasks"`
			Detail  string   `json:"detail"`
		} `json:"items"`
		Diagnostics struct {
			Unfollowed []string `json:"unfollowed"`
			Cycles     []string `json:"cycles"`
			Notes      []string `json:"notes"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode --json output: %v\noutput: %s", err, out)
	}
	if len(got.Items) != 2 {
		t.Fatalf("items = %d; want 2\noutput: %s", len(got.Items), out)
	}
	if got.Items[0].Type != "unplanned" || len(got.Items[0].Anchors) != 1 || got.Items[0].Anchors[0] != "sec-2" {
		t.Errorf("first item = %+v; want the collapsed unplanned gap over sec-2", got.Items[0])
	}
	if got.Items[0].Doc != "WL-SPEC-1" || got.Items[0].Heading == "" || got.Items[0].Detail == "" {
		t.Errorf("first item = %+v; want doc, heading and detail populated", got.Items[0])
	}
	if got.Items[1].Type != "unexecuted" || got.Items[1].Anchor != "sec-1" ||
		got.Items[1].Plan != "WL-PLAN-1" ||
		len(got.Items[1].Tasks) != 1 || got.Items[1].Tasks[0] != "WL-1" {
		t.Errorf("second item = %+v; want the unexecuted plan item", got.Items[1])
	}
	// The keys themselves are the contract: decoding into a struct proves
	// only that the tags agree with themselves.
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	for _, key := range []string{"items", "diagnostics"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("--json document has no %q key: %s", key, out)
		}
	}
	var diagKeys map[string]json.RawMessage
	if err := json.Unmarshal(doc["diagnostics"], &diagKeys); err != nil {
		t.Fatalf("decode diagnostics: %v", err)
	}
	for _, key := range []string{"unfollowed", "cycles", "notes"} {
		if _, ok := diagKeys[key]; !ok {
			t.Errorf("diagnostics has no %q key: %s", key, out)
		}
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(doc["items"], &items); err != nil {
		t.Fatalf("decode items: %v", err)
	}
	// The collapsed gap carries anchors and no anchor/plan/tasks; the plan
	// item is the mirror image. Both sets of names are pinned.
	for _, want := range []string{"type", "doc", "anchors", "heading", "detail"} {
		if _, ok := items[0][want]; !ok {
			t.Errorf("collapsed item has no %q key: %s", want, out)
		}
	}
	for _, want := range []string{"type", "doc", "anchor", "heading", "plan", "tasks", "detail"} {
		if _, ok := items[1][want]; !ok {
			t.Errorf("plan item has no %q key: %s", want, out)
		}
	}
}

// TestDocTodoTruncatesAnchorList pins that a collapsed gap naming many
// sections is truncated with a count rather than wrapping the terminal.
func TestDocTodoTruncatesAnchorList(t *testing.T) {
	var b strings.Builder
	b.WriteString("---\nstatus: accepted\ncovers: NO-SPEC\n---\n# Spec 2 — Wide\n\nIntro.\n\n")
	for i := 1; i <= 30; i++ {
		n := strconv.Itoa(i)
		b.WriteString("## " + n + ". Section {#sec-" + n + "}\n\nBody.\n\n")
	}
	setupTodoCorpus(t, map[string]string{"WL-SPEC-2": b.String()}, nil, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-2")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 120 {
			t.Fatalf("line is %d chars, wider than a terminal:\n%s", len(line), line)
		}
	}
	if !strings.Contains(out, "…(30)") {
		t.Errorf("truncated anchor list does not name the total count:\n%s", out)
	}
	if !strings.Contains(out, "30 sections have no covering plan") {
		t.Errorf("plural gap detail missing:\n%s", out)
	}
}

// TestDocTodoPrintsShortAnchorListWhole covers the other side of that rule: a
// list that fits is printed entire, rather than eliding one entry behind an
// ellipsis that costs as much room as the entry would have.
func TestDocTodoPrintsShortAnchorListWhole(t *testing.T) {
	var b strings.Builder
	b.WriteString("---\nstatus: accepted\ncovers: NO-SPEC\n---\n# Spec 3 — Narrow\n\nIntro.\n\n")
	for i := 1; i <= 4; i++ {
		n := strconv.Itoa(i)
		b.WriteString("## " + n + ". Section {#sec-" + n + "}\n\nBody.\n\n")
	}
	setupTodoCorpus(t, map[string]string{"WL-SPEC-3": b.String()}, nil, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-3")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "sec-1,sec-2,sec-3,sec-4") {
		t.Errorf("short anchor list was not printed whole:\n%s", out)
	}
	if strings.Contains(out, "…") {
		t.Errorf("short anchor list was truncated anyway:\n%s", out)
	}
}

// TestDocTodoResolvesShorthandWithoutProjectKey is WL-348: `.worklode/config.toml`
// carries no project_key, so every <KEY>-<TYPE>-<n> ref — the checkout's own
// included — misses tier 1 and is the backbone's to resolve (WL-REQ-199 tier 2).
// It used to print "unresolved: project WL not known here" and exit 0.
func TestDocTodoResolvesShorthandWithoutProjectKey(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen}, noTasks)
	// setupTodoCorpus chdir'd into the repo it wrote; drop the key line.
	if err := os.WriteFile(filepath.Join(".worklode", "config.toml"),
		[]byte("current_project = \"proj\"\n"), 0o600); err != nil {
		t.Fatalf("rewrite repo config: %v", err)
	}

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1")
	if err != nil {
		t.Fatalf("doc todo WL-SPEC-1: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "WL-SPEC-1") || !strings.Contains(out, "unplanned") {
		t.Errorf("output is not the spec's work list:\n%s", out)
	}
}

// TestDocTodoRefErrors covers the three ref outcomes that are not a document:
// a key no project carries is tier-3 unresolved, NO-SPEC is an error rather
// than an empty run, and a plan is not a starting point. All three exit
// nonzero — this command's exit status means "work remains" for a document it
// resolved, so a ref it could not resolve must not read as "no work" (WL-348).
func TestDocTodoRefErrors(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen, "WL-PLAN-2": todoPlanOpen}, noTasks)

	out, err := runLode(t, "doc", "todo", "OT-SPEC-1")
	if err == nil {
		t.Errorf("an unresolved ref exited 0\noutput: %s", out)
	} else if !strings.Contains(err.Error(), "unresolved: project OT not known here") {
		t.Errorf("err = %v; want the tier-3 unresolved message", err)
	}

	if out, err = runLode(t, "doc", "todo", "WL-SPEC-0"); err == nil {
		t.Errorf("NO-SPEC resolved to a walk\noutput: %s", out)
	} else if !strings.Contains(err.Error(), "no-governing-spec sentinel") {
		t.Errorf("err = %v; want the sentinel explained", err)
	}

	// The refusal names the ref the caller passed, never a file (WL-1822).
	if out, err = runLode(t, "doc", "todo", "WL-PLAN-2"); err == nil {
		t.Errorf("a plan was accepted as a starting point\noutput: %s", out)
	} else if want := "WL-PLAN-2 is a plan; this walk starts from a spec"; err.Error() != want {
		t.Errorf("err = %q; want %q", err, want)
	}
}

// TestDocTodoDepsLabelsDocuments pins that --deps output says which document
// each item belongs to, and that the walk order is printed unchanged.
func TestDocTodoDepsLabelsDocuments(t *testing.T) {
	const required = `---
status: accepted
covers: NO-SPEC
---
# Spec 3 — Required

Intro.

## 1. Only {#sec-1}

Body.
`
	requiring := strings.Replace(todoSpec, "covers: NO-SPEC\n",
		"covers: NO-SPEC\nrequires: WL-SPEC-3\n", 1)
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": requiring, "WL-SPEC-3": required},
		map[string]string{"WL-PLAN-1": todoPlanOpen}, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--deps")
	if err != nil {
		t.Fatalf("doc todo --deps: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "WL-SPEC-1") || !strings.Contains(out, "WL-SPEC-3") {
		t.Fatalf("--deps output does not label both documents:\n%s", out)
	}
	if strings.Index(out, "WL-SPEC-1") > strings.Index(out, "WL-SPEC-3") {
		t.Errorf("--deps reordered the walk: the named document must lead\n%s", out)
	}

	// Without --deps the unfollowed edge is named in the footer instead.
	out, err = runLode(t, "doc", "todo", "WL-SPEC-1")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "unfollowed") || !strings.Contains(out, "WL-SPEC-1 requires WL-SPEC-3") {
		t.Errorf("footer does not name the unfollowed requires edge:\n%s", out)
	}
}

// TestDocTodoEmptyListSaysSo pins that a finished spec prints a statement,
// not a blank screen (WL-REQ-191).
func TestDocTodoEmptyListSaysSo(t *testing.T) {
	const covered = `---
status: accepted
covers: NO-SPEC
---
# Spec 4 — Done

Intro.

## 1. Only {#sec-1}

Body.
`
	const donePlan = `---
status: accepted
covers:
  - WL-SPEC-4#sec-1
---
# Plan 4-1 — Done

Body.
`
	// Again a closed task whose state string does not look done. It carries
	// the plan's document id (the spec is 1, the plan 2), which is what makes
	// it the plan's task.
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-4": covered},
		map[string]string{"WL-PLAN-1": donePlan},
		`{"tasks":[{"id":"WL-1","project":"proj","title":"one","state":"ready","closed":true,"plan_doc":2}]}`)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-4")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	want := "nothing outstanding: every section of WL-SPEC-4 is planned and executed\n"
	if out != want {
		t.Errorf("finished spec printed %q; want %q", out, want)
	}
}

// TestDocTodoRefsLinkAndAlign covers the two halves of WL-624 that no
// end-to-end run can reach, because linking needs a real terminal: a
// reference is emitted as an OSC 8 link when one is configured, and the plan
// column is still padded by what the reader sees rather than by the length of
// the URL behind it.
func TestDocTodoRefsLinkAndAlign(t *testing.T) {
	links := docTodoLinks("https://lode.example")
	linked := func(ref string) string { return cli.Hyperlink("https://lode.example/"+ref, ref) }

	// Every document ref in a line is linked, whole: WL-PLAN-1 is not a link
	// inside WL-PLAN-12, and a rule or task id is left alone.
	got := links.link("WL-SPEC-1 requires WL-PLAN-12, WL-PLAN-1 (WL-REQ-191, WL-7)")
	want := linked("WL-SPEC-1") + " requires " + linked("WL-PLAN-12") + ", " + linked("WL-PLAN-1") + " (WL-REQ-191, WL-7)"
	if got != want {
		t.Errorf("link = %q; want %q", got, want)
	}
	if got := docTodoLinks("").link("WL-SPEC-1"); got != "WL-SPEC-1" {
		t.Errorf("link with no server = %q; want the bare ref", got)
	}

	var buf strings.Builder
	writeDocTodoTable(&buf, links, "WL-SPEC-1", []designdoc.TodoItem{
		{Type: designdoc.TodoUnexecuted, Doc: "WL-SPEC-1", Anchor: "sec-1",
			Plan: "WL-PLAN-7", Detail: "1 task open: WL-1"},
		{Type: designdoc.TodoUnexecuted, Doc: "WL-SPEC-1", Anchor: "sec-2",
			Plan: "WL-PLAN-12", Detail: "1 task open: WL-2"},
	}, designdoc.Diagnostics{})
	var details []int
	for _, line := range strings.Split(buf.String(), "\n") {
		if i := strings.Index(line, "1 task open"); i >= 0 {
			details = append(details, cli.VisibleLen(line[:i]))
		}
	}
	if len(details) != 2 || details[0] != details[1] {
		t.Errorf("detail column is misaligned at %v:\n%s", details, buf.String())
	}
}

// TestDocTodoForeignSlugWithoutKey pins the target's identity when only GET
// /docs/resolve can name it: that answer carries no project key, so the ref
// the walk starts from takes the key from the project's listed documents.
func TestDocTodoForeignSlugWithoutKey(t *testing.T) {
	srv := setupTodoCorpus(t, map[string]string{"WL-SPEC-1": todoSpec}, nil, noTasks)
	srv.resolve = map[string]model.Doc{
		"foreign": {ID: 2, Project: "other", Kind: "spec", Number: 1, Slug: "foreign", Status: "accepted"},
	}

	out, err := runLode(t, "doc", "todo", "foreign")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	if want := "nothing outstanding: every section of OTHR-SPEC-1 is planned and executed\n"; out != want {
		t.Errorf("output = %q; want %q", out, want)
	}
}

// TestDocTodoReadsOnlyTheTargetsProject pins the corpus the walk parses to
// the target's project. Every fixture carries one foreign document with no
// frontmatter, so a walk that read it would fail to parse; this test states
// the rule the others only rely on, and checks the body was never fetched.
func TestDocTodoReadsOnlyTheTargetsProject(t *testing.T) {
	srv := setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanStaleDraftBody}, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	if got := srv.bodyCalls.Load(); got != 2 {
		t.Errorf("fetched %d bodies; want 2 (the project's spec and plan, never the foreign document)", got)
	}
}

// TestDocTodoThinBodyDegrades reproduces WL-724: a stored body with no
// frontmatter — the shape `lode doc import` lands for a file corpus —
// aborted the whole errgroup, so every ref on that project reported one
// unrelated document and no work list. The walk now answers. Status and
// Sections no longer come from the body at all (WL-913), so a thin plan is
// no longer a degradation worth a footer note: WL-PLAN-2 simply covers
// nothing, the same as an accepted plan that declared no `covers` ever would.
func TestDocTodoThinBodyDegrades(t *testing.T) {
	setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{
			"WL-PLAN-1": todoPlanOpen,
			"WL-PLAN-2": "# Plan 1-2 — Imported without frontmatter\n\nBody.\n",
		}, noTasks)

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"WL-SPEC-1",
		"unplanned", // sec-2's gap: the walk ran
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\noutput:\n%s", want, out)
		}
	}
	if strings.Contains(out, "WL-PLAN-2") {
		t.Errorf("thin plan reported, though it declared no covers claim:\n%s", out)
	}
	if strings.Contains(out, "notes (") {
		t.Errorf("footer states a degradation that no longer exists:\n%s", out)
	}
}

// TestDocTodoUnresolvedRefWithoutConfigKey pins WL-756: a covers edge the
// backbone stored unresolved still counts when its text is the ref of a spec
// the walk holds, whether or not .worklode/config.toml carries a project_key.
func TestDocTodoUnresolvedRefWithoutConfigKey(t *testing.T) {
	srv := setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen}, noTasks)
	srv.edgeOverrides = map[string][]model.DocEdge{
		"WL-PLAN-1": {{Type: "covers", ToExternal: "WL-SPEC-1#sec-1"}},
	}
	// The state that failed: current_project set, project_key absent.
	repo, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	cfg := filepath.Join(repo, ".worklode", "config.toml")
	if err := os.WriteFile(cfg, []byte("current_project = \"proj\"\n"), 0o600); err != nil {
		t.Fatalf("rewrite repo config: %v", err)
	}

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	var got docTodoResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode --json: %v\noutput: %s", err, out)
	}
	var sawUnexecuted bool
	for _, it := range got.Items {
		if it.Type == designdoc.TodoUnexecuted && it.Anchor == "sec-1" {
			sawUnexecuted = true
		}
		if slices.Contains(it.Anchors, "sec-1") {
			t.Errorf("sec-1 reported as %s despite its covering plan: %+v", it.Type, it)
		}
	}
	if !sawUnexecuted {
		t.Errorf("sec-1's covering plan not attributed:\n%s", out)
	}
	for _, n := range got.Diagnostics.Notes {
		if strings.Contains(n, "names no document in this corpus") {
			t.Errorf("target reported unresolvable: %q", n)
		}
	}
}

// TestDocTodoUnresolvableCoversIsStated pins the other half of WL-756: a
// covers target that names no spec of the corpus is named in the footer, never
// silently reclassified as an unplanned section. A covers edge to a rule no
// spec arranges names no document at all, so it is not one of them.
func TestDocTodoUnresolvableCoversIsStated(t *testing.T) {
	srv := setupTodoCorpus(t,
		map[string]string{"WL-SPEC-1": todoSpec},
		map[string]string{"WL-PLAN-1": todoPlanOpen}, noTasks)
	srv.edgeOverrides = map[string][]model.DocEdge{"WL-PLAN-1": {
		{Type: "covers", ToExternal: "WL-ADR-36#sec-2"},
		{Type: "covers", ToDoc: 99, ToKind: "spec", ToKey: "WL", ToNumber: 40, ToSlug: "withdrawn", ToAnchor: "sec-1"},
		{Type: "covers", ToRule: "WL-REQ-1862"},
	}}

	out, err := runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
	if err != nil {
		t.Fatalf("doc todo: %v\noutput: %s", err, out)
	}
	var got docTodoResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode --json: %v\noutput: %s", err, out)
	}
	const why = ", which names no document in this corpus: the sections it claims read as unplanned"
	want := []string{"WL-PLAN-1 covers WL-ADR-36" + why, "WL-PLAN-1 covers WL-SPEC-40" + why}
	if !slices.Equal(got.Diagnostics.Notes, want) {
		t.Errorf("notes = %q; want %q", got.Diagnostics.Notes, want)
	}
}

// todoStoredSpec requires spec 2 and has four sections: covered by one plan,
// by two, by one, and deferred.
const todoStoredSpec = `---
status: accepted
requires: WL-SPEC-2
---
# Spec 1 — Example

## 1. First {#sec-1}

## 2. Second {#sec-2}

## 3. Third {#sec-3}

## 4. Fourth {#sec-4}
`

const todoStoredOther = `---
status: accepted
---
# Spec 2 — Other

## 1. Only {#sec-1}
`

var todoStoredPlans = map[string]string{
	"WL-PLAN-1": `---
status: accepted
covers:
  - WL-SPEC-1#sec-1
defers:
  - spec: WL-SPEC-1#sec-4
    to: WL-SPEC-2
---
# Plan 1-1 — First
`,
	"WL-PLAN-2": `---
status: accepted
covers:
  - WL-SPEC-1#sec-2
---
# Plan 1-2 — Second
`,
	"WL-PLAN-3": `---
status: accepted
covers:
  - WL-SPEC-1#sec-2
  - WL-SPEC-1#sec-3
---
# Plan 1-3 — Third
`,
}

// todoStoredEdges is what the backbone holds for the fixtures above, keyed by
// ref: the same claims, stated without any header to derive them from.
var todoStoredEdges = map[string][]model.DocEdge{
	"WL-SPEC-1": {{Type: "requires", ToDoc: 2, ToKind: "spec", ToKey: "WL", ToNumber: 2, ToStatus: "accepted", ToProject: "proj"}},
	"WL-PLAN-1": {
		{Type: "covers", ToDoc: 1, ToKind: "spec", ToKey: "WL", ToNumber: 1, ToAnchor: "sec-1"},
		{Type: "defers", ToDoc: 1, ToKind: "spec", ToKey: "WL", ToNumber: 1, ToAnchor: "sec-4", Owner: "WL-SPEC-2"},
	},
	"WL-PLAN-2": {
		{Type: "covers", ToDoc: 1, ToKind: "spec", ToKey: "WL", ToNumber: 1, ToAnchor: "sec-2"},
	},
	"WL-PLAN-3": {
		{Type: "covers", ToDoc: 1, ToKind: "spec", ToKey: "WL", ToNumber: 1, ToAnchor: "sec-2"},
		{Type: "covers", ToDoc: 1, ToKind: "spec", ToKey: "WL", ToNumber: 1, ToAnchor: "sec-3"},
	},
}

// stripHeader drops a fixture body's frontmatter block, the shape WL-914
// leaves every stored body in.
func stripHeader(body string) string {
	if rest, ok := strings.CutPrefix(body, "---\n"); ok {
		if _, after, ok := strings.Cut(rest, "\n---\n"); ok {
			return after
		}
	}
	return body
}

// TestDocTodoReadsStoredEdges pins WL-913 end to end: bodies with no header,
// whose detail edges carry the covers, defers and requires claims, print the same `lode doc todo` report, text and
// --json, as the header-carrying fixture.
func TestDocTodoReadsStoredEdges(t *testing.T) {
	report := func(t *testing.T, stored bool) (text, js string) {
		specs := map[string]string{"WL-SPEC-1": todoStoredSpec, "WL-SPEC-2": todoStoredOther}
		plans := todoStoredPlans
		if stored {
			for _, m := range []*map[string]string{&specs, &plans} {
				bare := map[string]string{}
				for name, body := range *m {
					bare[name] = stripHeader(body)
				}
				*m = bare
			}
		}
		srv := setupTodoCorpus(t, specs, plans, noTasks)
		if stored {
			srv.edgeOverrides = todoStoredEdges
		}
		text, err := runLode(t, "doc", "todo", "WL-SPEC-1")
		if err != nil {
			t.Fatalf("doc todo: %v\noutput: %s", err, text)
		}
		js, err = runLode(t, "doc", "todo", "WL-SPEC-1", "--json")
		if err != nil {
			t.Fatalf("doc todo --json: %v\noutput: %s", err, js)
		}
		return text, js
	}
	var headerText, headerJSON, storedText, storedJSON string
	t.Run("header", func(t *testing.T) { headerText, headerJSON = report(t, false) })
	t.Run("stored", func(t *testing.T) { storedText, storedJSON = report(t, true) })

	// The header report is the baseline, so pin what it classifies: every
	// covered section's plan is unexecuted, and sec-4 is deferred.
	rows := map[string]bool{}
	for line := range strings.SplitSeq(headerText, "\n") {
		if f := strings.Fields(line); len(f) >= 2 {
			rows[f[0]+" "+f[1]] = true
		}
	}
	for _, want := range []string{"unexecuted sec-1", "unexecuted sec-2"} {
		if !rows[want] {
			t.Errorf("header report has no %q row:\n%s", want, headerText)
		}
	}
	for _, unwanted := range []string{"unplanned sec-3", "unplanned sec-4"} {
		if rows[unwanted] {
			t.Errorf("header report has a %q row:\n%s", unwanted, headerText)
		}
	}
	if !strings.Contains(headerText, "WL-SPEC-1 requires WL-SPEC-2") {
		t.Errorf("header report does not name the requires edge:\n%s", headerText)
	}
	if storedText != headerText {
		t.Errorf("stored-edge report differs from the header one\nstored:\n%s\nheader:\n%s", storedText, headerText)
	}
	if storedJSON != headerJSON {
		t.Errorf("stored-edge --json differs from the header one\nstored: %s\nheader: %s", storedJSON, headerJSON)
	}
}
