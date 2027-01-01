package model

import "time"

// Review is one review of a subject (WL-REQ-1322): a document, a rule or a
// change, with its reviewer roster, threads and rounds. Reviewers is the
// roster State is derived against.
type Review struct {
	ID      int64  `json:"id"`
	Subject string `json:"subject"`
	Task    string `json:"task,omitempty"`
	// PRRepo and PRNumber name the one pull request of a change review with no
	// task. Exactly one of Task, PRNumber, Doc and Rule is set.
	PRRepo   string `json:"pr_repo,omitempty"`
	PRNumber int64  `json:"pr_number,omitempty"`
	Doc      int64  `json:"doc,omitempty"`
	Rule     int64  `json:"rule,omitempty"`
	// Project owns the subject. SubjectRef, SubjectTitle and SubjectURL are
	// how people name the subject and where they read it.
	Project      string     `json:"project,omitempty"`
	SubjectRef   string     `json:"subject_ref,omitempty"`
	SubjectTitle string     `json:"subject_title,omitempty"`
	SubjectURL   string     `json:"subject_url,omitempty"`
	State        string     `json:"state"`
	BaseRef      string     `json:"base_ref"`
	Round        int        `json:"round"`
	OpenedBy     string     `json:"opened_by"`
	OpenedByName string     `json:"opened_by_name,omitempty"`
	OpenedAt     time.Time  `json:"opened_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	Reviewers    []string   `json:"reviewers"`
	// ReviewerNames holds the display name of each of Reviewers, in order.
	ReviewerNames []string `json:"reviewer_names,omitempty"`
	// Reason is why the review was opened (WL-REQ-1779), read from the
	// wl:ReviewOpened event.
	Reason  string         `json:"reason,omitempty"`
	Threads []ReviewThread `json:"threads,omitempty"`
	Rounds  []ReviewRound  `json:"rounds,omitempty"`
	// Guide is the latest guide, when the author proposed one (WL-REQ-1326).
	Guide *ReviewGuide `json:"guide,omitempty"`
	// Pulls are the open pull requests a change review covers now, and Gate is
	// what they add up to. Both are computed on read from the stored facts, and
	// absent on a document or rule review.
	Pulls []ReviewPull `json:"pulls,omitempty"`
	Gate  *ReviewGate  `json:"gate,omitempty"`
}

// IsChange reports whether the review is of a change: a task's pull requests, or
// one pull request with no task, where Task is empty.
func (r Review) IsChange() bool { return r.Subject == "change" }

// ReviewHead is one pull request at the exact commit and base branch a verdict
// was cast on. A push, a force-push or a new base branch makes it outdated.
type ReviewHead struct {
	Repo    string `json:"repo"`
	Number  int64  `json:"number"`
	HeadSHA string `json:"head_sha"`
	BaseRef string `json:"base_ref"`
}

// ReviewPull is one open pull request of a change, as Worklode knows it now.
type ReviewPull struct {
	ReviewHead
	Title  string `json:"title"`
	URL    string `json:"url"`
	Author string `json:"author"`
	Draft  bool   `json:"draft,omitempty"`
	// Landing is one line for a person: why an approved pull request has not
	// merged yet, as of the last time Worklode tried to land it, or of what
	// became of that on GitHub since. It is empty unless the project enforces the
	// gate, the change is approved and Worklode tried at this head.
	Landing string `json:"landing,omitempty"`
}

// ReviewGate says whether a change may merge. State is one of approved,
// rejected, needs_person (the reviewer agent approved, and a person must too),
// outdated (every verdict is on an earlier commit) and missing. Mode is the
// project's review_gate setting: off, advisory (the verdict is posted and
// blocks nothing) or enforce.
type ReviewGate struct {
	Mode  string `json:"mode"`
	State string `json:"state"`
	// Summary is one line for a person: who decided, or what is missing.
	Summary string `json:"summary"`
	// NeedsPerson lists why the reviewer agent may not approve this change
	// alone, whatever State is: what it touches, as of the agent's verdict on the
	// current heads, and who asked for changes before the last push. It is empty
	// when nothing is known to need a person.
	NeedsPerson []string `json:"needs_person,omitempty"`
}

// ReviewThread is one anchored conversation. IntentClassifier and
// IntentConfidence mirror the intent_classifier and intent_confidence columns
// and are empty when the client stated the intent (WL-REQ-1322).
type ReviewThread struct {
	ID               int64           `json:"id"`
	Review           int64           `json:"review"`
	Anchor           ReviewAnchor    `json:"anchor"`
	Intent           string          `json:"intent"`
	IntentClassifier string          `json:"intent_classifier,omitempty"`
	IntentConfidence float64         `json:"intent_confidence,omitempty"`
	Status           string          `json:"status"`
	Author           string          `json:"author"`
	RaisedByTask     string          `json:"raised_by_task,omitempty"`
	RaisedBySession  string          `json:"raised_by_session,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	ResolvedBy       string          `json:"resolved_by,omitempty"`
	ResolvedAt       *time.Time      `json:"resolved_at,omitempty"`
	Messages         []ReviewMessage `json:"messages,omitempty"`
}

