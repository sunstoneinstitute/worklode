package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// --- docs ---------------------------------------------------------------

// CreateDoc calls POST /api/v1/docs. in.Body may open with a header: the
// server turns it into the document's metadata and edges and stores the body
// without it (WL-REQ-168).
func (c *Client) CreateDoc(ctx context.Context, in model.CreateDocInput) (model.Doc, []byte, error) {
	return doJSON[model.Doc](ctx, c, http.MethodPost, "/api/v1/docs", in, "doc")
}

// ListDocs calls GET /api/v1/docs.
func (c *Client) ListDocs(ctx context.Context, p model.DocListParams) (model.DocListResponse, []byte, error) {
	return doJSON[model.DocListResponse](ctx, c, http.MethodGet, withParams("/api/v1/docs", p), nil, "doc list")
}

// LintDocs calls GET /api/v1/docs/lint?project=: the corpus-wide report of
// dangling frontmatter references (WL-REQ-180). project narrows the answer;
// "" answers over every project the caller may read.
func (c *Client) LintDocs(ctx context.Context, project string) ([]model.DocLintFinding, []byte, error) {
	p := model.DocLintParams{Project: project}
	return doJSON[[]model.DocLintFinding](ctx, c, http.MethodGet, withParams("/api/v1/docs/lint", p), nil, "doc lint")
}

// ResolveExternalCovers calls POST /api/v1/docs/covers/resolve: re-resolve
// every plan's to_external covers entries to rules (WL-903).
func (c *Client) ResolveExternalCovers(ctx context.Context) (model.CoversResolveResponse, []byte, error) {
	return doJSON[model.CoversResolveResponse](ctx, c, http.MethodPost, "/api/v1/docs/covers/resolve", nil, "doc resolve")
}

// ListCorpusSections calls GET /api/v1/docs/sections: every section of every
// spec and ADR in scope, in document order (WL-REQ-189). project narrows to one
// project, "" to all of them; number narrows to one section number ("8.2")
// or anchor ("sec-8.2") across the corpus, "" to every section.
func (c *Client) ListCorpusSections(ctx context.Context, project, number string) ([]model.DocSectionRow, []byte, error) {
	p := model.DocSectionsParams{Project: project, Number: number}
	return doJSON[[]model.DocSectionRow](ctx, c, http.MethodGet, withParams("/api/v1/docs/sections", p), nil, "doc sections")
}

// ResolveDoc calls GET /api/v1/docs/resolve?ref=, returning the document a
// reference names — an id, a ref or an exact slug (WL-REQ-168). The server owns the
// grammar and its ambiguity rule, so a ref costs one indexed lookup rather
// than a listing of the whole corpus, and a grammar extension needs no client
// upgrade. A *ClientError with Status 404 means no document holds that ref;
// 422 means a slug that names more than one. The response carries no body
// text — fetch the document with GetDoc when the text is wanted.
func (c *Client) ResolveDoc(ctx context.Context, ref string) (model.Doc, error) {
	p := model.DocResolveParams{Ref: ref}
	d, _, err := doJSON[model.Doc](ctx, c, http.MethodGet, withParams("/api/v1/docs/resolve", p), nil, "doc")
	return d, err
}

// GetDoc calls GET /api/v1/docs/{id}: the document plus its sections, its
// edges in both directions, and its open candidate revision if it has one.
func (c *Client) GetDoc(ctx context.Context, id int64) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodGet, docPath(id, ""), nil, "doc")
}

// GetDocBlocks is GetDoc with ?as=blocks: the detail also carries the body as
// editor blocks and its SHA-256 (WL-REQ-1867).
func (c *Client) GetDocBlocks(ctx context.Context, id int64) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodGet, withParams(docPath(id, ""), model.BodyParams{As: "blocks"}), nil, "doc")
}

// ListDocVersions calls GET /api/v1/docs/{id}/versions: every version of a
// document, newest first (WL-REQ-164).
func (c *Client) ListDocVersions(ctx context.Context, id int64) ([]model.DocVersionSummary, []byte, error) {
	return doJSON[[]model.DocVersionSummary](ctx, c, http.MethodGet, docPath(id, "/versions"), nil, "doc versions")
}

// GetDocVersion calls GET /api/v1/docs/{id}/versions/{n}: one version of a
// document, current or superseded, with its full body.
func (c *Client) GetDocVersion(ctx context.Context, id int64, version int) (model.DocVersion, []byte, error) {
	return doJSON[model.DocVersion](ctx, c, http.MethodGet, docPath(id, "/versions/"+strconv.Itoa(version)), nil, "doc version")
}

// DocSectionReferrers calls GET /api/v1/docs/{id}/referrers?anchor=: the
// open work pointing at one section of a document (WL-REQ-171). The anchor is
// required by the server — a referrer is a section-level fact.
func (c *Client) DocSectionReferrers(ctx context.Context, id int64, anchor string) (model.DocReferrersResponse, []byte, error) {
	p := model.DocReferrersParams{Anchor: anchor}
	return doJSON[model.DocReferrersResponse](ctx, c, http.MethodGet,
		withParams(docPath(id, "/referrers"), p), nil, "doc referrers")
}

