package model

import "time"

// The document page in the web app (WL-REQ-1757) and its version page read
// one answer each: everything the page shows, worked out here so that no
// reader parses Markdown or decides who may act.

// DocPage is GET /api/v1/docs/page: a document as its page shows it. Body is
// the stored text, which comment anchors count into. Text is the drafts view's
// when View is that, and the published one otherwise.
type DocPage struct {
	Doc
	// Path is the page's address, EditPath its body editor, "" for a document
	// that has none: a spec's text changes one rule at a time (WL-REQ-1300).
	Path     string `json:"path"`
	EditPath string `json:"edit_path,omitempty"`
	// Candidate is the open candidate revision (WL-REQ-219), nil when there
	// is none.
	Candidate *DocCandidate `json:"candidate,omitempty"`
	// Compare is set when the text has changes nobody has accepted
	// (WL-REQ-1926).
	Compare *DocCompare `json:"compare,omitempty"`
	// View is what the page shows, one of DocViews: the one asked for, or the
	// one it opens on.
	View string `json:"view"`
	// Drafts is set on a spec that arranges a rule with a draft its text does
	// not show (WL-REQ-1924).
	Drafts *DocDrafts `json:"drafts,omitempty"`
	// Accept is set on a draft document, Publish on a plan with draft tasks.
	Accept  *DocAccept  `json:"accept,omitempty"`
	Publish *DocPublish `json:"publish,omitempty"`
	// Approvals are the document's approvals that await a decision.
	Approvals []AwaitingApproval `json:"approvals,omitempty"`
	// Reviews says how each assigned reviewer stands, in the order of Reviewers,
	// and then lists the objections that others made.
	Reviews []DocReview `json:"reviews,omitempty"`
	// Contents is the table of contents, every section in document order.
	Contents []DocSection  `json:"contents,omitempty"`
	Text     DocText       `json:"text"`
	Notes    []DocPageNote `json:"notes,omitempty"`
	// Relations are the edges out of the document and into it.
	Relations DocRelations `json:"relations"`
	// Versions is every version, newest first, empty when they could not be
	// read.
	Versions []DocVersionSummary `json:"versions,omitempty"`
}

// DocViews is what a document's page can show (WL-REQ-1924, WL-REQ-1926):
// published is the text as it stands, drafts the text with its rules' drafts in
// place, changes the difference between those two, and revision the difference
// Compare names. DocPageParams.View asks for one.
var DocViews = []string{"published", "drafts", "changes", "revision"}