// ReviewMessage is one message in a thread. Seq orders messages within the
// review, or within the thread for a bare note. Role is reviewer or author.
type ReviewMessage struct {
	ID        int64     `json:"id"`
	Thread    int64     `json:"thread"`
	Seq       int       `json:"seq"`
	Author    string    `json:"author"`
	Role      string    `json:"role"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// ReviewRound is one submission by a reviewer or the author. Verdict is empty
// on an author round.
type ReviewRound struct {
	Review      int64     `json:"review"`
	Round       int       `json:"round"`
	Actor       string    `json:"actor"`
	Client      string    `json:"client,omitempty"`
	BaseRef     string    `json:"base_ref"`
	Focused     bool      `json:"focused,omitempty"`
	OverallNote string    `json:"overall_note,omitempty"`
	Verdict     string    `json:"verdict,omitempty"`
	SubmittedAt time.Time `json:"submitted_at"`
	// Heads are the pull request commits the verdict covers. A change verdict
	// counts toward the gate only while they are the change's current heads.
	Heads []ReviewHead `json:"heads,omitempty"`
	// NeedsPerson is why a person must approve too, recorded with an agent's
	// verdict.
	NeedsPerson []string `json:"needs_person,omitempty"`
	// SelfReview marks a person's verdict on a change their own agent wrote
	// (WL-RULE-1321).
	SelfReview bool `json:"self_review,omitempty"`
}

// ReviewAnchor is one field per WL-REQ-1322 anchor column. A document or rule
// anchor sets exactly one of Doc and Rule. A range anchor carries Version,
// ByteStart, ByteEnd and Quote, with DocAnchor derived on write. A
// section-anchored note carries DocAnchor alone (WL-REQ-1667). The change
// fields from Repo onward belong to change reviews.
type ReviewAnchor struct {
	Doc        int64  `json:"doc,omitempty"`
	Rule       int64  `json:"rule,omitempty"`
	Version    int    `json:"version,omitempty"`
	ByteStart  int    `json:"byte_start,omitempty"`
	ByteEnd    int    `json:"byte_end,omitempty"`
	Quote      string `json:"quote,omitempty"`
	DocAnchor  string `json:"doc_anchor,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Path       string `json:"path,omitempty"`
	Side       string `json:"side,omitempty"`
	Line       int    `json:"line,omitempty"`
	AnchorText string `json:"anchor_text,omitempty"`
	BlobSHA    string `json:"blob_sha,omitempty"`
}