// UpdateDocBody calls PUT /api/v1/docs/{id}/body: an in-place edit, which the
// server allows on a draft and on a plan at any status. An accepted spec or
// ADR is revised instead (see ReviseDoc).
//
// in.IfVersion carries the optional compare-and-swap: non-zero, the server
// refuses the write with 409 when the stored version has moved past it.
func (c *Client) UpdateDocBody(ctx context.Context, id int64, in model.UpdateDocBodyInput) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPut, docPath(id, "/body"), in)
}

// PatchDoc calls POST /api/v1/docs/{id}/patch: WL-REQ-171's in-place amendment
// of an accepted spec or ADR. The rules that refuse one are the
// server's, and this client re-checks none of them — a second copy of the
// gate here would be a copy that can drift — so a refusal arrives as the
// message the server wrote.
func (c *Client) PatchDoc(ctx context.Context, id int64, in model.PatchDocInput) (model.DocPatchResponse, []byte, error) {
	return doJSON[model.DocPatchResponse](ctx, c, http.MethodPost, docPath(id, "/patch"), in, "doc patch")
}

// ReplaceDocEdges calls PUT /api/v1/docs/{id}/edges: rewrite the document's
// whole live edge set, resolved against the documents that exist now. It is
// the corpus importer's write and needs the admin-only doc.import permission;
// the response is the same detail GET serves.
func (c *Client) ReplaceDocEdges(ctx context.Context, id int64, edges []model.DocEdgeInput) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodPut, docPath(id, "/edges"),
		model.ReplaceDocEdgesInput{Edges: edges}, "doc")
}

// LinkDocEdge calls POST /api/v1/docs/{id}/edges and UnlinkDocEdge DELETE:
// add or remove one edge (WL-REQ-164). The server decides where it lands:
// a plan's next version, a draft's live set, or an accepted document's
// candidate revision. A blockedBy or requires edge is removed from a document
// in any state (WL-REQ-1907).
func (c *Client) LinkDocEdge(ctx context.Context, id int64, in model.DocEdgeInput) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodPost, docPath(id, "/edges"), in, "doc")
}

func (c *Client) UnlinkDocEdge(ctx context.Context, id int64, in model.DocEdgeInput) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodDelete, docPath(id, "/edges"), in, "doc")
}

// SetDocColumns calls PATCH /api/v1/docs/{id}: set the title and issued date
// a body no longer states (WL-REQ-168).
func (c *Client) SetDocColumns(ctx context.Context, id int64, in model.DocColumnsInput) (model.DocDetail, []byte, error) {
	return doJSON[model.DocDetail](ctx, c, http.MethodPatch, docPath(id, ""), in, "doc")
}

// SubmitDoc calls POST /api/v1/docs/{id}/submit: the document enters review.
// Submission is an event, not a status (WL-REQ-170), so nothing about the
// document changes and the response is the document as it stands. Submitting
// the same version twice records one event and still answers 200.
func (c *Client) SubmitDoc(ctx context.Context, id int64) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/submit"), nil)
}

// AcceptDoc calls POST /api/v1/docs/{id}/accept. Only the document's owner
// may accept it (WL-REQ-170); anyone else gets 403. The response also carries the
// tasks a plan's acceptance minted (WL-REQ-174); Tasks is empty for a spec or
// ADR.
func (c *Client) AcceptDoc(ctx context.Context, id int64) (model.AcceptDocResponse, []byte, error) {
	return doJSON[model.AcceptDocResponse](ctx, c, http.MethodPost, docPath(id, "/accept"), nil, "doc accept")
}

// WithdrawDoc calls POST /api/v1/docs/{id}/withdraw: WL-REQ-170's close verb,
// taking an accepted or stale document out of the corpus with a justification.
// Which statuses may be withdrawn is the server's rule; a draft or a
// superseded document comes back as its 422.
func (c *Client) WithdrawDoc(ctx context.Context, id int64, justification string) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/withdraw"),
		model.WithdrawDocInput{Justification: justification})
}

// ReviseDoc calls POST /api/v1/docs/{id}/revise, opening the one candidate
// revision an accepted spec or ADR may carry, and returns it.
func (c *Client) ReviseDoc(ctx context.Context, id int64) (model.DocRevision, []byte, error) {
	return c.docRevisionWrite(ctx, http.MethodPost, docPath(id, "/revise"), nil)
}

// UpdateDocRevision calls PUT /api/v1/docs/{id}/revision, replacing the open
// candidate's body.
func (c *Client) UpdateDocRevision(ctx context.Context, id int64, body string) (model.DocRevision, []byte, error) {
	return c.docRevisionWrite(ctx, http.MethodPut, docPath(id, "/revision"),
		model.UpdateDocBodyInput{Body: model.Markdown(body)})
}

// DiscardDocRevision calls DELETE /api/v1/docs/{id}/revision, withdrawing the
// open candidate without landing it and freeing the document's one candidate
// slot. Either the document's owner or the revision's author may (WL-REQ-1661);
// anyone else gets 403. The document itself is unchanged, and is what
// the response carries.
func (c *Client) DiscardDocRevision(ctx context.Context, id int64) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodDelete, docPath(id, "/revision"), nil)
}

