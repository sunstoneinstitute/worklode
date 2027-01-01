package mdrender

// filelink.go: links to files. Design documents were files in a repository
// once, and their text still links to each other by file name
// ("../plans/2026-01-01-a-plan.md"). No page is at such an address. A link to a
// Markdown file goes to the document with that name when the caller knows one
// (ProjectKeys.Files); otherwise it is text that names the file.

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"slices"
	"strings"

	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

var (
	// fileName is the name of a Markdown file in a body, without its folders.
	fileName = regexp.MustCompile(`([^\s/\\()<>\[\]"'` + "`" + `|#?]+)\.md\b`)
	// urlScheme starts a link that names a place on its own.
	urlScheme = regexp.MustCompile(`\A[\t\n\f\r ]*(?:[a-zA-Z][a-zA-Z0-9+.-]*:|[/\\]{2})`)
)

// FileNames is the name, without ".md", of every Markdown file body may link
// to, sorted. It may name more: a caller only looks them up.
func FileNames(body string) []string {
	var out []string
	for _, m := range fileName.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Files returns a copy that links a Markdown file to a document's page: pages
// is the page by the file's name without ".md". The fingerprint is remixed like
// For's.
func (k ProjectKeys) Files(pages map[string]string) ProjectKeys {
	if len(pages) == 0 {
		return k
	}
	all := make([]string, 0, len(pages))
	for name, page := range pages {
		all = append(all, name+"="+page)
	}
	slices.Sort(all)
	k.files = pages
	sum := sha256.Sum256([]byte(k.fingerprint + "\x00files\x00" + strings.Join(all, "\x00")))
	k.fingerprint = hex.EncodeToString(sum[:])
	return k
}

// fileLink reads a link to href, with label as its text. isFile says that href
// names a file and no page. page is the document's page then, "" when nobody
// knows one, and note is what to write after the text to say which file it is,
// "" when the text says so already.
func (k ProjectKeys) fileLink(href, label string) (isFile bool, page, note string) {
	name, fragment, _ := strings.Cut(strings.TrimSpace(href), "#")
	name, _, _ = strings.Cut(name, "?")
	base := path.Base(name)
	slug, markdown := strings.CutSuffix(base, ".md")
	if name == "" || urlScheme.MatchString(href) || !markdown && linkHref.MatchString(href) {
		return false, "", ""
	}
	if page := k.files[slug]; markdown && page != "" {
		if sectionAnchor.MatchString(fragment) {
			page += "#" + fragment
		}
		return true, page, ""
	}
	if strings.Contains(label, base) {
		return true, "", ""
	}
	return true, "", " (" + href + ")"
}

// fileLinker points each link to a file at its document, or makes it text.
type fileLinker struct{}

var withFileLinks = parser.WithASTTransformers(util.Prioritized(fileLinker{}, 901))

func (fileLinker) Transform(doc *gast.Document, reader text.Reader, pc parser.Context) {
	keys, _ := pc.Get(projectKeysKey).(ProjectKeys)
	var links []*gast.Link
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if l, ok := n.(*gast.Link); ok && entering {
			links = append(links, l)
		}
		return gast.WalkContinue, nil
	})
	for _, l := range links {
		isFile, page, note := keys.fileLink(string(l.Destination), labelText(l, reader.Source()))
		switch {
		case page != "":
			l.Destination = []byte(page)
		case isFile:
			parent := l.Parent()
			for c := l.FirstChild(); c != nil; c = l.FirstChild() {
				parent.InsertBefore(parent, l, c)
			}
			if note != "" {
				s := gast.NewString([]byte(note))
				s.SetRaw(true)
				parent.InsertBefore(parent, l, s)
			}
			parent.RemoveChild(parent, l)
		}
	}
}

func labelText(l *gast.Link, source []byte) string {
	var out strings.Builder
	_ = gast.Walk(l, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if t, ok := n.(*gast.Text); ok && entering {
			out.Write(t.Segment.Value(source))
		}
		return gast.WalkContinue, nil
	})
	return out.String()
}

// readLink is a link run as a page shows it, by the rules of fileLinker. body is
// the Markdown it was parsed from. The note that names the file stands at the
// bytes that do, so that a selection over it finds them; where the link does not
// stand there as `](href)` there is no note.
func readLink(keys ProjectKeys, body string, run model.InlineContent) []model.InlineContent {
	var label strings.Builder
	end := run.Offset
	for _, r := range run.Content {
		label.WriteString(r.Text)
		end = r.Offset + len(r.Text)
	}
	isFile, page, note := keys.fileLink(run.Href, label.String())
	switch {
	case page != "":
		run.Href = page
		return []model.InlineContent{run}
	case isFile:
		out := slices.Clone(run.Content)
		if written := "](" + run.Href + ")"; note != "" && 0 <= end && end <= len(body) {
			if at := strings.Index(body[end:min(len(body), end+len(written)+8)], written); at >= 0 {
				out = append(out, model.InlineContent{Type: "text", Text: note, Offset: end + at})
			}
		}
		return out
	case !linkHref.MatchString(run.Href):
		return run.Content // no address a page may link to
	}
	return []model.InlineContent{run}
}