// OpenReviewInput is the body that opens a review.
type OpenReviewInput struct {
	Doc     int64  `json:"doc,omitempty"`
	Task    string `json:"task,omitempty"`
	BaseRef string `json:"base_ref,omitempty"`
	// Reason says why a change review was opened (wl:reason).
	Reason string `json:"reason,omitempty"`
	// AllowReady lets a change review open over a ready task (WL-REQ-1324).
	AllowReady bool `json:"allow_ready,omitempty"`
}

// OpenThreadInput is the body that opens a thread. RaisedByTask and
// RaisedBySession name the caller's task and coding session, as `lode doc
// note` does; both may be empty. A crit round's threads arrive with no Intent.
type OpenThreadInput struct {
	Anchor          ReviewAnchor `json:"anchor"`
	Intent          string       `json:"intent"`
	Body            string       `json:"body"`
	RaisedByTask    string       `json:"raised_by_task,omitempty"`
	RaisedBySession string       `json:"raised_by_session,omitempty"`
	// IntentClassifier and IntentConfidence are set by lode-server when it
	// classified Intent (WL-REQ-1885); a client never sends them.
	IntentClassifier string  `json:"-"`
	IntentConfidence float64 `json:"-"`
}

// ThreadReplyInput is the body of a reply to a thread.
type ThreadReplyInput struct {
	Body string `json:"body"`
}

// ThreadResolveInput is the body that resolves a thread. Status is resolved
// (the default) or obsolete.
type ThreadResolveInput struct {
	Status string `json:"status,omitempty"`
}

// ThreadReanchor moves a thread to a new anchor. On a change review, Anchor
// carries the new Line and BlobSHA, or Status is "obsolete" (the only accepted
// value) when the line is gone.
type ThreadReanchor struct {
	Thread int64        `json:"thread"`
	Anchor ReviewAnchor `json:"anchor"`
	Status string       `json:"status,omitempty"`
}

// ReviewRoundInput is the body of a round. A body with Verdict is a reviewer
// round. A body with BaseRef and no Verdict is an author round.
type ReviewRoundInput struct {
	Verdict     string            `json:"verdict,omitempty"`
	OverallNote string            `json:"overall_note,omitempty"`
	Client      string            `json:"client,omitempty"`
	Focused     bool              `json:"focused,omitempty"`
	Threads     []OpenThreadInput `json:"threads,omitempty"`
	BaseRef     string            `json:"base_ref,omitempty"`
	Reanchors   []ThreadReanchor  `json:"reanchors,omitempty"`
	// Heads are the pull request commits the reviewer read: the change review's
	// pulls, echoed back. The server answers 409 when any has moved since.
	Heads []ReviewHead `json:"heads,omitempty"`
	// Resolve names open threads this round settles, resolved before the
	// verdict is judged, so an approval can clear the requests it answers.
	Resolve []int64 `json:"resolve,omitempty"`
	// NeedsPerson is why the reviewer agent asks for a person as well. The
	// server adds its own reasons and drops none.
	NeedsPerson []string `json:"needs_person,omitempty"`
}

// ReviewListParams are the query parameters of the review list route. Project
// keeps the reviews of that project's tasks, documents and rules, and of the
// pull requests with no task in its repositories. Open keeps the reviews not
// yet closed.
type ReviewListParams struct {
	Project  string `query:"project"`
	Subject  string `query:"subject"`
	Reviewer string `query:"reviewer"`
	State    string `query:"state"`
	Open     bool   `query:"open"`
	// Waiting keeps the open change reviews that still need a verdict from the
	// caller on their current heads.
	Waiting bool `query:"waiting"`
}

// DocThreadsParams are the query parameters of a document's thread list.
type DocThreadsParams struct {
	Version int    `query:"version"`
	Anchor  string `query:"anchor"`
	Status  string `query:"status"`
}

// RuleThreadsParams are the query parameters of a rule's thread list.
type RuleThreadsParams struct {
	Version int    `query:"version"`
	Status  string `query:"status"`
}