// AcceptDocRevision calls POST /api/v1/docs/{id}/revision/accept, landing the
// open candidate as the document's next version. A candidate that breaks the
// WL-REQ-167 anchor rules is refused with the violations named.
func (c *Client) AcceptDocRevision(ctx context.Context, id int64) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/revision/accept"), nil)
}

// AddDocNote calls POST /api/v1/docs/{id}/notes: one anchored, non-blocking
// note against a section the document has (WL-REQ-171). The server refuses an
// anchor the document does not carry and an empty body.
func (c *Client) AddDocNote(ctx context.Context, id int64, in model.AddDocNoteInput) (model.DocNote, []byte, error) {
	return doJSON[model.DocNote](ctx, c, http.MethodPost, docPath(id, "/notes"), in, "doc note")
}

// ListDocNotes calls GET /api/v1/docs/{id}/notes. GetDoc already carries the
// same rows on its detail; this is for a caller that wants only them.
func (c *Client) ListDocNotes(ctx context.Context, id int64) ([]model.DocNote, []byte, error) {
	return doJSON[[]model.DocNote](ctx, c, http.MethodGet, docPath(id, "/notes"), nil, "doc notes")
}

// DeleteDoc calls DELETE /api/v1/docs/{id}: tombstone the document (WL-REQ-117).
// Like DeleteTask, the body goes out even with an empty justification; the
// server owns the instance-environment rule (WL-REQ-117).
func (c *Client) DeleteDoc(ctx context.Context, id int64, justification string) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodDelete, docPath(id, ""),
		model.DeleteInput{Justification: justification})
}

// UndeleteDoc calls POST /api/v1/docs/{id}/undelete: clear the tombstone. No
// justification on either instance environment (WL-REQ-117).
func (c *Client) UndeleteDoc(ctx context.Context, id int64) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/undelete"), nil)
}

// TransferDocOwner calls POST /api/v1/docs/{id}/owner: hands the document to
// another actor (WL-REQ-170). The current owner or an admin may call it;
// transferring to the actor that already owns the document is a legal no-op
// that still answers 200 — what makes TransferDocs' retry-after-failure safe.
func (c *Client) TransferDocOwner(ctx context.Context, id int64, owner string) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/owner"), model.TransferDocOwnerInput{Owner: owner})
}

// SetDocReviewers calls POST /api/v1/docs/{id}/reviewers: adds and removes
// reviewers, or replaces the set. Only the document's owner or an admin may
// call it, the same authority TransferDocOwner checks.
func (c *Client) SetDocReviewers(ctx context.Context, id int64, in model.SetDocReviewersInput) (model.Doc, []byte, error) {
	return c.docWrite(ctx, http.MethodPost, docPath(id, "/reviewers"), in)
}

// DocTransferOutcome is one document's result from TransferDocs: the document
// (body cleared — the loop can cover hundreds of documents and none of them
// need it) and the error transferring it hit, "" on success including the
// already-owns-it no-op. No json tags: this crosses no HTTP boundary (ADR
// WL-RULE-1349), so it carries no wire contract of its own — `lode doc transfer
// --json`'s contract is internal/cmd's docTransferResult, built from this.
type DocTransferOutcome struct {
	Doc model.Doc
	Err string
}

// TransferDocs is `lode doc transfer`'s loop: one TransferDocOwner call per
// document, continuing past a failure so one bad document does not stop the
// rest. There is no bulk transfer endpoint — TransferDocOwner's no-op-on-
// same-owner rule is what makes looping safe to simply run again after a
// partial failure, rather than needing one.
//
// On success the outcome carries the endpoint's response, not the pre-
// transfer document docs[i] still holds — otherwise a successful --json
// transfer would report the actor the document used to belong to. On
// failure there is no updated document, so the input one is reported as-is.
func (c *Client) TransferDocs(ctx context.Context, docs []model.Doc, owner string) []DocTransferOutcome {
	out := make([]DocTransferOutcome, len(docs))
	for i, d := range docs {
		d.Body = ""
		if updated, _, err := c.TransferDocOwner(ctx, d.ID, owner); err != nil {
			out[i] = DocTransferOutcome{Doc: d, Err: err.Error()}
		} else {
			updated.Body = ""
			out[i] = DocTransferOutcome{Doc: updated}
		}
	}
	return out
}

// docPath builds a document endpoint path.
func docPath(id int64, suffix string) string {
	return "/api/v1/docs/" + strconv.FormatInt(id, 10) + suffix
}

// docWrite is the shared decode for the document endpoints answering with the
// document itself.
func (c *Client) docWrite(ctx context.Context, method, path string, body any) (model.Doc, []byte, error) {
	return doJSON[model.Doc](ctx, c, method, path, body, "doc")
}

