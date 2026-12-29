// Reference autolinking (WL-301, WL-305): plain-text mentions of a design
// document become links to the cockpit's root shortcut, /<KEY>-SPEC-<n>,
// which redirects to the document's page and lets the browser carry the
// section fragment across the redirect. Three spellings are linked — the
// WL-REQ-168 shorthand (WL-SPEC-74, with an optional section fragment), the
// keyword form ("spec 042", "ADR 048", each with an optional section), and the
// bare corpus form (a number and a section sign) — because those are the ways
// the corpus actually writes references. The last two carry no key and take
// the home project's (see For).
//
// A bare task id (WL-129, COW-7) links straight to /tasks/<id>. There is no
// redirect for it: a task id IS the path segment GET /tasks/{id} takes, so a
// redirect would only add a hop.
//
// WHY THE KEY SET, NOT A DENYLIST (WL-305). The token shape
// [A-Z][A-Z0-9]{1,9}-\d+ also spells UTF-8, SHA-256, ISO-8601 and every other
// acronym-number pair, so shape alone cannot decide. The two candidate fixes
// were a narrowed pattern plus an acronym denylist, and passing the live
// project-key set in from the caller (internal/api, which has the store).
// This is the second: a denylist is open-ended and wrong by default — every
// acronym nobody thought of links to a 404 — while the key set is right by
// construction, because a task id's key is a project key. WL-301's note that
// the renderer "has no store access" described where the keys were not, not a
// reason they could not be handed to it.
//
// The caller's own note on cost is in internal/api's projectKeys. The cache
// concern that made this look expensive — Cache is body-keyed, so a key-set
// change would serve a stale render until restart — is answered by putting
// the key set's fingerprint in the cache key (see keyOf), not by tolerating
// staleness. The keys reach the transformer through the parse context rather
// than through a parser built per key set, because goldmark's parsers are
// package-level values shared by every concurrent render.
//
// A term mark ([[Task]], [[Task|tasks]]) links its shown text to the term's
// page, /projects/<HOME>/term/<slug> (WL-REQ-1640).
//
// The transformer runs post-parse, skipping links, autolinks, images and
// code spans, so a reference inside a code fence or an explicit link is left
// exactly as written. Goldmark splits a line of prose into several adjacent
// Text nodes on inline-trigger bytes, so matching runs over each contiguous
// run of sibling text nodes rather than per node — the segments are
// contiguous in the source, which is what makes the run one byte span.

package mdrender

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// ruleRefPrefix is where a linked rule ref points: the cockpit's
// resolving redirect (internal/api's ruleRefRedirect). Document refs link to
// the root shortcut /<ref> (internal/api's refShortcut).
const ruleRefPrefix = "/rules/"

// HomeParam is the query parameter a number-form reference carries: the key
// of the project whose corpus sequence the number belongs to. See For.
const HomeParam = "p"

// taskRefPrefix is where a linked bare task id points: the task's own cockpit
// page, GET /tasks/{id}.
const taskRefPrefix = "/tasks/"

