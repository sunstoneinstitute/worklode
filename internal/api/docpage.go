package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// docpage.go serves the web app's document page and version page (WL-REQ-1757)
// as one answer each.
//
// No dedicated metric: both are reads, counted by http_requests_total's
// {route, code}. A part that could not be read leaves its place empty and logs
// a warning, so one unreadable table never takes the whole page down.

// docPath is d's own page: its canonical address, or the one by id for a
// document with no number or a deleted one, whose number may be used again.
func docPath(d model.Doc) string {
	if d.Tombstone != nil {
		return model.DocPageURL(d.ID)
	}
	return model.DocCanonicalURL(d)
}

// getDocPage handles GET /api/v1/docs/page.
func (s *server) getDocPage(w http.ResponseWriter, r *http.Request) {
	var p model.DocPageParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	if p.Body != "" && p.Body != "source" {
		writeErr(w, http.StatusUnprocessableEntity, `body must be "source"`)
		return
	}
	if p.View != "" && !slices.Contains(model.DocViews, p.View) {
		writeErr(w, http.StatusUnprocessableEntity, "view must be one of "+strings.Join(model.DocViews, ", "))
		return
	}
	d, err := s.docByAddress(r.Context(), p)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// The text an accept puts into force is read before the one the page shows.
	// So when either changes in between, the accept is refused.
	var drafts []model.DocDraft
	var draftsText string
	if d.Kind == "spec" && d.Tombstone == nil {
		if drafts, draftsText, err = s.st.DocDrafts(r.Context(), d.ID); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	detail, err := s.docDetail(r, d.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	page, err := s.docPage(r, detail, p, drafts, draftsText)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// getDocVersionPage handles GET /api/v1/docs/page/version.
func (s *server) getDocVersionPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var p model.DocPageParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	if p.Version <= 0 || p.Version > math.MaxInt32 {
		writeErr(w, http.StatusBadRequest, "version must be a positive integer")
		return
	}
	d, err := s.docByAddress(ctx, p)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	v, err := s.st.GetDocVersion(ctx, d.ID, p.Version)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	keys, projects := s.linkKeys(ctx, d.Project)
	rules := map[string]model.DocTextRule{}
	for _, rule := range v.Rules {
		if rule.Rule != "" {
			rules[rule.Anchor] = model.DocTextRule{Ref: rule.Rule, Path: ruleRefPath(rule.Rule, projects)}
		}
	}
	// A reference to a rule goes to that rule's page, not to this version's
	// section: the section shows how the rule was then.
	text, err := s.docText(v.Body, docTextParts{keys: keys, title: v.Title, rules: rules})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	d = s.withProjectKey(ctx, d)
	d.Body = ""
	writeJSON(w, http.StatusOK, model.DocVersionPage{
		Doc: d, Path: docPath(d),
		Version: v.Version, Title: v.Title, Issued: v.Issued, CreatedAt: v.CreatedAt,
		Current: v.Version == d.Version, Text: text,
	})
}

// docByAddress is the document p names. An id names only a document with no
// address under its project: a deleted one, or one that never got a number.
func (s *server) docByAddress(ctx context.Context, p model.DocPageParams) (model.Doc, error) {
	if p.ID != 0 {
		d, err := s.st.GetDoc(ctx, p.ID)
		if err != nil {
			return model.Doc{}, err
		}
		if d.Number != 0 && d.Tombstone == nil {
			return model.Doc{}, fmt.Errorf("doc %d is at %s: %w", d.ID, model.DocCanonicalURL(*d), store.ErrNotFound)
		}
		return *d, nil
	}
	project, err := s.st.GetProject(ctx, p.Project)
	if err != nil {
		return model.Doc{}, err
	}
	return s.docInProject(ctx, project, p.Kind, p.Number)
}

// docInProject is the document at /projects/<project>/<kind>/<n>.
func (s *server) docInProject(ctx context.Context, p *store.Project, kind string, n int) (model.Doc, error) {
	ref := fmt.Sprintf("%s-%s-%d", p.Key, strings.ToUpper(kind), n)
	if !slices.Contains(docKinds, kind) || n <= 0 {
		return model.Doc{}, fmt.Errorf("doc %s: %w", ref, store.ErrNotFound)
	}
	d, err := s.resolveDocRefWeb(ctx, ref, "")
	if err != nil || d.Project != p.ID {
		return model.Doc{}, fmt.Errorf("doc %s: %w", ref, store.ErrNotFound)
	}
	return d, nil
}

// docPage is d as its page shows it to r's caller, in the view p asks for: the
// stored text alone when p.Body is "source", else with the amendments in force
// folded in. drafts and draftsText are a spec's DocDrafts.
func (s *server) docPage(r *http.Request, d *model.DocDetail, p model.DocPageParams, drafts []model.DocDraft, draftsText string) (*model.DocPage, error) {
	ctx := r.Context()
	keys, projects := s.linkKeys(ctx, d.Project)
	keys = keys.InPage(arrangedAnchors(d.Sections))
	page := &model.DocPage{
		Doc: d.Doc, Path: docPath(d.Doc),
		Contents:  d.Sections,
		Relations: model.DocRelations{Out: docRelations(d.Edges, keys), In: docRelations(d.EdgesIn, keys)},
	}
	if d.Number != 0 && d.Tombstone == nil && d.Kind != "spec" {
		page.EditPath = page.Path + "/edit"
	}
	if page.Compare = docCompare(d); page.Compare != nil {
		page.Compare.OnRequest = page.Compare.Candidate && s.candidateOnRequest
	}
	page.Drafts = docDrafts(d, drafts, projects, actorIDFrom(r))
	page.View = docView(p, page, actorIDFrom(r))
	body := string(d.Doc.Body)
	rules := docTextRules(d.Sections, projects)
	addDrafts(rules, page.Drafts, page.View == "drafts")
	if page.View == "drafts" {
		body = draftsText
		page.Contents = draftHeadings(d.Sections, page.Drafts)
	}
	var err error
	if page.Text, err = s.docPageText(ctx, d, body, rules, p.Body == "source", keys); err != nil {
		return nil, err
	}
	for _, n := range d.Notes {
		blocks, err := mdblocks.Parse([]byte(n.Body), mdblocks.Subject("task"))
		if err != nil {
			return nil, err
		}
		// Not a document's text: a note mints no anchors of its own.
		page.Notes = append(page.Notes, model.DocPageNote{DocNote: n, Blocks: s.mdcache.ReadingBlocks(keys, string(n.Body), blocks, false)})
	}
	if page.Versions, err = s.st.ListDocVersions(ctx, d.ID); err != nil {
		s.log.Warn("document page without its versions: unreadable", "doc", d.ID, "err", err)
	}
	page.Approvals = s.docApprovals(r, d.ID)
	for i := range page.Approvals {
		page.Approvals[i].TextSHA256 = store.TextSHA256(string(d.Doc.Body)) // the text beside them
	}
	page.Reviews = s.docReviews(ctx, d.Doc)
	if d.Kind != "spec" {
		draftsText = string(d.Doc.Body)
	}
	s.docActs(ctx, page, d, draftsText, actorIDFrom(r))
	return page, nil
}

// candidateOnRequest reads LODE_SPEC_OPEN_CANDIDATE: whether a spec's page shows
// an open candidate revision only when asked to. It opens on it unless set to
// never.
func candidateOnRequest(cfg Config) (bool, error) {
	switch cfg.SpecOpenCandidate {
	case "", "always":
		return false, nil
	case "never":
		return true, nil
	}
	return false, fmt.Errorf("LODE_SPEC_OPEN_CANDIDATE: want always or never, got %q", cfg.SpecOpenCandidate)
}

// docCompare is the comparison of d's unaccepted text, nil when its text is
// accepted or it is deleted: the open candidate, or a newest version nobody has
// accepted, against the last accepted one.
func docCompare(d *model.DocDetail) *model.DocCompare {
	switch {
	case d.Tombstone != nil:
		return nil
	case d.Revision != nil:
		return &model.DocCompare{From: d.Version, To: d.Version + 1, Candidate: true}
	case d.LastAcceptedVersion > 0 && d.LastAcceptedVersion < d.Version:
		return &model.DocCompare{From: d.LastAcceptedVersion, To: d.Version}
	}
	return nil
}

// docPageText is body, one of d's texts, for its page, with rules at their
// sections. A fold that fails (an amending rule
// that cannot be read) leaves the stored text, which is still worth reading,
// and says so.
func (s *server) docPageText(ctx context.Context, d *model.DocDetail, body string, rules map[string]model.DocTextRule, source bool, keys mdrender.ProjectKeys) (model.DocText, error) {
	parts := docTextParts{keys: keys, rules: rules}
	if source {
		// The text as it is stored, so nothing is added to it.
		for anchor, rule := range parts.rules {
			rule.Draft = 0
			parts.rules[anchor] = rule
		}
		return s.docText(body, parts)
	}
	parts.title = string(d.Title)
	var foldErr error
	if parts.folds, foldErr = s.docFolds(ctx, d); foldErr != nil {
		s.log.Warn("document page from its stored text: amendments unreadable", "doc", d.ID, "err", foldErr)
	}
	parts.tasks = s.planTasks(ctx, d)
	text, err := s.docText(body, parts)
	text.Folded, text.FoldFailed = foldErr == nil, foldErr != nil
	return text, err
}

// planTasks is the minted tasks of a plan by declaration title, nil when d is
// no plan or they cannot be read.
func (s *server) planTasks(ctx context.Context, d *model.DocDetail) map[string]string {
	if d.Kind != "plan" {
		return nil
	}
	ids, err := s.st.PlanTaskIDs(ctx, d.ID)
	if err != nil {
		s.log.Warn("plan page without its task ids: unreadable", "doc", d.ID, "err", err)
	}
	return ids
}

// docApprovals is the document's approvals that await a decision, from the
// queue the Reviews page shows, so the two agree about what is open.
func (s *server) docApprovals(r *http.Request, docID int64) []model.AwaitingApproval {
	rows, err := s.st.ListApprovals(r.Context(), model.ApprovalListParams{
		State: "awaiting", EntityKind: "doc", EntityID: store.DocEntityID(docID),
	})
	if err == nil {
		err = s.addQueueFacts(r, rows)
	}
	if err != nil {
		s.log.Warn("document page without its approvals: queue unreadable", "doc", docID, "err", err)
		return nil
	}
	return rows
}

// docReviews is how d's reviewers stand, and what others object to. An
// objection in another lane to an older version is over once d is accepted.
func (s *server) docReviews(ctx context.Context, d model.Doc) []model.DocReview {
	rows, err := s.st.ListApprovalsForEntityCtx(ctx, "doc", store.DocEntityID(d.ID))
	if err != nil {
		s.log.Warn("document page without its reviews: unreadable", "doc", d.ID, "err", err)
		return nil
	}
	newest := map[string]model.DocReview{}
	var others []model.DocReview
	for _, a := range rows { // newest first
		if _, seen := newest[a.Lane]; seen || a.ReviewKind == "impact" {
			continue
		}
		review := model.DocReview{
			State: a.State, Version: a.SubjectRevision, Older: a.SubjectRevision != strconv.Itoa(d.Version),
			Approval: a.ID, At: a.ResolvedAt,
		}
		if a.ResolvingActor != nil {
			review.By = *a.ResolvingActor
		}
		if a.DecisionNote != nil {
			review.Note = *a.DecisionNote
		}
		newest[a.Lane] = review
		if (a.State == "changes_requested" || a.State == "rejected") &&
			!slices.Contains(d.Reviewers, a.Lane) && (!review.Older || d.Status == "draft") {
			others = append(others, review)
		}
	}
	reviews := make([]model.DocReview, 0, len(d.Reviewers)+len(others))
	for _, reviewer := range d.Reviewers {
		review := newest[reviewer]
		review.Reviewer = reviewer
		reviews = append(reviews, review)
	}
	return append(reviews, others...)
}

// docActs sets what viewer may do to the document, "" being no one. text is the
// one that accepting it puts into force. The store decides again when an act is
// made.
func (s *server) docActs(ctx context.Context, page *model.DocPage, d *model.DocDetail, text, viewer string) {
	if d.Tombstone != nil {
		return
	}
	accept := docOwnerAct(d.Doc, s.actorName(ctx, d.Owner), viewer)
	if d.Status == "draft" {
		page.Accept = &model.DocAccept{DocAct: accept, SHA256: store.TextSHA256(text)}
		if page.Drafts != nil {
			for _, draft := range page.Drafts.Rules {
				page.Accept.Drafts = append(page.Accept.Drafts, draft.Rule)
			}
		}
	}
	if d.Revision != nil {
		drafts, text, err := s.st.RevisionDrafts(ctx, d.ID)
		if err != nil {
			s.log.Warn("document page without Accept on its revision: unreadable", "doc", d.ID, "err", err)
			accept = model.DocAct{Reason: "the change could not be read, so it cannot be accepted here"}
		}
		page.Candidate = &model.DocCandidate{
			CreatedBy: d.Revision.CreatedBy, CreatedAt: d.Revision.CreatedAt,
			Accept: model.DocAccept{DocAct: accept, SHA256: store.TextSHA256(text), Drafts: drafts},
		}
	}
	if d.Kind != "plan" {
		return
	}
	drafts, err := s.st.ListTasks(ctx, store.TaskFilter{Project: d.Project, PlanDoc: d.ID, States: []string{"draft"}, OmitBody: true})
	if err != nil {
		s.log.Warn("plan page without Publish: draft tasks unreadable", "doc", d.ID, "err", err)
	}
	if len(drafts) > 0 {
		page.Publish = &model.DocPublish{DocAct: model.DocAct{Allowed: viewer != ""}, SHA256: store.DraftTasksSHA256(drafts)}
		for _, t := range drafts {
			page.Publish.Tasks = append(page.Publish.Tasks, model.TaskLink{ID: t.ID, Title: string(t.Title), State: t.State})
		}
		if viewer == "" {
			page.Publish.Reason = "sign in to publish"
		}
	}
}

// docOwnerAct is whether viewer may accept d or its candidate, which only its
// owner may (WL-REQ-170). ownerName is what the reason calls the owner.
func docOwnerAct(d model.Doc, ownerName, viewer string) model.DocAct {
	reason := offerAccept(d.FormatRef(), d.Owner, ownerName, viewer).Reason
	return model.DocAct{Allowed: reason == "", Reason: reason}
}

// linkKeys is what a page of project's text is linked with, and every
// project's id by its key. Unreadable projects leave refs as text, not a
// failed page.
func (s *server) linkKeys(ctx context.Context, project string) (mdrender.ProjectKeys, map[string]string) {
	projects, err := s.st.ListProjects(ctx)
	if err != nil {
		s.log.Warn("rendering without reference links: project keys unreadable", "err", err)
		return mdrender.ProjectKeys{}, nil
	}
	ids := make(map[string]string, len(projects))
	keys := make([]string, 0, len(projects))
	home := ""
	for _, p := range projects {
		ids[p.Key] = p.ID
		keys = append(keys, p.Key)
		if p.ID == project {
			home = p.Key
		}
	}
	return mdrender.NewProjectKeys(keys).For(home), ids
}

// arrangedAnchors maps each rule a document arranges to its section anchor,
// so the page links refs to those rules in place (WL-REQ-1633).
func arrangedAnchors(sections []model.DocSection) map[string]string {
	out := make(map[string]string)
	for _, s := range sections {
		if s.Rule != "" {
			out[s.Rule] = s.Anchor
		}
	}
	return out
}

// docRelations names and links each edge's far end: the other document by its
// ref and title ("WL-SPEC-73 System and deployment"), or the reference as it
// was written when it names something this instance does not hold. The id is
// the last resort, for a row whose join found no document to name.
func docRelations(edges []model.DocEdge, keys mdrender.ProjectKeys) []model.DocRelation {
	out := make([]model.DocRelation, 0, len(edges))
	for _, e := range edges {
		row := model.DocRelation{Type: e.Type, Anchor: e.FromAnchor, Label: e.ToExternal}
		switch {
		case e.ToDoc != 0:
			far := model.Doc{ID: e.ToDoc, Project: e.ToProject, ProjectKey: e.ToKey,
				Slug: e.ToSlug, Kind: e.ToKind, Number: e.ToNumber, Title: model.Markdown(e.ToTitle)}
			if far.Slug == "" {
				row.Label = "document " + strconv.FormatInt(far.ID, 10)
				break
			}
			row.URL = model.DocCanonicalURL(far)
			row.Label = far.FormatRef()
			if e.ToAnchor != "" {
				// The fragment rides the link, not just the label (WL-301).
				row.URL += "#" + e.ToAnchor
				row.Label += "#" + e.ToAnchor
			}
			if far.Title != "" {
				row.Label += " " + string(far.Title)
			}
		case e.ToExternal != "":
			// A reference the store kept verbatim. A bare number is a spec
			// on the referring project's sequence (WL-723), linked through the
			// root shortcut like an autolinked one; the href's #fragment
			// survives the redirect. A slug or corpus filename renders as text.
			base, frag := designdoc.SplitFragment(e.ToExternal)
			if nf, ok := designdoc.ParseNumberForm(base); ok && nf.Rest == "" && nf.Number > 0 && keys.Home() != "" {
				row.URL = "/" + keys.Home() + "-SPEC-" + strconv.Itoa(nf.Number)
				if frag != "" {
					row.URL += "#" + frag
				}
			}
		}
		if e.ToRule != "" {
			// A covers edge names a rule (WL-REQ-169); a far document, when
			// set, is only the section arranging it, so the rule leads.
			row.URL = "/" + e.ToRule
			if row.Label != "" {
				row.Label = e.ToRule + " (" + row.Label + ")"
			} else {
				row.Label = e.ToRule
			}
		}
		out = append(out, row)
	}
	return out
}

var docPageRouteDocs = map[string]routeDoc{
	"GET /api/v1/docs/page": {
		summary:   "A document as its page shows it: facts, text cut at its headings with amendments folded in, notes, relations, versions, open approvals, the drafts of its rules, and what the caller may do",
		responses: map[int]any{http.StatusOK: model.DocPage{}},
		params:    model.DocPageParams{},
	},
	"GET /api/v1/docs/page/version": {
		summary:   "One version of a document as its page shows it",
		responses: map[int]any{http.StatusOK: model.DocVersionPage{}},
		params:    model.DocPageParams{},
	},
}