// docRevisionWrite is the same for the two endpoints answering with the open
// candidate revision.
func (c *Client) docRevisionWrite(ctx context.Context, method, path string, body any) (model.DocRevision, []byte, error) {
	return doJSON[model.DocRevision](ctx, c, method, path, body, "doc revision")
}

// DocTable prints one row per document: ref, status, title.
//
// Three columns, because the title is what a reader scans for and every other
// candidate spends width that the title is worth more than. REF carries the
// kind and the number, so neither gets a column. The slug is the file name a
// document is saved under, useful when writing the corpus to disk and noise in
// a listing. The integer id and the version stay in --json, where the id is the
// API's handle.
func DocTable(w io.Writer, docs []model.Doc) {
	tbl := newTable(
		column{header: "REF"},
		column{header: "STATUS"},
		titleColumn("TITLE"),
	)
	for _, d := range docs {
		tbl.add(DocRef(d), d.Status, string(d.Title))
	}
	tbl.flush(w)
}

// DocUnresolvedTable prints `lode doc list --unresolved`: DocTable's three
// columns plus how long the document has sat untouched, which is the fact the
// view is for — an accepted document nothing has executed (WL-REQ-170) is only
// interesting once it is old. AGE is docs.updated_at against now, so the row
// order (oldest first, the server's) reads down the column.
func DocUnresolvedTable(w io.Writer, docs []model.Doc) {
	tbl := newTable(
		column{header: "REF"},
		column{header: "STATUS"},
		titleColumn("TITLE"),
		column{header: "AGE"},
	)
	for _, d := range docs {
		tbl.add(DocRef(d), d.Status, string(d.Title), Age(d.UpdatedAt))
	}
	tbl.flush(w)
}

// DocTransferTable prints `lode doc transfer`'s per-document result: one row
// per document and whether it moved. A failed transfer's error is the whole
// point of the row — it is what tells a re-run what still needs doing.
func DocTransferTable(w io.Writer, outcomes []DocTransferOutcome) {
	tbl := newTable(
		column{header: "REF"},
		titleColumn("TITLE"),
		column{header: "RESULT"},
	)
	for _, o := range outcomes {
		result := "moved"
		if o.Err != "" {
			result = "FAILED: " + o.Err
		}
		tbl.add(DocRef(o.Doc), string(o.Doc.Title), result)
	}
	tbl.flush(w)
}

// DocPlanningTable prints the `lode doc list --needs-planning` view: one row
// per accepted spec, with the gap ratio and each unplanned anchor annotated
// with its WL-REQ-187 outcome — "sec-2.4(plan-draft) sec-4(unplanned)",
// or "sec-6(deferred:OWNER)" when a defers entry names who it is owed to. gaps is keyed by
// document id, so a document without one renders as no gap rather than
// misaligning the table.
func DocPlanningTable(w io.Writer, docs []model.Doc, gaps []model.DocPlanningGap) {
	byDoc := make(map[int64]model.DocPlanningGap, len(gaps))
	for _, g := range gaps {
		byDoc[g.Doc] = g
	}
	docGapTable(w, "GAPS", "ANCHORS", docs, func(d model.Doc) (int, []string) {
		g := byDoc[d.ID]
		anchors := make([]string, len(g.Gaps))
		for i, s := range g.Gaps {
			if s.Coverage == "deferred" && s.Owner != "" {
				anchors[i] = fmt.Sprintf("%s(deferred:%s)", s.Anchor, s.Owner)
			} else {
				anchors[i] = fmt.Sprintf("%s(%s)", s.Anchor, s.Coverage)
			}
		}
		return g.Sections, anchors
	})
}

// BareRulesTable prints the `lode doc list --bare-superseded` view: one row
// per withdrawn rule no rule supersedes (WL-REQ-167), with the section
// arranging it. A rule no document arranges shows "-" there.
func BareRulesTable(w io.Writer, rules []model.BareRule) {
	tbl := newTable(
		column{header: "RULE"},
		column{header: "SECTION"},
		titleColumn("HEADING"),
	)
	for _, r := range rules {
		section := "-"
		if r.Doc != "" {
			section = r.Doc + "#" + r.Anchor
		}
		tbl.add(r.Rule, section, r.Heading)
	}
	tbl.flush(w)
}

// docGapTable is the shape both gap views share: the document's identity, the
// undischarged-over-total ratio, and the anchors behind it. gapsOf returns the
// document's section total and its outstanding anchors; a document with no gap
// row renders as no gap rather than misaligning the table.
func docGapTable(w io.Writer, ratioHeader, anchorHeader string, docs []model.Doc,
	gapsOf func(model.Doc) (sections int, anchors []string)) {
	tbl := newTable(
		column{header: "REF"},
		titleColumn("TITLE"),
		column{header: ratioHeader},
		column{header: anchorHeader},
	)
	for _, d := range docs {
		sections, anchors := gapsOf(d)
		tbl.add(DocRef(d), string(d.Title),
			fmt.Sprintf("%d/%d", len(anchors), sections),
			strings.Join(anchors, " "))
	}
	tbl.flush(w)
}