// DocVersionPage is GET /api/v1/docs/page/version: one version of a document.
// Doc is the document as it is now, without its text.
type DocVersionPage struct {
	Doc Doc `json:"doc"`
	// Path is the document's own page.
	Path      string    `json:"path"`
	Version   int       `json:"version"`
	Title     string    `json:"title"`
	Issued    string    `json:"issued,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Current says this is the document's newest version.
	Current bool    `json:"current"`
	Text    DocText `json:"text"`
}

// DocReview is the newest approval of a document in one lane (WL-REQ-170): an
// assigned reviewer's own, or another one whose answer was changes_requested or
// rejected.
type DocReview struct {
	// Reviewer is the assigned reviewer, "" in any other lane.
	Reviewer string `json:"reviewer,omitempty"`
	// State is one of ApprovalStates, "" for a reviewer whom nobody has asked.
	State string `json:"state,omitempty"`
	// Version is the one the approval is about. Older says that the document has
	// a newer one by now, for which this answer does not count.
	Version string `json:"version,omitempty"`
	Older   bool   `json:"older,omitempty"`
	// Approval is the approval's id. By decided it, at At, for the reason in Note.
	Approval int64      `json:"approval,omitempty"`
	By       string     `json:"by,omitempty"`
	At       *time.Time `json:"at,omitempty"`
	Note     string     `json:"note,omitempty"`
}

// DocAct is whether one caller may do something to a document. Reason says
// why not, "" when Allowed.
type DocAct struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// DocAccept is the act of accepting a document, or its candidate revision.
// SHA256 is the hash of the text that comes into force, which the act sends back
// (AcceptDocInput): a spec's text with the newest draft of each of its rules.
// Drafts names the rules among them whose draft the text does not show, in
// document order. They are accepted with it (WL-REQ-1296).
type DocAccept struct {
	DocAct
	SHA256 string   `json:"sha256"`
	Drafts []string `json:"drafts,omitempty"`
}

// DocPublish is the act of publishing a plan's draft tasks, which the page lists
// by id and title. SHA256 is the hash of that list, which the act sends back
// (TaskPublishInput). It does not cover the tasks' bodies: the page does not show
// them.
type DocPublish struct {
	DocAct
	SHA256 string     `json:"sha256"`
	Tasks  []TaskLink `json:"tasks"`
}

// DocCandidate is an open candidate revision: who made it, when, and whether
// the caller may accept it.
type DocCandidate struct {
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	Accept    DocAccept `json:"accept"`
}

// DocCompare names two texts of a document: From is its last accepted
// version, and To the version that is not accepted yet. Candidate says To is
// the open candidate revision, under the number it lands as.
type DocCompare struct {
	From      int  `json:"from"`
	To        int  `json:"to"`
	Candidate bool `json:"candidate"`
	// OnRequest says the page shows it only when asked to: the server does not
	// open a spec on its candidate (LODE_SPEC_OPEN_CANDIDATE=never).
	OnRequest bool `json:"on_request,omitempty"`
}

// DocText is a document's text cut at its headings, as blocks to show and
// never save: references are links (BodyParams.Reading).
type DocText struct {
	// Folded says the amendments in force are folded in (WL-REQ-192).
	// FoldFailed says they were asked for and could not be, so this is the
	// stored text.
	Folded     bool `json:"folded"`
	FoldFailed bool `json:"fold_failed,omitempty"`
	// Preamble is the text above the first heading.
	Preamble []EditorBlock    `json:"preamble,omitempty"`
	Sections []DocTextSection `json:"sections,omitempty"`
}

// DocTextSection is one heading and the text up to the next. Offsets count
// into the stored text.
type DocTextSection struct {
	Anchor string `json:"anchor,omitempty"`
	Level  int    `json:"level"` // 2-6, the heading's depth
	// Heading is the heading's text, without the ref of the rule it shows.
	Heading []InlineContent `json:"heading"`
	Rule    *DocTextRule    `json:"rule,omitempty"`
	// Task is the task a plan's task heading became.
	Task string `json:"task,omitempty"`
	// BodyStart is the byte of the document's body where the section's own
	// text starts, which is byte 0 of the rule it shows.
	BodyStart int           `json:"body_start"`
	Blocks    []EditorBlock `json:"blocks,omitempty"`
	// Amendments are folded in beneath the section's own text, each with what
	// amends it in turn. Pending ones are not in force yet.
	Amendments []DocTextAmendment `json:"amendments,omitempty"`
	Pending    []DocTextAmender   `json:"pending,omitempty"`
}

// DocTextRule is the rule a section shows.
type DocTextRule struct {
	Ref string `json:"ref"`
	// Path is the rule's page and EditPath its editor.
	Path     string `json:"path"`
	EditPath string `json:"edit_path,omitempty"`
	Kind     string `json:"kind,omitempty"`
	// Status is the state of the version shown, not of a newer draft. It, Kind
	// and EditPath are "" on a version page, which shows the past.
	Status string `json:"status,omitempty"`
	// Draft is the rule's newer draft version, 0 when there is none
	// (WL-REQ-1298), and Authors who wrote it. ShowsDraft says the section shows
	// that draft; otherwise it shows the version before it.
	Draft      int      `json:"draft,omitempty"`
	ShowsDraft bool     `json:"shows_draft,omitempty"`
	Authors    []string `json:"authors,omitempty"`
}

// DocTextAmender names an amending rule and where it is arranged:
// "WL-SPEC-20#sec-3", "" when no document arranges it.
type DocTextAmender struct {
	Ref        string `json:"ref"`
	ArrangedAt string `json:"arranged_at,omitempty"`
}

// DocTextAmendment is one amendment in force.
type DocTextAmendment struct {
	DocTextAmender
	Heading    []InlineContent    `json:"heading"`
	Blocks     []EditorBlock      `json:"blocks,omitempty"`
	Amendments []DocTextAmendment `json:"amendments,omitempty"`
}

// DocPageNote is an anchored note with its text as blocks to show.
type DocPageNote struct {
	DocNote
	Blocks []EditorBlock `json:"blocks,omitempty"`
}

// DocRelations are a document's edges as links.
type DocRelations struct {
	Out []DocRelation `json:"out,omitempty"`
	In  []DocRelation `json:"in,omitempty"`
}

// DocRelation is one edge. Anchor is the section of this document it starts
// at, "" for the whole document. URL is "" when this instance does not hold
// the target.
type DocRelation struct {
	Anchor string `json:"anchor,omitempty"`
	Type   string `json:"type"`
	Label  string `json:"label"`
	URL    string `json:"url,omitempty"`
}

// DocPageParams is the query string of GET /api/v1/docs/page and
// /docs/page/version. ID names a document by its id; otherwise Project, Kind
// and Number name it by its address, /projects/<project>/<kind>/<number>.
type DocPageParams struct {
	ID      int64  `query:"id,omitempty"`
	Project string `query:"project,omitempty"`
	Kind    string `query:"kind,omitempty"`
	Number  int    `query:"number,omitempty"`
	// Version is the version to show, read by the version page alone.
	Version int `query:"version,omitempty"`
	// Body is "source" for the stored text with nothing folded in.
	Body string `query:"body,omitempty"`
	// View is one of DocViews, "" for the one the page opens on. Read by the
	// document's own page alone.
	View string `query:"view,omitempty"`
}