// The reference spellings, tried in order. A trailing sentence dot is
// trimmed off a match in code, not in pattern, so "WL-REQ-168." links as
// "WL-REQ-168".
var (
	// WL-SPEC-74, WL-ADR-7, optionally with a section or #rule-12 fragment.
	shorthandRef = regexp.MustCompile(`\b` + refkind.KeyPattern + `-(?:` + refkind.Alternation(refkind.Doc) + `)-\d+(?:#sec-[0-9A-Za-z._-]+|#rule-\d+)?`)
	// WL-MILE-2, WL-DEL-4 — every other registered infix. It links to the
	// root shortcut /<ref>, which redirects to the entity's page.
	entityRef = regexp.MustCompile(`\b` + refkind.KeyPattern + `-(?:` + refkind.Alternation(refkind.Milestone, refkind.Deliverable) + `)-\d+\b`)
	// WL-REQ-<n> or WL-RULE-<n> — the rule arm of the shorthand grammar
	// (WL-REQ-165). It links to the resolving redirect /rules/<ref>.
	ruleRefRe = regexp.MustCompile(`\b` + designdoc.RuleRefText + `\b`)
	// spec 042 §10, ADR 048 §2, Spec 25 — keyword, number, optional §.
	keywordRef = regexp.MustCompile(`\b(?:[Ss]pec|ADR|[Aa]dr)\s(\d{1,4})(?:\s?§\s?([0-9][0-9A-Za-z.]*))?`)
	// WL-REQ-168 — a bare number only when the § makes it unmistakably a ref.
	bareRef = regexp.MustCompile(`\b(\d{1,4})\s?§\s?([0-9][0-9A-Za-z.]*)`)
	// WL-129, COW-7 — the key is captured so it can be checked against the
	// live project-key set, which is the only thing separating a task id from
	// UTF-8. The key subpattern is projects_key_format's, so a token this
	// matches with a known key is always a well-formed task id.
	taskRef = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9})-(\d+)\b`)
)

// ProjectKeys is the set of live project keys a render links bare task ids
// against. The zero value links none, which is what a caller with no store —
// a test, or a store read that failed — should get: no links beats wrong
// ones.
//
// It is immutable once built and safe to share across renders. fingerprint is
// a stable digest of the set, mixed into the cache key so a render made under
// one key set is never served under another.
type ProjectKeys struct {
	set         map[string]struct{}
	home        string            // the project a bare corpus number is scoped to; "" when unknown
	inPage      map[string]string // rule ref → section anchor of the spec being rendered; see InPage
	fingerprint string
}

// NewProjectKeys builds the set from the keys of the live projects, ignoring
// empties and duplicates. Order does not affect the fingerprint.
func NewProjectKeys(keys []string) ProjectKeys {
	set := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if k != "" {
			set[k] = struct{}{}
		}
	}
	if len(set) == 0 {
		return ProjectKeys{}
	}
	sorted := make([]string, 0, len(set))
	for k := range set {
		sorted = append(sorted, k)
	}
	slices.Sort(sorted)
	// Hex, not the raw digest: the fingerprint is concatenated into the cache
	// key under a NUL separator, and raw digest bytes can contain a NUL.
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	return ProjectKeys{set: set, fingerprint: hex.EncodeToString(sum[:])}
}

// For returns a copy scoped to home, the key of the project whose body is
// being rendered. A bare corpus number ("WL-REQ-118") is a per-project sequence
// (WL-REQ-118), so the same number names a different document in every project;
// without a home key it is left as text (WL-723). The fingerprint is remixed so a body cached under one home is
// never served under another.
func (k ProjectKeys) For(home string) ProjectKeys {
	if home == k.home {
		return k
	}
	k.home = home
	sum := sha256.Sum256([]byte(k.fingerprint + "\x00" + home))
	k.fingerprint = hex.EncodeToString(sum[:])
	return k
}

// InPage returns a copy that links a ref to a rule the page's spec arranges
// to that section's anchor ("#sec-4"), so the reader stays in the document // spec-gate:ignore
// (WL-REQ-1633). anchors maps rule ref to anchor. Refs absent from it keep the
// /rules/ redirect. The fingerprint is remixed like For's.
func (k ProjectKeys) InPage(anchors map[string]string) ProjectKeys {
	if len(anchors) == 0 {
		return k
	}
	refs := make([]string, 0, len(anchors))
	for ref, anchor := range anchors {
		refs = append(refs, ref+"="+anchor)
	}
	slices.Sort(refs)
	k.inPage = anchors
	sum := sha256.Sum256([]byte(k.fingerprint + "\x00" + strings.Join(refs, ",")))
	k.fingerprint = hex.EncodeToString(sum[:])
	return k
}

// Home is the key bare corpus numbers are read against, "" when unknown.
// Exported for internal/api, which links a document's number-form edges the
// same way.
func (k ProjectKeys) Home() string { return k.home }

func (k ProjectKeys) has(key string) bool {
	_, ok := k.set[key]
	return ok
}

// projectKeysKey carries the ProjectKeys for one Convert call. Registered at
// init, before any parser.NewContext, so every context's store is wide enough
// to hold it.
var projectKeysKey = parser.NewContextKey()

// withProjectKeys is the parse option render passes on every Convert.
func withProjectKeys(keys ProjectKeys) parser.ParseOption {
	pc := parser.NewContext()
	pc.Set(projectKeysKey, keys)
	return parser.WithContext(pc)
}

// docRefLinker is the AST transformer; withDocRefLinks installs it on both
// flavours' parsers.
type docRefLinker struct{}

var withDocRefLinks = parser.WithASTTransformers(util.Prioritized(docRefLinker{}, 900))

func (docRefLinker) Transform(doc *gast.Document, reader text.Reader, pc parser.Context) {
	var keys ProjectKeys
	if pc != nil {
		keys, _ = pc.Get(projectKeysKey).(ProjectKeys)
	}
	source := reader.Source()
	// Collect the runs first, mutate after: replacing nodes mid-walk would
	// strand the walker on removed nodes' sibling pointers.
	var runs [][]*gast.Text
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if !entering {
			return gast.WalkContinue, nil
		}
		switch n.Kind() {
		case gast.KindLink, gast.KindAutoLink, gast.KindImage, gast.KindCodeSpan:
			return gast.WalkSkipChildren, nil
		}
		if n.HasChildren() {
			runs = append(runs, textRuns(n, source)...)
		}
		return gast.WalkContinue, nil
	})
	for _, run := range runs {
		linkifyRun(run, source, keys)
	}
}

// textRuns groups parent's consecutive Text children into contiguous single-
// line runs: adjacent segments with no line break between them. A break, a
// gap, or a non-text sibling ends the run.
func textRuns(parent gast.Node, source []byte) [][]*gast.Text {
	var runs [][]*gast.Text
	var run []*gast.Text
	flush := func() {
		if len(run) > 0 {
			runs = append(runs, run)
			run = nil
		}
	}
	for c := parent.FirstChild(); c != nil; c = c.NextSibling() {
		t, ok := c.(*gast.Text)
		if !ok || c.Kind() != gast.KindText {
			flush()
			continue
		}
		if len(run) > 0 && run[len(run)-1].Segment.Stop != t.Segment.Start {
			flush()
		}
		run = append(run, t)
		if t.SoftLineBreak() || t.HardLineBreak() {
			flush()
		}
	}
	flush()
	return runs
}

// refMatch is one located reference in a run's byte span: its offsets within
// the span and the href it links to. A term mark shows only part of itself;
// shown is nil for a reference that shows whole.
type refMatch struct {
	start, end int
	href       string
	shown      *[2]int
}

// trimDot drops a sentence-final dot from a match end: the section grammar
// ends on an alphanumeric, so "sec-14.3." always means "sec-14.3" plus
// punctuation.
func trimDot(value []byte, end int) int {
	for end > 0 && value[end-1] == '.' {
		end--
	}
	return end
}

// hyphenAdjacent reports whether the token at [start,end) is glued to a wider
// hyphenated compound. It is what keeps a branch name out of the link text:
// "WL-129-fix-the-thing" is one identifier, not a mention of WL-129, and the
// same reasoning drops the "WL-129" inside "WL-SPEC-129" before the overlap
// check has to.
func hyphenAdjacent(value []byte, start, end int) bool {
	return (start > 0 && value[start-1] == '-') || (end < len(value) && value[end] == '-')
}

// findRefs locates every reference in value, earlier patterns winning where
// matches overlap, returned in document order. keys decides which bare
// <KEY>-<n> tokens are task ids; an empty set links none. self is the id of
// the heading value sits in, "" outside one: a rule ref in the heading of its
// own section links to the rule, since an in-page link would point at itself.
func findRefs(value []byte, keys ProjectKeys, self string) []refMatch {
	var out []refMatch
	taken := func(s, e int) bool {
		for _, m := range out {
			if s < m.end && e > m.start {
				return true
			}
		}
		return false
	}
	// A term mark links to the term's page in the home project (WL-REQ-1640).
	// Without a home there is no page to name, and the mark stays text.
	if keys.home != "" {
		for _, m := range designdoc.FindTermMarks(string(value)) {
			out = append(out, refMatch{m.Start, m.End, "/projects/" + keys.home + "/term/" + designdoc.TermSlug(m.Term), &[2]int{m.TextStart, m.TextEnd}})
		}
	}
	for _, loc := range shorthandRef.FindAllIndex(value, -1) {
		if taken(loc[0], loc[1]) {
			continue
		}
		end := trimDot(value, loc[1])
		out = append(out, refMatch{loc[0], end, "/" + string(value[loc[0]:end]), nil})
	}
	for _, loc := range ruleRefRe.FindAllIndex(value, -1) {
		if taken(loc[0], loc[1]) {
			continue
		}
		ref := string(value[loc[0]:loc[1]])
		href := ruleRefPrefix + ref
		if anchor, ok := keys.inPage[ref]; ok && anchor != self {
			href = "#" + anchor
		}
		out = append(out, refMatch{loc[0], loc[1], href, nil})
	}
	for _, loc := range entityRef.FindAllIndex(value, -1) {
		if taken(loc[0], loc[1]) {
			continue
		}
		out = append(out, refMatch{loc[0], loc[1], "/" + string(value[loc[0]:loc[1]]), nil})
	}
	// A bare number names a spec on the home project's sequence (WL-723), so
	// "spec 042" links to /<HOME>-SPEC-42, its section riding as the fragment.
	// Without a home there is no sequence to read it on, and the number stays
	// text.
	section := func(loc []int, numStart, numEnd, secStart, secEnd int) refMatch {
		end := loc[1]
		n, _ := strconv.Atoi(string(value[numStart:numEnd]))
		href := "/" + keys.home + "-SPEC-" + strconv.Itoa(n)
		if secStart >= 0 {
			end = trimDot(value, end)
			href += "#sec-" + string(value[secStart:min(secEnd, end)])
		}
		return refMatch{loc[0], end, href, nil}
	}
	for _, loc := range keywordRef.FindAllSubmatchIndex(value, -1) {
		if keys.home == "" || taken(loc[0], loc[1]) {
			continue
		}
		out = append(out, section(loc, loc[2], loc[3], loc[4], loc[5]))
	}
	for _, loc := range bareRef.FindAllSubmatchIndex(value, -1) {
		if keys.home == "" || taken(loc[0], loc[1]) {
			continue
		}
		out = append(out, section(loc, loc[2], loc[3], loc[4], loc[5]))
	}
	// Task ids last: a document shorthand (WL-SPEC-74) contains a token this
	// pattern also matches, and running last lets the shorthand win.
	for _, loc := range taskRef.FindAllSubmatchIndex(value, -1) {
		if !keys.has(string(value[loc[2]:loc[3]])) || hyphenAdjacent(value, loc[0], loc[1]) {
			continue
		}
		if taken(loc[0], loc[1]) {
			continue
		}
		out = append(out, refMatch{loc[0], loc[1], taskRefPrefix + string(value[loc[0]:loc[1]]), nil})
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].start < out[j-1].start; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// linkifyRun splits one contiguous text run around its references, replacing
// the run's nodes with text–link–text siblings. Segment arithmetic keeps
// every new node pointing into the original source, so nothing is copied or
// re-escaped.
func linkifyRun(run []*gast.Text, source []byte, keys ProjectKeys) {
	first, last := run[0], run[len(run)-1]
	parent := first.Parent()
	if parent == nil {
		return
	}
	start, stop := first.Segment.Start, last.Segment.Stop
	var self string
	if parent.Kind() == gast.KindHeading {
		if id, ok := parent.AttributeString("id"); ok {
			b, _ := id.([]byte)
			self = string(b)
		}
	}
	refs := findRefs(source[start:stop], keys, self)
	if len(refs) == 0 {
		return
	}

	insert := func(n gast.Node) { parent.InsertBefore(parent, first, n) }
	pos := 0
	for _, m := range refs {
		if m.start > pos {
			insert(gast.NewTextSegment(text.NewSegment(start+pos, start+m.start)))
		}
		link := gast.NewLink()
		link.Destination = []byte(m.href)
		show := [2]int{m.start, m.end}
		if m.shown != nil {
			show = *m.shown
		} else {
			// ref-link keeps the ref on one line: a break at its hyphen splits it.
			link.SetAttributeString("class", []byte("ref-link"))
		}
		link.AppendChild(link, gast.NewTextSegment(text.NewSegment(start+show[0], start+show[1])))
		insert(link)
		pos = m.end
	}
	// The run's final break flags belong after the last chunk, even when a
	// reference ends the line — an empty tail carries them so the break
	// still renders.
	tail := gast.NewTextSegment(text.NewSegment(start+pos, stop))
	tail.SetSoftLineBreak(last.SoftLineBreak())
	tail.SetHardLineBreak(last.HardLineBreak())
	insert(tail)
	for _, n := range run {
		parent.RemoveChild(parent, n)
	}
}