// DocLintTable prints `lode doc lint`'s corpus-wide dangling-reference
// report: one row per finding — the source document by ref, the section it
// was declared from, the edge type, and what's wrong: the verbatim
// unresolved reference, or the anchor missing from its resolved target.
func DocLintTable(w io.Writer, findings []model.DocLintFinding) {
	tbl := newTable(
		column{header: "DOC"},
		column{header: "KIND"},
		column{header: "FROM"},
		column{header: "TYPE"},
		column{header: "DETAIL"},
	)
	for _, f := range findings {
		detail := f.Ref
		if f.Kind == "missing-anchor" {
			detail = fmt.Sprintf("%s#%s: no such section", cmp.Or(f.ToRef, f.ToSlug), f.ToAnchor)
		}
		tbl.add(cmp.Or(f.DocRef, f.Slug), f.Kind, dash(f.FromAnchor), f.Type, detail)
	}
	tbl.flush(w)
}

// CoversResolveTable prints `lode doc resolve`: a count line, then one row
// per re-resolved covers entry with the rules it now covers, or why it still
// covers none.
func CoversResolveTable(w io.Writer, resp model.CoversResolveResponse) {
	fmt.Fprintf(w, "%d covers entr(ies) resolved, %d still cover no requirement\n",
		len(resp.Resolved), len(resp.Unresolved))
	if len(resp.Resolved)+len(resp.Unresolved) == 0 {
		return
	}
	tbl := newTable(column{header: "PLAN"}, column{header: "REF"}, column{header: "RESULT"})
	for _, e := range resp.Resolved {
		tbl.add(e.Plan, e.Ref, strings.Join(e.Rules, ", "))
	}
	for _, e := range resp.Unresolved {
		tbl.add(e.Plan, e.Ref, "unresolved: "+e.Reason)
	}
	tbl.flush(w)
}

// DocReferrersTable prints one row per referrer of a section — the
// `lode doc referrers` view. KIND says which surface to go look at (a
// document to re-read, a rule that reads the section's rule, a task whose
// worker is mid-flight), REF is the id to
// cite it by, and REL is the relation that does the pointing.
func DocReferrersTable(w io.Writer, refs []model.DocReferrer) {
	tbl := newTable(
		column{header: "KIND"},
		column{header: "REF"},
		column{header: "REL"},
		titleColumn("TITLE"),
	)
	for _, r := range refs {
		tbl.add(r.Kind, r.Ref, r.Rel, r.Title)
	}
	tbl.flush(w)
}

// DocSectionsTable prints one row per section — the `lode doc sections`
// view. SECTION is the citable `<ref>#<anchor>` a reader pastes into
// `lode show` or `lode doc referrers`, so the two columns are what the view
// is for: which section, and what it is about. A row whose document has no
// project key degrades to its slug, the only id left that names it.
func DocSectionsTable(w io.Writer, rows []model.DocSectionRow) {
	tbl := newTable(
		column{header: "SECTION"},
		titleColumn("HEADING"),
	)
	for _, r := range rows {
		ref := r.Ref
		if ref == "" {
			ref = r.Slug
		}
		tbl.add(ref+"#"+r.Anchor, r.Heading)
	}
	tbl.flush(w)
}

// DocVersionsTable prints one row per version of a document, newest first:
// the `lode doc versions` view. SNAPSHOT AT is docs.updated_at for the
// current row, not the version's true creation time (WL-346).
func DocVersionsTable(w io.Writer, versions []model.DocVersionSummary) {
	tbl := newTable(
		column{header: "VERSION"},
		titleColumn("TITLE"),
		column{header: "ISSUED"},
		column{header: "SNAPSHOT AT"},
		column{header: "CHANGE"},
		column{header: "ACCEPTED"},
	)
	for _, v := range versions {
		// Nothing recorded which versions from before WL-REQ-1909 were accepted,
		// so the others are not said to be unaccepted.
		accepted := ""
		if v.Accepted {
			accepted = "yes"
		}
		tbl.add(strconv.Itoa(v.Version), v.Title, dash(v.Issued), LocalTime(v.CreatedAt), dash(v.Change), dash(accepted))
	}
	tbl.flush(w)
}

// DocVersionRender prints one version of a document: its identity and body —
// the `lode doc show --version` view. current is the document's live version;
// when it differs from v.Version, a line says the rendered version is not it.
func DocVersionRender(w io.Writer, v model.DocVersion, current int) {
	fmt.Fprintf(w, "%d  %s\n", v.Doc, v.Title)
	fmt.Fprintf(w, "  version:  %d\n", v.Version)
	if v.Issued != "" {
		fmt.Fprintf(w, "  issued:   %s\n", v.Issued)
	}
	fmt.Fprintf(w, "  snapshot: %s\n", LocalTime(v.CreatedAt))
	if v.Version != current {
		fmt.Fprintf(w, "  (not the current version; current is %d)\n", current)
	}
	if v.Body != "" {
		fmt.Fprintln(w)
		Markdown(w, v.Body)
	}
	if len(v.Edges) > 0 {
		fmt.Fprintln(w, "\nedges:")
		for _, e := range v.Edges {
			fmt.Fprintf(w, "  %s %s\n", e.Type, docEdgeTarget(e))
		}
	}
	if len(v.Rules) > 0 {
		fmt.Fprintln(w, "\nrules:")
		for _, r := range v.Rules {
			fmt.Fprintf(w, "  #%s  %s v%d\n", r.Anchor, r.Rule, r.RuleVersion)
		}
	}
}

