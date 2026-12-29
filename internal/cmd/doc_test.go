package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// docTestBody is a minimal well-formed document: an H1 title and no
// frontmatter, sufficient for parseDocBody (internal/store/docs.go) on any
// kind — a plan needs no sections, and a spec/ADR with no numbered headings
// has nothing for the anchor lint to reject.
const docTestBody = "# Test Document\n\nSome body text.\n"

// docPlanMintBody is a well-formed plan in the mintable ## Tasks format
// (WL-REQ-173): two definitions, no blockers, for the CLI's plan-accept and
// `task list --plan` tests.
const docPlanMintBody = `---
status: draft
---

# A mintable plan

## Tasks

### Task 1 — First task

` + "```yaml" + `
kind: feature
priority: high
` + "```" + `

Do the first thing.

### Task 2 — Second task

` + "```yaml" + `
kind: bug
priority: medium
` + "```" + `

Do the second thing.
`

// writeDocFile writes content to a temp file and returns its path, for
// commands that read a document body via --file.
func writeDocFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "doc.md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write doc file: %v", err)
	}
	return path
}

// --- flag validation (no server needed) --------------------------------

func TestDocAddUnknownKind(t *testing.T) {
	file := writeDocFile(t, docTestBody)
	cmd := newDocAddCmd()
	cmd.SetArgs([]string{"--kind", "bogus", "--slug", "s", "--file", file, "--project", "proj"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Fatalf("err = %v; want it to say unknown kind", err)
	}
}

func TestDocAddMissingFile(t *testing.T) {
	cmd := newDocAddCmd()
	cmd.SetArgs([]string{"--kind", "spec", "--slug", "s", "--project", "proj"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `"file"`) {
		t.Fatalf("err = %v; want cobra's required-flag error naming \"file\"", err)
	}
}

func TestDocAddMissingSlug(t *testing.T) {
	file := writeDocFile(t, docTestBody)
	cmd := newDocAddCmd()
	cmd.SetArgs([]string{"--kind", "spec", "--file", file, "--project", "proj"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `"slug"`) {
		t.Fatalf("err = %v; want cobra's required-flag error naming \"slug\"", err)
	}
}

func TestDocEditMissingFile(t *testing.T) {
	cmd := newDocEditCmd()
	cmd.SetArgs([]string{"5"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--file, --title or --issued") {
		t.Fatalf("err = %v; want it to name --file, --title and --issued", err)
	}
}

// TestDocEditRefusesHeader: a body file opening with a header is refused
// before any request (WL-REQ-168).
func TestDocEditRefusesHeader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(file, []byte("---\nstatus: draft\n---\n\n# T\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := newDocEditCmd()
	cmd.SetArgs([]string{"5", "--file", file})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "headers are accepted only by lode doc add and lode doc import (WL-REQ-168)") {
		t.Fatalf("err = %v; want the client-side header refusal", err)
	}
}

// TestDocUnlinkOnDeletedDoc: unlinking a requires edge reaches a deleted
// document by its slug, through the CLI and the API (WL-REQ-1907).
func TestDocUnlinkOnDeletedDoc(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := context.Background()
	var ids []int64
	for i, slug := range []string{"my-spec", "other-spec"} {
		d, _, err := c.CreateDoc(ctx, model.CreateDocInput{
			Project: "proj", Kind: "spec", Number: i + 1, Slug: slug, Body: docTestBody,
		})
		if err != nil {
			t.Fatalf("create %s: %v", slug, err)
		}
		ids = append(ids, d.ID)
	}
	for _, args := range [][]string{
		{"doc", "link", "my-spec", "--requires", "other-spec"},
		{"doc", "delete", "my-spec", "--justification", "test"},
		{"doc", "delete", "other-spec", "--justification", "test"},
		{"doc", "unlink", "my-spec", "--requires", "other-spec"},
	} {
		if out, err := runLode(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	d, _, err := c.GetDoc(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Edges) != 0 || d.Tombstone == nil {
		t.Errorf("edges = %+v, tombstone = %v; want no edges on a document still deleted", d.Edges, d.Tombstone)
	}
}

// TestDocLinkFlags: lode doc link and unlink take exactly one relation flag,
// write the edge the server routes, and lode doc edit --title sets the title.
func TestDocLinkFlags(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := context.Background()
	for i, slug := range []string{"my-spec", "other-spec"} {
		if _, _, err := c.CreateDoc(ctx, model.CreateDocInput{
			Project: "proj", Kind: "spec", Number: i + 1, Slug: slug, Body: docTestBody,
		}); err != nil {
			t.Fatalf("create %s: %v", slug, err)
		}
	}
	edges := func() []model.DocEdge {
		id, err := resolveDocID(ctx, c, "my-spec")
		if err != nil {
			t.Fatal(err)
		}
		d, _, err := c.GetDoc(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Edges
	}

	if out, err := runLode(t, "doc", "link", "my-spec", "--requires", "other-spec"); err != nil {
		t.Fatalf("doc link: %v\n%s", err, out)
	}
	if e := edges(); len(e) != 1 || e[0].Type != "requires" || e[0].ToSlug != "other-spec" {
		t.Errorf("edges = %+v, want requires other-spec", e)
	}
	if out, err := runLode(t, "doc", "unlink", "my-spec", "--requires", "other-spec"); err != nil {
		t.Fatalf("doc unlink: %v\n%s", err, out)
	}
	if e := edges(); len(e) != 0 {
		t.Errorf("edges after unlink = %+v, want none", e)
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"doc", "link", "my-spec"}, "pass one of --covers"},
		{[]string{"doc", "link", "my-spec", "--requires", "a", "--covers", "b"}, "none of the others can be"},
		{[]string{"doc", "link", "my-spec", "--requires", "a", "--owner", "b"}, "--owner goes with --defers"},
	} {
		if _, err := runLode(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}

	out, err := runLode(t, "doc", "edit", "my-spec", "--title", "Renamed", "--json")
	if err != nil {
		t.Fatalf("doc edit --title: %v\n%s", err, out)
	}
	var d model.DocDetail
	if err := json.Unmarshal([]byte(out), &d); err != nil || d.Title != "Renamed" {
		t.Errorf("doc edit --title --json = %q (%v), want a DocDetail titled Renamed", out, err)
	}
}

func TestDocReviseFileAndAcceptMutuallyExclusive(t *testing.T) {
	cmd := newDocReviseCmd()
	cmd.SetArgs([]string{"5", "--file", "whatever.md", "--accept"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "none of the others can be") {
		t.Fatalf("err = %v; want cobra mutual-exclusion error", err)
	}
}

// --- doc ref resolution (WL-REQ-168; needs a real server) -----------------

func TestResolveDocIDNumeric(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	d, _, err := c.CreateDoc(context.Background(), model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 1, Slug: "my-spec", Body: docTestBody,
	})
	if err != nil {
		t.Fatalf("create doc: %v", err)
	}
	id, err := resolveDocID(context.Background(), c, strconv.FormatInt(d.ID, 10))
	if err != nil {
		t.Fatalf("resolveDocID numeric: %v", err)
	}
	if id != d.ID {
		t.Fatalf("resolveDocID numeric = %d, want %d", id, d.ID)
	}
}

func TestResolveDocIDBySlug(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	d, _, err := c.CreateDoc(context.Background(), model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 1, Slug: "my-spec", Body: docTestBody,
	})
	if err != nil {
		t.Fatalf("create doc: %v", err)
	}
	id, err := resolveDocID(context.Background(), c, "my-spec")
	if err != nil {
		t.Fatalf("resolveDocID by slug: %v", err)
	}
	if id != d.ID {
		t.Fatalf("resolveDocID by slug = %d, want %d", id, d.ID)
	}
}

func TestResolveDocIDUnmatchedRef(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	if _, err := resolveDocID(context.Background(), c, "no-such-slug"); err == nil ||
		!strings.Contains(err.Error(), "no-such-slug") {
		t.Fatalf("resolveDocID unmatched ref: err = %v, want it to name the ref", err)
	}
}

// TestResolveDocIDAmbiguousSlug: the same slug in two projects (slugs are
// unique per project, not globally) is refused rather than picking one.
func TestResolveDocIDAmbiguousSlug(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	if _, _, err := c.CreateProject(context.Background(),
		model.CreateProjectInput{ID: "proj2", Name: "Proj2", Key: "PROJ2"}); err != nil {
		t.Fatalf("create project 2: %v", err)
	}
	if _, _, err := c.CreateDoc(context.Background(), model.CreateDocInput{
		Project: "proj", Kind: "spec", Number: 1, Slug: "dup", Body: docTestBody,
	}); err != nil {
		t.Fatalf("create doc 1: %v", err)
	}
	if _, _, err := c.CreateDoc(context.Background(), model.CreateDocInput{
		Project: "proj2", Kind: "spec", Number: 1, Slug: "dup", Body: docTestBody,
	}); err != nil {
		t.Fatalf("create doc 2: %v", err)
	}
	if _, err := resolveDocID(context.Background(), c, "dup"); err == nil || !strings.Contains(err.Error(), "dup") {
		t.Fatalf("resolveDocID ambiguous slug: err = %v, want it to name the ref", err)
	}
}

// TestDocAcceptBySlugPrintsMintedTasks: `lode doc accept <slug>` resolves the
// ref and, for a plan, reports the minted task ids (WL-REQ-174).
func TestDocAcceptBySlugPrintsMintedTasks(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	planFile := writeDocFile(t, docPlanMintBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "mint-plan", "--file", planFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}
	out, err := runLode(t, "doc", "accept", "mint-plan")
	if err != nil {
		t.Fatalf("doc accept mint-plan: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "accepted doc") || !strings.Contains(out, "minted tasks:") {
		t.Fatalf("doc accept output = %q, want it to report the minted tasks", out)
	}
}

// TestDocSubmitBySlug: `lode doc submit <slug>` resolves the ref, reports the
// document it submitted, and leaves the document's status alone — submission
// is an event, not a status (WL-REQ-170).
func TestDocSubmitBySlug(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	specFile := writeDocFile(t, docTestBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "1", "--slug", "my-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}

	out, err := runLode(t, "doc", "submit", "my-spec")
	if err != nil {
		t.Fatalf("doc submit my-spec: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "submitted doc") {
		t.Fatalf("doc submit output = %q, want it to report the submission", out)
	}

	out, err = runLode(t, "doc", "submit", "my-spec", "--json")
	if err != nil {
		t.Fatalf("doc submit --json: %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out); got.Status != "draft" {
		t.Errorf("doc submit: status = %q, want draft (submission moves no column)", got.Status)
	}
}

// --- happy paths, against a real store + server -------------------------

// docJSON decodes a `--json` command's stdout into a model.Doc.
func docJSON(t *testing.T, out string) model.Doc {
	t.Helper()
	var d model.Doc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("decode doc %q: %v", out, err)
	}
	return d
}

// TestDocFileFlagRejectsEmptyPath pins the --file flag against an empty value.
// MarkFlagRequired only checks that the flag was set, so `--file ""` reaches
// readBodyFile; resolving it to an empty body would create a doc with no
// content, and on `doc edit` would overwrite one that had some.
func TestDocFileFlagRejectsEmptyPath(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "902", "--slug", "empty-file-adr", "--file", ""); err == nil {
		t.Fatal(`doc add --file "": want error, got nil`)
	}
	out, err := runLode(t, "doc", "list", "--project", "proj", "--json")
	if err != nil {
		t.Fatalf("doc list: %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "empty-file-adr") {
		t.Fatalf(`doc add --file "" created a document anyway: %s`, out)
	}

	// Same guard on the edit side: the body must survive a rejected --file.
	specFile := writeDocFile(t, docTestBody)
	out, err = runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "902", "--slug", "keeps-its-body", "--file", specFile, "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	idArg := strconv.FormatInt(docJSON(t, out).ID, 10)

	if _, err := runLode(t, "doc", "edit", idArg, "--file", ""); err == nil {
		t.Fatal(`doc edit --file "": want error, got nil`)
	}
	out, err = runLode(t, "doc", "show", idArg, "--json")
	if err != nil {
		t.Fatalf("doc show: %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out).Body; got != docTestBody {
		t.Fatalf(`body after rejected --file "" = %q, want it untouched`, got)
	}
}

// TestDocAddAutoAssignsNumber: omitting --number for a spec/ADR gets the next
// free number for its (project, kind) rather than refusing (WL-REQ-168).
func TestDocAddAutoAssignsNumber(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	specFile := writeDocFile(t, docTestBody)

	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "auto-numbered", "--file", specFile, "--json")
	if err != nil {
		t.Fatalf("doc add (no --number): %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out); got.Number != 1 {
		t.Errorf("doc add (no --number): number = %d, want 1 (auto-assigned)", got.Number)
	}
}

func TestDocLifecycle(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	specFile := writeDocFile(t, docTestBody)

	// add
	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "1", "--slug", "test-spec", "--file", specFile, "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	created := docJSON(t, out)
	if created.ID == 0 {
		t.Fatalf("doc add: id = 0, want a generated id")
	}
	if created.Title != "Test Document" {
		t.Errorf("doc add: title = %q, want the body's H1", created.Title)
	}
	if created.Status != "draft" {
		t.Errorf("doc add: status = %q, want draft", created.Status)
	}
	id := created.ID
	idArg := strconv.FormatInt(id, 10)

	// add: non-json prints a table with the id and title.
	out, err = runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "2", "--slug", "test-adr", "--file", specFile)
	if err != nil {
		t.Fatalf("doc add (table): %v\noutput: %s", err, out)
	}
	// The kind is in the ref now, not a column of its own.
	if !strings.Contains(out, "Test Document") || !strings.Contains(out, "PROJ-SPEC-2") {
		t.Errorf("doc add table output = %q, want it to mention the title and the ref", out)
	}

	// list
	out, err = runLode(t, "doc", "list", "--project", "proj", "--json")
	if err != nil {
		t.Fatalf("doc list: %v\noutput: %s", err, out)
	}
	var listed struct {
		Docs []model.Doc `json:"docs"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode doc list %q: %v", out, err)
	}
	if len(listed.Docs) != 2 {
		t.Fatalf("doc list: got %d docs, want 2", len(listed.Docs))
	}

	// show
	out, err = runLode(t, "doc", "show", idArg, "--json")
	if err != nil {
		t.Fatalf("doc show: %v\noutput: %s", err, out)
	}
	var detail model.DocDetail
	if err := json.Unmarshal([]byte(out), &detail); err != nil {
		t.Fatalf("decode doc detail %q: %v", out, err)
	}
	if !strings.Contains(string(detail.Body), "Some body text.") {
		t.Errorf("doc show: body = %q, want it to contain the source body", detail.Body)
	}

	// show: non-json renders the body.
	out, err = runLode(t, "doc", "show", idArg)
	if err != nil {
		t.Fatalf("doc show (rendered): %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "Some body text.") {
		t.Errorf("doc show rendered output = %q, want it to contain the body", out)
	}

	// edit
	editedBody := "# Test Document\n\nEdited body text.\n"
	editFile := writeDocFile(t, editedBody)
	out, err = runLode(t, "doc", "edit", idArg, "--file", editFile, "--json")
	if err != nil {
		t.Fatalf("doc edit: %v\noutput: %s", err, out)
	}
	edited := docJSON(t, out)
	if string(edited.Body) != editedBody {
		t.Errorf("doc edit: body = %q, want %q", edited.Body, editedBody)
	}

	// accept
	out, err = runLode(t, "doc", "accept", idArg, "--json")
	if err != nil {
		t.Fatalf("doc accept: %v\noutput: %s", err, out)
	}
	accepted := docJSON(t, out)
	if accepted.Status != "accepted" {
		t.Errorf("doc accept: status = %q, want accepted", accepted.Status)
	}

	// accept: non-json reports the new status.
	// (accept is a one-shot transition; re-derive a fresh accepted doc for
	// the table-output check instead of accepting this one twice.)
	adrOut, err := runLode(t, "doc", "list", "--project", "proj", "--status", "draft", "--json")
	if err != nil {
		t.Fatalf("doc list --status draft: %v\noutput: %s", err, adrOut)
	}
	var adrListed struct {
		Docs []model.Doc `json:"docs"`
	}
	if err := json.Unmarshal([]byte(adrOut), &adrListed); err != nil {
		t.Fatalf("decode doc list %q: %v", adrOut, err)
	}
	if len(adrListed.Docs) != 1 {
		t.Fatalf("doc list --status draft: got %d docs, want 1", len(adrListed.Docs))
	}
	adrID := strconv.FormatInt(adrListed.Docs[0].ID, 10)
	out, err = runLode(t, "doc", "accept", adrID)
	if err != nil {
		t.Fatalf("doc accept (table): %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "accepted") || !strings.Contains(out, "status accepted") {
		t.Errorf("doc accept output = %q, want it to report the new status", out)
	}

	// revise: open
	out, err = runLode(t, "doc", "revise", idArg, "--json")
	if err != nil {
		t.Fatalf("doc revise (open): %v\noutput: %s", err, out)
	}
	var rev model.DocRevision
	if err := json.Unmarshal([]byte(out), &rev); err != nil {
		t.Fatalf("decode revision %q: %v", out, err)
	}
	if rev.Doc != id {
		t.Errorf("doc revise (open): doc = %d, want %d", rev.Doc, id)
	}

	// revise: update the candidate's body
	revisedBody := "# Test Document\n\nRevised candidate body.\n"
	revFile := writeDocFile(t, revisedBody)
	out, err = runLode(t, "doc", "revise", idArg, "--file", revFile, "--json")
	if err != nil {
		t.Fatalf("doc revise --file: %v\noutput: %s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &rev); err != nil {
		t.Fatalf("decode revision %q: %v", out, err)
	}
	if rev.Body != revisedBody {
		t.Errorf("doc revise --file: body = %q, want %q", rev.Body, revisedBody)
	}

	// revise: --discard withdraws the candidate and frees the slot, so the
	// open above can be repeated and the accept below still has one to land.
	out, err = runLode(t, "doc", "revise", idArg, "--discard")
	if err != nil {
		t.Fatalf("doc revise --discard: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "discarded the candidate revision") {
		t.Errorf("doc revise --discard output = %q, want it to report the withdrawal", out)
	}
	if out, err := runLode(t, "doc", "revise", idArg, "--discard"); err == nil {
		t.Errorf("doc revise --discard with nothing open: want an error, got %q", out)
	}
	if out, err := runLode(t, "doc", "revise", idArg, "--json"); err != nil {
		t.Fatalf("doc revise (reopen after a discard): %v\noutput: %s", err, out)
	}
	if out, err := runLode(t, "doc", "revise", idArg, "--file", revFile, "--json"); err != nil {
		t.Fatalf("doc revise --file (after a discard): %v\noutput: %s", err, out)
	}

	// revise: land the candidate
	out, err = runLode(t, "doc", "revise", idArg, "--accept", "--json")
	if err != nil {
		t.Fatalf("doc revise --accept: %v\noutput: %s", err, out)
	}
	landed := docJSON(t, out)
	if landed.Version != 3 {
		t.Errorf("doc revise --accept: version = %d, want 3 (draft edit, then the landed revision)", landed.Version)
	}
	if string(landed.Body) != revisedBody {
		t.Errorf("doc revise --accept: body = %q, want %q", landed.Body, revisedBody)
	}
}

// TestDocShowVersion covers `lode doc show <ref> --version N`: it reads back a
// past version instead of the current one, and the rendered view says so.
func TestDocShowVersion(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	specFile := writeDocFile(t, docTestBody)
	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "test-plan", "--file", specFile, "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	idArg := strconv.FormatInt(docJSON(t, out).ID, 10)

	editFile := writeDocFile(t, "# Test Document\n\nEdited body text.\n")
	if out, err := runLode(t, "doc", "edit", idArg, "--file", editFile, "--json"); err != nil {
		t.Fatalf("doc edit: %v\noutput: %s", err, out)
	}

	out, err = runLode(t, "doc", "show", idArg, "--version", "1", "--json")
	if err != nil {
		t.Fatalf("doc show --version 1 --json: %v\noutput: %s", err, out)
	}
	var v1 model.DocVersion
	if err := json.Unmarshal([]byte(out), &v1); err != nil {
		t.Fatalf("decode doc version %q: %v", out, err)
	}
	if v1.Body != docTestBody {
		t.Errorf("doc show --version 1: body = %q, want the pre-edit body %q", v1.Body, docTestBody)
	}

	out, err = runLode(t, "doc", "show", idArg, "--version", "1")
	if err != nil {
		t.Fatalf("doc show --version 1 (rendered): %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "not the current version") {
		t.Errorf("doc show --version 1 rendered output = %q, want it to flag a stale version", out)
	}

	out, err = runLode(t, "doc", "show", idArg, "--version", "2")
	if err != nil {
		t.Fatalf("doc show --version 2 (rendered): %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "not the current version") {
		t.Errorf("doc show --version 2 rendered output = %q, want no stale-version note", out)
	}
	if !strings.Contains(out, "Edited body text.") {
		t.Errorf("doc show --version 2 rendered output = %q, want the current body", out)
	}
}

// TestDocVersionsCmd covers `lode doc versions <ref>`: the version history
// list, newest first.
func TestDocVersionsCmd(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	specFile := writeDocFile(t, docTestBody)
	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "test-plan", "--file", specFile, "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	idArg := strconv.FormatInt(docJSON(t, out).ID, 10)

	editFile := writeDocFile(t, "# Test Document\n\nEdited body text.\n")
	if out, err := runLode(t, "doc", "edit", idArg, "--file", editFile, "--json"); err != nil {
		t.Fatalf("doc edit: %v\noutput: %s", err, out)
	}

	out, err = runLode(t, "doc", "versions", idArg, "--json")
	if err != nil {
		t.Fatalf("doc versions --json: %v\noutput: %s", err, out)
	}
	var versions []model.DocVersionSummary
	if err := json.Unmarshal([]byte(out), &versions); err != nil {
		t.Fatalf("decode versions %q: %v", out, err)
	}
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 {
		t.Fatalf("versions = %+v, want [2, 1]", versions)
	}

	out, err = runLode(t, "doc", "versions", idArg)
	if err != nil {
		t.Fatalf("doc versions (table): %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "VERSION") {
		t.Errorf("doc versions table output = %q, want a VERSION column", out)
	}
}

// --- list selectors (WL-REQ-186) --------------------------------------------

// TestDocListSelectorConflicts: each derived selector implies a kind and a
// status, so a contradicting filter is refused locally, before any round trip
// (WL-REQ-186). The server refuses the same combinations; this just spares the
// request.
func TestDocListSelectorConflicts(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"both selectors":                 {[]string{"--needs-planning", "--needs-execution"}, "none of the others can be"},
		"planning with draft":            {[]string{"--needs-planning", "--status", "draft"}, "accepted"},
		"planning with plan kind":        {[]string{"--needs-planning", "--kind", "plan"}, "spec"},
		"execution with draft":           {[]string{"--needs-execution", "--status", "draft"}, "accepted"},
		"execution with spec kind":       {[]string{"--needs-execution", "--kind", "spec"}, "plan"},
		"bare-superseded with draft":     {[]string{"--bare-superseded", "--status", "draft"}, "superseded"},
		"bare-superseded with plan kind": {[]string{"--bare-superseded", "--kind", "plan"}, "implies --kind spec"},
		"bare-superseded and planning":   {[]string{"--bare-superseded", "--needs-planning"}, "none of the others can be"},
		"unresolved with draft":          {[]string{"--unresolved", "--status", "draft"}, "accepted"},
		"unresolved and planning":        {[]string{"--unresolved", "--needs-planning"}, "none of the others can be"},
		"older-than without unresolved":  {[]string{"--older-than", "30d"}, "--unresolved only"},
		"older-than nonsense":            {[]string{"--unresolved", "--older-than", "a month"}, "whole number of days"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := newDocListCmd()
			cmd.SetArgs(c.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v; want it to mention %q", err, c.want)
			}
		})
	}
}

// TestCheckDocSelectorsAllowsBareSuperseded: --bare-superseded accepts no
// restatement, or one that agrees with what it implies — status=superseded
// and kind spec.
func TestCheckDocSelectorsAllowsBareSuperseded(t *testing.T) {
	for name, c := range map[string]struct{ kind, status string }{
		"no restatement":    {"", ""},
		"kind spec":         {"spec", ""},
		"status superseded": {"", "superseded"},
		"both restated":     {"spec", "superseded"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkDocSelectors(c.kind, c.status, false, false, true, false); err != nil {
				t.Fatalf("checkDocSelectors(%q, %q, bareSuperseded=true) = %v, want nil", c.kind, c.status, err)
			}
		})
	}
}

// TestCheckDocSelectorsAllowsStatusAll: --status all names no status, so it
// is not a contradiction of a derived selector's implied status — the same
// way the server's docSelectorFrom treats it
// (internal/api/docs_internal_test.go's "needs_planning with status=all"
// case). Fix review I3: the two sides must agree on this combination rather
// than the CLI refusing a request the server accepts.
func TestCheckDocSelectorsAllowsStatusAll(t *testing.T) {
	if err := checkDocSelectors("", "all", true, false, false, false); err != nil {
		t.Fatalf("checkDocSelectors(status=all, needsPlanning=true) = %v, want nil", err)
	}
}

// docSpecTwoSections is a spec with two anchored sections, so a plan covering
// one leaves exactly one planning gap.
const docSpecTwoSections = `---
status: draft
---

# A spec

## 1. Scope {#sec-1}

Scope body.

## 2. Model {#sec-2}

Model body.
`

// docPlanCoveringSec1 is a mintable plan whose covers edge names sec-1 of the
// spec above.
const docPlanCoveringSec1 = `---
status: draft
covers:
  - my-spec#sec-1
---

# Part one

## Tasks

### Task 1 — Only task

` + "```yaml" + `
kind: chore
` + "```" + `

Do it.
`

// docOwnerSpec is a minimal spec, the named owner of docPlanCoveringSec1's
// defers entry below.
const docOwnerSpec = `---
status: draft
---

# Owner spec
`

// docPlanCoveringSec1DefersSec2 covers sec-1 and defers sec-2 to owner-spec
// (WL-REQ-204), for the deferred-gap rendering case in
// TestDocListNeedsPlanningAndExecution.
const docPlanCoveringSec1DefersSec2 = `---
status: draft
covers:
  - my-spec#sec-1
defers:
  - spec: my-spec#sec-2
    to: owner-spec
---

# Part one

## Tasks

### Task 1 — Only task

` + "```yaml" + `
kind: chore
` + "```" + `

Do it.
`

// TestDocListNeedsPlanningAndExecution: both selectors reach the server and
// render — the spec with its gap anchors, including a deferred one carrying
// its owner (WL-REQ-204), and the plan with its open task.
func TestDocListNeedsPlanningAndExecution(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	ownerFile := writeDocFile(t, docOwnerSpec)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "2", "--slug", "owner-spec", "--file", ownerFile); err != nil {
		t.Fatalf("doc add owner spec: %v", err)
	}
	specFile := writeDocFile(t, docSpecTwoSections)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "1", "--slug", "my-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add spec: %v", err)
	}
	if _, err := runLode(t, "doc", "accept", "my-spec"); err != nil {
		t.Fatalf("doc accept spec: %v", err)
	}
	planFile := writeDocFile(t, docPlanCoveringSec1DefersSec2)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "part-one", "--file", planFile); err != nil {
		t.Fatalf("doc add plan: %v", err)
	}
	if _, err := runLode(t, "doc", "accept", "part-one"); err != nil {
		t.Fatalf("doc accept plan: %v", err)
	}

	out, err := runLode(t, "doc", "list", "--project", "proj", "--needs-planning")
	if err != nil {
		t.Fatalf("doc list --needs-planning: %v\noutput: %s", err, out)
	}
	// Identified by ref, not slug: the slug is the file name and left to --json.
	if !strings.Contains(out, "PROJ-SPEC-1") || !strings.Contains(out, "sec-2(deferred:PROJ-SPEC-2)") {
		t.Errorf("needs-planning output = %q, want the spec and its deferred anchor with its owner", out)
	}
	if strings.Contains(out, "sec-1") {
		t.Errorf("needs-planning output = %q, want sec-1 omitted: an accepted plan covers it", out)
	}

	out, err = runLode(t, "doc", "list", "--project", "proj", "--needs-planning", "--json")
	if err != nil {
		t.Fatalf("doc list --needs-planning --json: %v\noutput: %s", err, out)
	}
	var resp model.DocListResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode doc list %q: %v", out, err)
	}
	if len(resp.Docs) != 1 || len(resp.PlanningGaps) != 1 {
		t.Fatalf("json = %+v, want one doc and one gap", resp)
	}
	if resp.PlanningGaps[0].Sections != 2 || len(resp.PlanningGaps[0].Gaps) != 1 ||
		resp.PlanningGaps[0].Gaps[0] != (model.DocSectionGap{Anchor: "sec-2", Coverage: "deferred", Owner: "PROJ-SPEC-2"}) {
		t.Errorf("gap = %+v, want 2 sections with sec-2 deferred to PROJ-SPEC-2", resp.PlanningGaps[0])
	}

	out, err = runLode(t, "doc", "list", "--project", "proj", "--needs-execution")
	if err != nil {
		t.Fatalf("doc list --needs-execution: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "PROJ-PLAN-1") {
		t.Errorf("needs-execution output = %q, want the accepted plan", out)
	}
}

// TestDocListByOwner: `lode doc list --owner` filters to that actor's
// documents and composes with --kind rather than replacing it (WL-382 task
// 4); an owner with no documents returns an empty list, not an error.
func TestDocListByOwner(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	if err := st.CreateActor(context.Background(), "bob", "human", "Bob", false); err != nil {
		t.Fatalf("create actor bob: %v", err)
	}

	specFile := writeDocFile(t, docTestBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "alice-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add (alice spec): %v", err)
	}
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "alice-adr", "--file", writeDocFile(t, "# Alice plan\n")); err != nil {
		t.Fatalf("doc add (alice plan): %v", err)
	}
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "bob-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add (bob spec): %v", err)
	}
	if _, err := runLode(t, "doc", "set", "owner", "bob", "bob-spec"); err != nil {
		t.Fatalf("doc set owner: %v", err)
	}

	out, err := runLode(t, "doc", "list", "--project", "proj", "--owner", "bob", "--json")
	if err != nil {
		t.Fatalf("doc list --owner bob: %v\noutput: %s", err, out)
	}
	var listed struct {
		Docs []model.Doc `json:"docs"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode doc list %q: %v", out, err)
	}
	if len(listed.Docs) != 1 || listed.Docs[0].Owner != "bob" {
		t.Fatalf("doc list --owner bob = %+v, want just bob's doc", listed.Docs)
	}

	out, err = runLode(t, "doc", "list", "--project", "proj", "--owner", "alice", "--kind", "plan", "--json")
	if err != nil {
		t.Fatalf("doc list --owner alice --kind plan: %v\noutput: %s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode doc list %q: %v", out, err)
	}
	if len(listed.Docs) != 1 || listed.Docs[0].Slug != "alice-adr" {
		t.Fatalf("doc list --owner alice --kind plan = %+v, want just alice-adr", listed.Docs)
	}

	out, err = runLode(t, "doc", "list", "--project", "proj", "--owner", "carol", "--json")
	if err != nil {
		t.Fatalf("doc list --owner carol: %v\noutput: %s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("decode doc list %q: %v", out, err)
	}
	if len(listed.Docs) != 0 {
		t.Fatalf("doc list --owner carol = %+v, want an empty list, not an error", listed.Docs)
	}
}

// TestDocLint covers `lode doc lint` (no file argument) end to end: an
// unresolved covers ref and a resolved-but-bad-anchor covers ref are both
// reported, in both human and --json output, and the command exits non-zero
// while findings exist (matching `lode doc lint <file>`, its local/file-based
// sibling) — clean of them, it exits zero.
func TestDocLint(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	specFile := writeDocFile(t, docSpecTwoSections)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "my-spec", "--file", specFile); err != nil {
		t.Fatalf("doc add spec: %v", err)
	}

	lintPlanBody := `---
status: draft
covers:
  - my-spec#sec-1
  - my-spec#sec-99
  - 999-nowhere.md#sec-1
---

# Plan under lint
`
	planFile := writeDocFile(t, lintPlanBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "lint-plan", "--file", planFile); err != nil {
		t.Fatalf("doc add plan: %v", err)
	}

	out, err := runLode(t, "doc", "lint", "--project", "proj")
	if err == nil {
		t.Fatalf("doc lint: err = nil, want a non-zero exit while findings exist\noutput: %s", out)
	}
	if !strings.Contains(out, "999-nowhere.md#sec-1") || !strings.Contains(out, "sec-99") {
		t.Errorf("doc lint output = %q, want both dangling references named", out)
	}
	if strings.Contains(out, "my-spec#sec-1\n") || strings.Contains(out, " sec-1 ") {
		t.Errorf("doc lint output = %q, want the resolved sec-1 ref omitted", out)
	}

	out, err = runLode(t, "doc", "lint", "--project", "proj", "--json")
	if err == nil {
		t.Fatalf("doc lint --json: err = nil, want a non-zero exit while findings exist\noutput: %s", out)
	}
	var findings []model.DocLintFinding
	if err := json.Unmarshal([]byte(out), &findings); err != nil {
		t.Fatalf("decode doc lint --json %q: %v", out, err)
	}
	if len(findings) != 2 {
		t.Fatalf("findings = %+v, want exactly 2", findings)
	}

	// A project with no documents at all is clean: exit 0.
	if _, _, err := c.CreateProject(context.Background(), model.CreateProjectInput{ID: "clean", Name: "Clean", Key: "CLEAN"}); err != nil {
		t.Fatalf("create project clean: %v", err)
	}
	if out, err := runLode(t, "doc", "lint", "--project", "clean"); err != nil {
		t.Fatalf("doc lint (clean project): %v\noutput: %s", err, out)
	}
}

// --- lode doc lint <file> (the local pre-accept lint, WL-REQ-182) -----------

func TestDocLintFile(t *testing.T) {
	cases := map[string]struct {
		body     string
		wantErr  bool
		contains []string
	}{
		"clean spec": {
			body:     docSpecTwoSections,
			contains: []string{"no problems"},
		},
		"duplicate anchor": {
			body:    "# T\n\n## A {#sec-1}\n\nx\n\n## B {#sec-1}\n\ny\n",
			wantErr: true, contains: []string{"#sec-1 is claimed by both"},
		},
		"anchor disagrees with number": {
			body:    "# T\n\n## 1. A {#sec-9}\n\nx\n",
			wantErr: true, contains: []string{"numbered 1 but anchored #sec-9"},
		},
		"section too deep": {
			body: "# T\n\n## 1. A {#sec-1}\n\nx\n\n### 1.1 B {#sec-1.1}\n\ny\n" +
				"\n#### 1.1.1 C {#sec-1.1.1}\n\nz\n\n##### 1.1.1.1 D {#sec-1.1.1.1}\n\nw\n",
			wantErr: true, contains: []string{"sec-1.1.1.1", "depth"},
		},
		"every finding is reported": {
			body:    "# T\n\n## 1. A {#sec-9}\n\nx\n\n## B {#sec-2}\n\ny\n\n## C {#sec-2}\n\nz\n",
			wantErr: true, contains: []string{"numbered 1 but anchored #sec-9", "#sec-2 is claimed by both"},
		},
		"well-formed plan": {
			body:     docPlanCoveringSec1,
			contains: []string{"no problems"},
		},
		"plan with an unparseable task": {
			body: "---\nstatus: draft\ncovers: NO-SPEC\n---\n\n# P\n\n## Tasks\n\n" +
				"### Task 1 — No fence\n\nprose only\n",
			wantErr: true, contains: []string{"task 1", "kind is required"},
		},
		"plan with a task swallowed by an unclosed fence": {
			body: "---\nstatus: draft\ncovers: NO-SPEC\n---\n\n# P\n\n## Tasks\n\n" +
				"### Task 1 — Open\n\n```yaml\nkind: chore\n```\n\n```\nnever closed\n\n" +
				"### Task 2 — Lost\n\n```yaml\nkind: chore\n```\n",
			wantErr: true, contains: []string{"### Task 2 — Lost", "unclosed fence"},
		},
		// A spec is not a plan, so its "## Tasks" section is prose: the
		// plan-task check is skipped rather than guessed at.
		"tasks section in a non-plan is not linted as a plan": {
			body:     "# T\n\n## Tasks\n\n### Not a task heading\n\nprose\n",
			contains: []string{"no problems"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			file := writeDocFile(t, tc.body)
			cmd := newDocLintCmd()
			out := &strings.Builder{}
			cmd.SetArgs([]string{file})
			cmd.SetOut(out)
			cmd.SetErr(out)
			err := cmd.Execute()
			if tc.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr = %v\noutput: %s", err, tc.wantErr, out)
			}
			for _, want := range tc.contains {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output = %q, want it to contain %q", out.String(), want)
				}
			}
		})
	}
}

func TestDocLintFileMissingFile(t *testing.T) {
	cmd := newDocLintCmd()
	cmd.SetArgs([]string{filepath.Join(t.TempDir(), "nope.md")})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil {
		t.Fatal("err = nil, want the read to fail")
	}
}

// TestDocAddRecordsWorktreeTask walks the whole chain WL-REQ-177 needs: `lode
// worktree next` binds a worktree to a task, and a `lode doc add` run from inside that
// worktree records the binding on the document. The CLI reads the task the
// same way every other worktree-aware command does, so claiming into a
// worktree is the only setup a document author does.
func TestDocAddRecordsWorktreeTask(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	task := createTestTask(t, c, "Write the spec")

	root := initGitRepo(t)
	t.Chdir(root)
	if out, err := runLode(t, "work", "next", task.ID, "--json"); err != nil {
		t.Fatalf("lode work next: %v\noutput: %s", err, out)
	}
	t.Chdir(filepath.Join(root, worktree.DefaultBase, task.ID+"-write-the-spec"))

	file := writeDocFile(t, docTestBody)
	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "1", "--slug", "test-spec", "--file", file, "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out).GeneratedByTask; got != task.ID {
		t.Errorf("generated_by_task = %q, want %q: a document written under a "+
			"leased worktree records the task that wrote it", got, task.ID)
	}

	// The same command outside any worktree records no task and still creates
	// the document — an ad hoc author is not refused (migration 0044).
	t.Chdir(t.TempDir())
	out, err = runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "2", "--slug", "test-adr", "--file", file, "--json")
	if err != nil {
		t.Fatalf("doc add outside a worktree: %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out).GeneratedByTask; got != "" {
		t.Errorf("generated_by_task = %q, want empty outside a bound worktree", got)
	}
}

// TestDocWithdrawAndUnresolved is WL-REQ-170's two verbs end to end: an
// accepted spec nothing has executed shows in `doc list --unresolved` with
// its age, `doc withdraw` closes it, and it leaves the set. A draft is
// refused, since deleting is what a draft gets.
func TestDocWithdrawAndUnresolved(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)

	specFile := writeDocFile(t, docTestBody)
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "1", "--slug", "unexecuted", "--file", specFile); err != nil {
		t.Fatalf("doc add: %v", err)
	}
	if _, err := runLode(t, "doc", "accept", "unexecuted"); err != nil {
		t.Fatalf("doc accept: %v", err)
	}

	out, err := runLode(t, "doc", "list", "--project", "proj", "--unresolved")
	if err != nil {
		t.Fatalf("doc list --unresolved: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "PROJ-SPEC-1") || !strings.Contains(out, "AGE") || !strings.Contains(out, "0d") {
		t.Errorf("unresolved output = %q, want the spec with an AGE column", out)
	}

	// Nothing here is a month old, so the day bound empties the answer.
	out, err = runLode(t, "doc", "list", "--project", "proj", "--unresolved", "--older-than", "30d")
	if err != nil {
		t.Fatalf("doc list --unresolved --older-than 30d: %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "PROJ-SPEC-1") {
		t.Errorf("output = %q, want a spec updated today excluded by --older-than 30d", out)
	}

	if out, err := runLode(t, "doc", "withdraw", "unexecuted",
		"--justification", "the approach was abandoned"); err != nil {
		t.Fatalf("doc withdraw: %v\noutput: %s", err, out)
	} else if !strings.Contains(out, "withdrew PROJ-SPEC-1: ") {
		t.Errorf("withdraw output = %q, want it to confirm the withdrawal", out)
	}

	out, err = runLode(t, "doc", "list", "--project", "proj", "--unresolved")
	if err != nil {
		t.Fatalf("doc list --unresolved after withdrawal: %v\noutput: %s", err, out)
	}
	if strings.Contains(out, "PROJ-SPEC-1") {
		t.Errorf("output = %q, want the withdrawn spec out of the unresolved set", out)
	}

	// A draft is deleted, not withdrawn, and the server says so.
	if _, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--number", "2", "--slug", "still-draft", "--file", specFile); err != nil {
		t.Fatalf("doc add draft: %v", err)
	}
	if out, err := runLode(t, "doc", "withdraw", "still-draft", "--justification", "no"); err == nil {
		t.Errorf("withdraw a draft succeeded, output = %q; want a refusal", out)
	} else if !strings.Contains(err.Error(), "accepted or stale") {
		t.Errorf("err = %v, want it to name the withdrawable statuses", err)
	}
}

// TestParseDayDuration: --older-than takes days with or without the suffix,
// nothing means no bound, and anything else is named rather than read as 0.
func TestParseDayDuration(t *testing.T) {
	for in, want := range map[string]int{"": 0, "30d": 30, "30": 30, " 7d ": 7, "0d": 0} {
		got, err := parseDayDuration(in)
		if err != nil || got != want {
			t.Errorf("parseDayDuration(%q) = %d, %v; want %d, nil", in, got, err, want)
		}
	}
	for _, in := range []string{"a month", "30 days", "-5d", "30h", "d"} {
		if got, err := parseDayDuration(in); err == nil {
			t.Errorf("parseDayDuration(%q) = %d, nil; want an error", in, got)
		}
	}
}

// TestDocResolve covers `lode doc resolve` (WL-903): a plan's covers entry
// naming a spec with no rules is reported unresolved; once an edit mints the
// spec's rules, that write has already resolved it and the command finds
// nothing left.
func TestDocResolve(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	if out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec",
		"--slug", "my-spec", "--file", writeDocFile(t, docOwnerSpec)); err != nil {
		t.Fatalf("doc add spec: %v\n%s", err, out)
	}
	if out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "plan",
		"--slug", "part-one", "--file", writeDocFile(t, docPlanCoveringSec1)); err != nil {
		t.Fatalf("doc add plan: %v\n%s", err, out)
	}

	out, err := runLode(t, "doc", "resolve")
	if err != nil {
		t.Fatalf("doc resolve: %v\n%s", err, out)
	}
	for _, want := range []string{"0 covers entr(ies) resolved, 1 still cover no requirement",
		"my-spec#sec-1", "unresolved: names no rule"} {
		if !strings.Contains(out, want) {
			t.Errorf("doc resolve output missing %q:\n%s", want, out)
		}
	}

	if out, err := runLode(t, "doc", "edit", "my-spec", "--file", writeDocFile(t, strings.SplitN(docSpecTwoSections, "---\n", 3)[2])); err != nil {
		t.Fatalf("doc edit: %v\n%s", err, out)
	}
	out, err = runLode(t, "doc", "resolve", "--json")
	if err != nil {
		t.Fatalf("doc resolve --json: %v\n%s", err, out)
	}
	var got model.CoversResolveResponse
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if len(got.Resolved)+len(got.Unresolved) != 0 {
		t.Errorf("after the edit minted rules: %+v, want nothing left to resolve", got)
	}
}

// TestDocShowEditable: --editable names each rule in its heading, plain show
// does not, and feeding the editable form back to doc edit changes nothing
// (WL-REQ-1299).
func TestDocShowEditable(t *testing.T) {
	_, c := lifecycleTestServer(t)
	setupProject(t, c)
	out, err := runLode(t, "doc", "add", "--project", "proj", "--kind", "spec", "--number", "1",
		"--slug", "ed", "--file", writeDocFile(t, "# Ed\n\n## 1. One {#sec-1}\n\nA.\n"), "--json")
	if err != nil {
		t.Fatalf("doc add: %v\noutput: %s", err, out)
	}
	d := docJSON(t, out)
	id := strconv.FormatInt(d.ID, 10)

	editable, err := runLode(t, "doc", "show", id, "--editable")
	if err != nil {
		t.Fatalf("doc show --editable: %v\noutput: %s", err, editable)
	}
	if !strings.Contains(editable, "## 1. One {#sec-1 rule=PROJ-REQ-") {
		t.Fatalf("--editable lacks the rule ref:\n%s", editable)
	}
	if out, _ = runLode(t, "doc", "show", id); strings.Contains(out, "rule=") {
		t.Errorf("plain show carries rule=:\n%s", out)
	}
	out, err = runLode(t, "doc", "edit", id, "--file", writeDocFile(t, editable), "--json")
	if err != nil {
		t.Fatalf("doc edit: %v\noutput: %s", err, out)
	}
	if got := docJSON(t, out); got.Version != d.Version || strings.Contains(string(got.Body), "rule=") {
		t.Errorf("round trip: version %d (was %d), body\n%s", got.Version, d.Version, got.Body)
	}
}