// ReviewEventsParams are the query parameters of the review events feed.
type ReviewEventsParams struct {
	After   int64 `query:"after"`
	Timeout int   `query:"timeout"`
}

// ReviewEvents is one answer of the review events feed: the messages with a
// seq above the request's after, the threads they belong to, and the threads
// resolved at or after the time of message after. Threads carry no messages
// here. After is the highest seq returned, the cursor for the next call.
type ReviewEvents struct {
	After    int64           `json:"after"`
	Threads  []ReviewThread  `json:"threads"`
	Messages []ReviewMessage `json:"messages"`
}

// ReviewDiff is a change review's diff in one repository. With a pull request
// named, it is that pull request's head from its merge base with its base
// branch; without one, base_ref from its merge base with the default branch.
type ReviewDiff struct {
	Repo   string `json:"repo"`
	Number int64  `json:"number,omitempty"`
	// HeadSHA is the commit the diff was read at. A page compares it with the
	// pull's head before it lets a person decide.
	HeadSHA string `json:"head_sha,omitempty"`
	Diff    string `json:"diff"`
}

// ReviewDiffParams name one of the review's pull requests. Both are empty for
// the diff at base_ref.
type ReviewDiffParams struct {
	Repo   string `query:"repo"`
	Number int64  `query:"number"`
}

// ReviewBlobParams are the query parameters of a change review's blob route.
// Path is relative to the repository root. Repo and Number name one of the
// review's pull requests, to read the file at its head, and are both empty to
// read it at base_ref.
type ReviewBlobParams struct {
	Path   string `query:"path"`
	Repo   string `query:"repo"`
	Number int64  `query:"number"`
}

// ReviewBlob is the git blob of one file at a change review's base_ref or at a
// pull request's head, the blob_sha a thread on that file anchors to
// (WL-REQ-1317).
type ReviewBlob struct {
	Repo string `json:"repo"`
	SHA  string `json:"sha"`
}

// GuideSpan is a skimmable line range in a guide file. DecidedBy is author
// or policy (WL-RULE-1320).
type GuideSpan struct {
	From      int    `json:"from"`
	To        int    `json:"to"`
	DecidedBy string `json:"decided_by"`
}

// GuideFile orients a reviewer on one file (or, for a document, one sec-N
// anchor) and says which spans may be skimmed.
type GuideFile struct {
	Path        string      `json:"path"`
	Orientation string      `json:"orientation,omitempty"`
	Scrutiny    bool        `json:"scrutiny,omitempty"`
	Skims       []GuideSpan `json:"skims,omitempty"`
}

// ReviewGuide is the backbone-produced guide a reviewer reads (WL-RULE-1320).
type ReviewGuide struct {
	Overview string      `json:"overview"`
	Files    []GuideFile `json:"files"`
	Round    int         `json:"round"`
	Stale    bool        `json:"stale,omitempty"`
	// DiffBlob is the hash of the task blob holding the round's diff.
	DiffBlob string `json:"diff_blob,omitempty"`
}

// GuideProposal is the author's PUT body. Diff is the unified diff at the
// review's base_ref, empty for a document.
type GuideProposal struct {
	Overview string      `json:"overview"`
	Files    []GuideFile `json:"files"`
	Diff     string      `json:"diff,omitempty"`
}

// ReviewGuideParams are the query parameters of GET /reviews/{id}/guide.
// Focused returns the guide with its skims; without it Skims are emptied
// (WL-RULE-1320).
type ReviewGuideParams struct {
	Focused bool `query:"focused,omitempty"`
}

// ReviewGuideResult is the PUT answer: the stored guide with skims, and the
// refusals that fired so the author sees what the server removed.
type ReviewGuideResult struct {
	Guide   ReviewGuide    `json:"guide"`
	Refused []GuideRefusal `json:"refused"`
}

// GuideRefusal names a proposed skim the server refused and the rule that fired.
type GuideRefusal struct {
	Path string `json:"path"`
	Rule string `json:"rule"`
}