// docStaleSuffix is what a reference to a stale document carries wherever one
// is named: " (stale)", and "" for every other status. WL-REQ-170 calls this a
// rendering rule rather than a workflow — nothing is refused because a
// referenced document went stale, the reader is just told. One function so
// the edge lines and the section list cannot spell the flag differently.
func docStaleSuffix(status string) string {
	if status == "stale" {
		return " (stale)"
	}
	return ""
}

// docStatusBanner is the line `lode doc show` leads with for a document that
// is not current (WL-REQ-170), and "" for an accepted one. It says what the
// status costs the reader: a draft is not yet binding, stale text is owed a
// re-plan, a superseded version has a newer one, and a withdrawn document is
// not going to be executed at all.
func docStatusBanner(d model.Doc) string {
	switch d.Status {
	case "draft":
		return "DRAFT — not accepted yet (WL-REQ-170)"
	case "superseded":
		return fmt.Sprintf("SUPERSEDED since %s — a newer version replaces this one (WL-REQ-170)", LocalTime(d.UpdatedAt))
	case "stale":
		return fmt.Sprintf("STALE since %s — re-planning owed (WL-REQ-170)", LocalTime(d.UpdatedAt))
	case "withdrawn":
		return fmt.Sprintf("WITHDRAWN since %s — closed without execution (WL-REQ-170)", LocalTime(d.UpdatedAt))
	case "executed":
		return fmt.Sprintf("EXECUTED since %s — every minted task has closed (WL-REQ-1664)", LocalTime(d.UpdatedAt))
	}
	return ""
}

// docStaleCoverage maps each section anchor of a spec to the stale plans
// covering it — WL-REQ-170's stale-plan-covered section flag. It reads the
// inbound `isCoveredBy` edges the detail already carries, whose near anchor is
// the covered section and whose far end is the plan, so no second notion of
// "which plan covers this section" is invented here.
func docStaleCoverage(edgesIn []model.DocEdge) map[string][]string {
	var out map[string][]string
	for _, e := range edgesIn {
		if e.Type != "isCoveredBy" || e.FromAnchor == "" || docStaleSuffix(e.ToStatus) == "" {
			continue
		}
		if out == nil {
			out = map[string][]string{}
		}
		out[e.FromAnchor] = append(out[e.FromAnchor],
			"covered by "+docEdgeTarget(e))
	}
	return out
}

// DocDetailRender prints one document: its metadata, body, sections, and
// edges both ways — the `lode doc show` view.
//
// A stale or withdrawn document leads with a banner, and a spec's section
// list gains a COVERED BY column naming each stale plan that covers a section
// (WL-REQ-170). Both are rendering rules: nothing about reading the document
// changes, the reader is told what the text is worth.
// DocEditableRender writes d's body in the editable form (WL-REQ-1299):
// each heading arranging a rule names it, "{#sec-3 rule=WL-REQ-12}", so the
// text can be fed back to lode doc edit or lode doc revise --file.
func DocEditableRender(w io.Writer, d model.DocDetail) {
	refs := map[string]string{}
	for _, sec := range d.Sections {
		if sec.Rule != "" {
			refs[sec.Anchor] = sec.Rule
		}
	}
	fmt.Fprint(w, designdoc.Editable(string(d.Body), refs))
}

func DocDetailRender(w io.Writer, d model.DocDetail) {
	fmt.Fprintf(w, "%d  %s\n", d.ID, d.Title)
	if banner := docStatusBanner(d.Doc); banner != "" {
		fmt.Fprintf(w, "  %s\n", banner)
	}
	fmt.Fprintf(w, "  project:  %s\n", d.Project)
	fmt.Fprintf(w, "  kind:     %s\n", d.Kind)
	if d.Number != 0 {
		fmt.Fprintf(w, "  number:   %d\n", d.Number)
	}
	if ref := DocRef(d.Doc); ref != d.Kind {
		fmt.Fprintf(w, "  ref:      %s\n", ref)
	}
	fmt.Fprintf(w, "  slug:     %s\n", d.Slug)
	fmt.Fprintf(w, "  status:   %s\n", d.Status)
	fmt.Fprintf(w, "  version:  %d\n", d.Version)
	if d.Issued != "" {
		fmt.Fprintf(w, "  issued:   %s\n", d.Issued)
	}
	fmt.Fprintf(w, "  owner:    %s\n", dash(d.Owner))
	// Only when set: most documents predate the column or were authored
	// outside a worktree, and a row of dashes is not worth the line (WL-REQ-177).
	if d.GeneratedByTask != "" {
		fmt.Fprintf(w, "  written by task: %s\n", d.GeneratedByTask)
	}
	if d.Revision != nil {
		fmt.Fprintf(w, "  open revision: by %s at %s\n", d.Revision.CreatedBy, LocalTime(d.Revision.CreatedAt))
	}
	if len(d.Sections) > 0 {
		// The fourth column appears only when something fills it: a corpus
		// where every covering plan is current should not read the width of
		// an empty column as a missing value.
		stale := docStaleCoverage(d.EdgesIn)
		fmt.Fprintln(w, "\n  sections:")
		tw := newTabwriter(w)
		header := "    ANCHOR\tNUMBER\tHEADING"
		if len(stale) > 0 {
			header += "\tCOVERED BY"
		}
		fmt.Fprintln(tw, header)
		for _, s := range d.Sections {
			fmt.Fprintf(tw, "    %s\t%s\t%s", s.Anchor, s.Number, s.Heading)
			if len(stale) > 0 {
				fmt.Fprintf(tw, "\t%s", strings.Join(stale[s.Anchor], ", "))
			}
			fmt.Fprintln(tw)
		}
		tw.Flush()
	}
	if d.Body != "" {
		fmt.Fprintln(w)
		Markdown(w, InlineDocNotes(string(d.Body), d.Notes, d.Sections))
	}
	if len(d.Edges) > 0 || len(d.EdgesIn) > 0 {
		fmt.Fprintln(w, "\nedges:")
		for _, e := range d.Edges {
			fmt.Fprintf(w, "  %s %s %s\n", cmp.Or(DocRef(d.Doc), d.Slug), e.Type, docEdgeTarget(e))
		}
		for _, e := range d.EdgesIn {
			fmt.Fprintf(w, "  %s %s %s\n", docEdgeTarget(e), e.Type, cmp.Or(DocRef(d.Doc), d.Slug))
		}
	}
	InlineRefsRender(w, d.InlineRefs)
}

// DocNoteLine renders one note as the attributed one-liner it is meant to be
// read as: who left it, the task that raised it, when, and what it says. The
// body is collapsed onto one line — a note is a remark in the margin of a
// section, not a second document to read beside the first.
//
// The session id is deliberately not shown. It is an opaque agent-session
// identifier that no reader of a document acts on; it stays in --json, where
// the provenance is queried rather than read.
func DocNoteLine(n model.DocNote) string {
	who := n.CreatedBy
	if who == "" {
		who = "unknown"
	}
	if n.Task != "" {
		who += " (" + n.Task + ")"
	}
	return fmt.Sprintf("**note** — %s, %s: %s",
		who, LocalTime(n.CreatedAt), strings.Join(strings.Fields(string(n.Body)), " "))
}

// DocNoteRender prints the one-line confirmation `lode doc note` answers with:
// the anchor the note landed on and the note itself.
func DocNoteRender(w io.Writer, d model.Doc, n model.DocNote) {
	fmt.Fprintf(w, "noted on %s#%s: %s\n", DocRef(d), n.Anchor,
		strings.Join(strings.Fields(string(n.Body)), " "))
}

// docPatchedMarker is what a section amended in place since it was last
// approved renders as (WL-REQ-170): one blockquoted line above the section's
// notes, so the reader sees which paragraph has not passed the gate.
const docPatchedMarker = "> **patched** — approved text, amended in place since (WL-REQ-170)."

// InlineDocNotes returns body with each note folded in under the section it is
// anchored to, as a blockquoted one-liner (WL-REQ-171), and a patched marker
// above them on every section sections says carries one (WL-REQ-170), and
// a pending marker on every section whose rule has a newer draft (WL-REQ-1298). Notes and
// marks anchored outside body — the common case when body is one section's
// subtree — are left out rather than collected somewhere else: a note belongs
// where it was left.
//
// Body is returned untouched when there is nothing to fold or when it does not
// parse, so a render never degrades because of a note.
func InlineDocNotes(body string, notes []model.DocNote, sections []model.DocSection) string {
	if body == "" {
		return body
	}
	byAnchor := make(map[string][]model.DocNote, len(notes))
	for _, n := range notes {
		byAnchor[n.Anchor] = append(byAnchor[n.Anchor], n)
	}
	patched := make(map[string]bool)
	pending := make(map[string]string)
	for _, sec := range sections {
		if sec.Patched {
			patched[sec.Anchor] = true
		}
		if sec.Pending > 0 {
			pending[sec.Anchor] = designdoc.PendingMarker(sec.Rule, sec.Pending)
		}
	}
	if len(byAnchor) == 0 && len(patched) == 0 && len(pending) == 0 {
		return body
	}
	doc, err := designdoc.Parse([]byte(body))
	if err != nil {
		return body
	}
	var folded bool
	for _, sec := range doc.Sections {
		secNotes := byAnchor[sec.Anchor]
		if len(secNotes) == 0 && !patched[sec.Anchor] && pending[sec.Anchor] == "" {
			continue
		}
		var b strings.Builder
		b.WriteString(strings.TrimRight(sec.Body, "\n"))
		if patched[sec.Anchor] {
			b.WriteString("\n\n" + docPatchedMarker)
		}
		if m := pending[sec.Anchor]; m != "" {
			b.WriteString("\n\n" + m)
		}
		for _, n := range secNotes {
			b.WriteString("\n\n> " + DocNoteLine(n))
		}
		b.WriteString("\n\n")
		sec.Body = b.String()
		folded = true
	}
	if !folded {
		return body
	}
	return string(doc.Bytes())
}

// docEdgeTarget renders one edge's far end: a covers edge's rule, the
// document's ref (its slug when unnumbered, the id when neither resolved) and optional anchor, or the external
// reference an unresolved edge carries. A far end that has gone stale carries
// docStaleSuffix, so a `requires` line says its target is owed a re-plan
// (WL-REQ-170) without the reader following the reference to find out.
func docEdgeTarget(e model.DocEdge) string {
	if e.ToDoc == 0 {
		return cmp.Or(e.ToRule, e.ToExternal)
	}
	name := cmp.Or(e.ToRef(), e.ToSlug)
	if name == "" {
		name = strconv.FormatInt(e.ToDoc, 10)
	}
	if e.ToAnchor != "" {
		name += "#" + e.ToAnchor
	}
	name += docStaleSuffix(e.ToStatus)
	if e.ToRule != "" {
		// A covers edge names a rule; the section is where it is arranged.
		name = e.ToRule + " (" + name + ")"
	}
	return name
}

// DocPatchRender confirms one in-place amendment (WL-REQ-171): what it changed
// and how it was classified. A substantive one names the reviewers it just
// reopened the document for, since that is the consequence the caller has to
// know about; a non-substantive one says where its note went. reviewers is
// the document's durable reviewer set, empty when the caller has none to hand.
//
// Accepted plans covering a changed section that nobody has claimed work from
// are reported last. They block nothing: an intention against text that just
// moved is WL-REQ-171's stale-marking business.
func DocPatchRender(w io.Writer, d model.Doc, res model.DocPatchResult, reviewers []string) {
	sections := "no anchored section"
	if len(res.ChangedAnchors) > 0 {
		sections = strings.Join(res.ChangedAnchors, ", ")
	}
	fmt.Fprintf(w, "patched %s v%d: %s, changed %s\n",
		d.FormatRef(), res.NewVersion, res.Classification, sections)
	if res.Classification == "substantive" {
		if len(reviewers) > 0 {
			fmt.Fprintf(w, "awaiting review again from %s\n", strings.Join(reviewers, ", "))
		}
	} else {
		fmt.Fprintln(w, "recorded as a note on the document")
	}
	if len(res.UnexecutedCoveringPlans) > 0 {
		ids := make([]string, len(res.UnexecutedCoveringPlans))
		for i, id := range res.UnexecutedCoveringPlans {
			ids[i] = strconv.FormatInt(id, 10)
		}
		fmt.Fprintf(w, "covering plans nobody has claimed work from yet: %s\n", strings.Join(ids, ", "))
	}
}

// RuleFetcher reads rules over the API for designdoc's inliner.
func RuleFetcher(ctx context.Context, c *Client) designdoc.RuleSource {
	return designdoc.RuleSource{
		Rule: func(ref string) (*model.RuleDetail, error) {
			r, _, err := c.GetRuleDetail(ctx, ref)
			return &r, err
		},
		Version: func(ref string, version int) (*model.Rule, error) {
			r, _, err := c.GetRuleVersion(ctx, ref, version)
			return &r, err
		},
	}
}

// DocShowText is the markdown `lode show` and the MCP show tool print for a
// document. With inline it is the consolidated view (WL-84): every in-force
// amendment folded into the section it acts on. Notes are folded in before a
// section is cut, so a section and the whole document show the same note
// (WL-REQ-171). A non-empty section (an anchor, "sec-3") narrows to that
// section's whole subtree (WL-REQ-192).
func DocShowText(ctx context.Context, c *Client, d model.DocDetail, section string, inline bool) (string, error) {
	if inline {
		out, err := designdoc.NewInliner(RuleFetcher(ctx, c)).Consolidate(&d, section)
		if err != nil {
			return "", err
		}
		return InlineDocNotes(out, d.Notes, d.Sections), nil
	}
	data := InlineDocNotes(string(d.Body), d.Notes, d.Sections)
	if section == "" {
		return data, nil
	}
	parsed, err := designdoc.Parse([]byte(data))
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", cmp.Or(d.Ref, d.Slug), err)
	}
	text, ok := parsed.Subtree(section)
	if !ok {
		return "", fmt.Errorf("no section %s in %s", section, cmp.Or(d.Ref, d.Slug))
	}
	return text, nil
}

// NormalizeSection turns a --section value into a canonical anchor. It drops
// an optional leading '#' and expands the shortcut form — a bare section
// number like "3" or "4.1a" becomes "sec-3" / "sec-4.1a", so `--section 3` is
// an alias for `--section sec-3`. A value already in "sec-..." form, or empty,
// is returned unchanged.
func NormalizeSection(s string) string {
	s = strings.TrimPrefix(s, "#")
	if s == "" || strings.HasPrefix(s, "sec-") {
		return s
	}
	return "sec-" + s
}
