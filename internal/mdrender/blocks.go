package mdrender

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ReadingBlocks prepares a body's editor blocks for a page that only shows
// them. Every design reference and task id becomes a link, by the rules this
// package links the same body's HTML with, so a page over blocks and a page
// over HTML link the same words. A `source` block, which holds Markdown the
// editor has no block for, gets its sanitised HTML in props.html, and is left
// out when that is empty (an HTML comment). An element that one source block
// opens and a later one closes, such as <details> around paragraphs, becomes
// one source block holding everything between.
//
// A code block gets its syntax colours (highlight.go).
//
// Term marks stay as written: the app links them (WL-REQ-1640), and a
// reference inside one is part of the mark's shown text.
//
// Text reads as the page's HTML would show it: the editor keeps an entity
// (&lt;) and the backslash of some escapes in the text, and here they are the
// character they stand for. A link to a Markdown file goes to the document it
// names, and is text when there is none (filelink.go).
//
// The result must never be saved: a link here is no link in the Markdown. doc
// says the body is a document's, which keeps section anchors in a source
// block's HTML. body is the Markdown the blocks were parsed from. blocks is
// left as it was.
func (c *Cache) ReadingBlocks(keys ProjectKeys, body string, blocks []model.EditorBlock, doc bool) []model.EditorBlock {
	return c.readingBlocks(keys, body, joinElements(body, blocks), doc)
}

func (c *Cache) readingBlocks(keys ProjectKeys, body string, blocks []model.EditorBlock, doc bool) []model.EditorBlock {
	out := make([]model.EditorBlock, 0, len(blocks))
	read := func(runs []model.InlineContent, self string) []model.InlineContent {
		return readRuns(keys, body, linkRuns(runs, keys, self))
	}
	number := 0 // of the numbered item before b, 0 when there is none
	for _, b := range blocks {
		before := number
		number = 0
		switch b.Type {
		case "codeBlock":
			b.Colours = c.colours(b)
		case "image":
			b.Props = readCaption(b.Props)
		case "numberedListItem":
			number = before + 1
			if before == 0 {
				number = startOf(b.Props)
			}
			b.Content = read(b.Content, "")
		case "source":
			var shown bool
			if b.Props, number, shown = c.sourceHTML(keys, b.Props, doc, before); !shown {
				continue
			}
		case "heading":
			var p struct {
				Anchor string `json:"anchor"`
			}
			_ = json.Unmarshal(b.Props, &p) // no props is no anchor
			b.Content = read(b.Content, p.Anchor)
		default:
			b.Content = read(b.Content, "")
		}
		if t := b.TableContent; t != nil {
			linked := *t
			linked.Rows = make([]model.TableRow, len(t.Rows))
			for r, row := range t.Rows {
				cells := make([]model.TableCell, len(row.Cells))
				for j, cell := range row.Cells {
					cell.Content = read(cell.Content, "")
					cells[j] = cell
				}
				linked.Rows[r] = model.TableRow{Cells: cells}
			}
			b.TableContent = &linked
		}
		if b.Children != nil {
			b.Children = c.readingBlocks(keys, body, b.Children, doc)
		}
		out = append(out, b)
	}
	return out
}

// sourceProps are a source block's props.
type sourceProps struct {
	Markdown string `json:"markdown"`
	HTML     string `json:"html,omitempty"`
}

// sourceHTML is a source block's props with its Markdown rendered beside it,
// and whether that shows anything. before is the number of the list item above
// it, 0 when there is none. An item of that list gets the next number, which is
// returned.
func (c *Cache) sourceHTML(keys ProjectKeys, props json.RawMessage, doc bool, before int) (_ json.RawMessage, number int, shown bool) {
	var p sourceProps
	if err := json.Unmarshal(props, &p); err != nil {
		return props, 0, true
	}
	if doc {
		p.HTML = string(c.DocBody(keys, p.Markdown))
	} else {
		p.HTML = string(c.Body(keys, p.Markdown))
	}
	if before > 0 {
		p.HTML, number = numberItem(p.HTML, before+1)
	} else if m := listNumber.FindStringSubmatch(p.Markdown); m != nil {
		n, _ := strconv.Atoi(m[1]) // at most nine digits
		p.HTML, number = numberItem(p.HTML, n)
	}
	out, err := json.Marshal(p)
	if err != nil {
		return props, 0, true
	}
	return out, number, strings.TrimSpace(p.HTML) != ""
}

// listNumber is the number a list's first item is written with.
var listNumber = regexp.MustCompile(`\A(\d{1,9})[.)](?:\s|\z)`)

// numberItem makes the numbered list that is all of page, if it is one, start
// at n. It returns n when the list has one item, so that the item below it can
// count on, and otherwise 0.
func numberItem(page string, n int) (string, int) {
	rest, ok := strings.CutPrefix(page, "<ol")
	if !ok {
		return page, 0
	}
	_, rest, _ = strings.Cut(rest, ">")
	list := `<ol start="` + strconv.Itoa(n) + `">` + rest
	// Only the one item's own lists may stand in it
	depth, items := 0, 0
	for _, m := range listTag.FindAllString(rest, -1) {
		switch {
		case m == "</ol>" || m == "</ul>":
			depth--
		case depth < 0:
			return page, 0 // another list, or what is around it
		case m != "<li":
			depth++
		case depth == 0:
			items++
		}
	}
	if items != 1 {
		n = 0
	}
	return list, n
}

// listTag is a tag that opens or closes a list, or opens an item, in HTML that
// balance wrote.
var listTag = regexp.MustCompile(`<(?:ol|ul|li)\b|</(?:ol|ul)>`)

// startOf is the number a numbered item that starts a list has.
func startOf(props json.RawMessage) int {
	p := struct{ Start int }{1}
	_ = json.Unmarshal(props, &p) // no props is 1
	return p.Start
}

// joinElements replaces each run of blocks from a source block that opens an
// HTML element to the one that closes it with one source block over all of
// them. The parser ends an HTML block at a blank line, so the text of a
// <details> arrives as blocks of its own.
func joinElements(body string, blocks []model.EditorBlock) []model.EditorBlock {
	out := make([]model.EditorBlock, 0, len(blocks))
	closers := closingBlocks(blocks)
	for i := 0; i < len(blocks); i++ {
		b, last := blocks[i], closers[i]
		start, end := b.Range.Start, blocks[last].Range.End
		if last > i && 0 <= start && start < end && end <= len(body) {
			if props, err := json.Marshal(sourceProps{Markdown: body[start:end]}); err == nil {
				b = model.EditorBlock{ID: b.ID, Type: "source", Props: props, Range: model.ByteRange{Start: start, End: end}}
				i = last
			}
		}
		out = append(out, b)
	}
	return out
}

// closingBlocks is, for each block, the index of the block that closes the
// elements it opens. It is the block's own index when the block opens none, or
// when nothing closes them. Each block is read once and leaves the stack once,
// so a long body of elements nobody closes costs no more than any other.
func closingBlocks(blocks []model.EditorBlock) []int {
	type opener struct{ block, depth int }
	var open []opener // blocks still to be closed, each deeper than the last
	closers := make([]int, len(blocks))
	depth := 0 // elements open before block i
	for i, b := range blocks {
		closers[i] = i
		before := depth
		depth += openElements(b)
		for len(open) > 0 && depth <= open[len(open)-1].depth {
			closers[open[len(open)-1].block] = i
			open = open[:len(open)-1]
		}
		if depth > before {
			open = append(open, opener{i, before})
		}
	}
	return closers
}

// elementTag is a tag of an element that is written around other blocks.
var elementTag = regexp.MustCompile(`(?i)<(/?)(?:details|div|section|article|aside|figure|table)\b[^>]*>`)

// openElements is how many more elements a source block opens than it closes.
func openElements(b model.EditorBlock) int {
	var p sourceProps
	if b.Type != "source" || json.Unmarshal(b.Props, &p) != nil {
		return 0
	}
	n := 0
	for _, m := range elementTag.FindAllStringSubmatch(p.Markdown, -1) {
		if m[1] == "" {
			n++
		} else {
			n--
		}
	}
	return n
}

// textLine is one line of a run: a reference never spans a line break.
var textLine = regexp.MustCompile(`[^\n]+`)

// linkRuns replaces each reference in runs' text with a link run holding it,
// skipping code, existing links and term marks. self is findRefs'.
func linkRuns(runs []model.InlineContent, keys ProjectKeys, self string) []model.InlineContent {
	var out []model.InlineContent
	for _, run := range runs {
		if run.Type != "text" || run.Styles["code"] {
			out = append(out, run)
			continue
		}
		pos := 0
		part := func(start, end int) model.InlineContent {
			return model.InlineContent{Type: "text", Text: run.Text[start:end], Styles: run.Styles, Offset: run.Offset + start}
		}
		marks := designdoc.FindTermMarks(run.Text)
		// inMark is asked about one reference after another, so a mark that ends
		// before this one is of no use to the next.
		inMark := func(start, end int) bool {
			for len(marks) > 0 && marks[0].End <= start {
				marks = marks[1:]
			}
			return len(marks) > 0 && marks[0].Start < end
		}
		for _, line := range textLine.FindAllStringIndex(run.Text, -1) {
			for _, m := range findRefs([]byte(run.Text[line[0]:line[1]]), keys, self) {
				start, end := line[0]+m.start, line[0]+m.end
				if inMark(start, end) {
					continue
				}
				if start > pos {
					out = append(out, part(pos, start))
				}
				out = append(out, model.InlineContent{Type: "link", Href: m.href, Offset: run.Offset + start, Content: []model.InlineContent{part(start, end)}})
				pos = end
			}
		}
		if pos < len(run.Text) || run.Text == "" {
			out = append(out, part(pos, len(run.Text)))
		}
	}
	return out
}

// readRuns is runs as a page's HTML shows them: entities and escapes resolved,
// and a link the HTML would not have as its text. body is the Markdown they were
// parsed from. A resolved character is a run of its own, at the first byte of
// what it was written as, so the offsets of the others hold. A term mark stays
// as written, or the app would not know it.
func readRuns(keys ProjectKeys, body string, runs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for _, run := range runs {
		switch {
		case run.Type == "link":
			run.Content = readRuns(keys, body, run.Content)
			out = append(out, readLink(keys, body, run)...)
		case run.Styles["code"]:
			out = append(out, run)
		default:
			out = append(out, readText(body, run)...)
		}
	}
	return out
}

func readText(body string, run model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	marks := designdoc.FindTermMarks(run.Text)
	done := 0
	add := func(text string, at, next int) {
		if text != "" {
			out = append(out, model.InlineContent{Type: run.Type, Text: text, Styles: run.Styles, Offset: run.Offset + at})
		}
		done = next
	}
	for from := 0; ; {
		m := written.FindStringIndex(run.Text[from:])
		if m == nil {
			break
		}
		start, end := from+m[0], from+m[1]
		from = start + 1
		if escaped(body, run, start) || slices.ContainsFunc(marks, func(m designdoc.TermMark) bool { return m.Start < end && start < m.End }) {
			continue
		}
		at, shown := start+1, run.Text[start+1:end]
		if run.Text[start] == '&' {
			if at, shown = start, resolveEntity(run.Text[start:end]); shown == run.Text[start:end] {
				continue // no entity has this name
			}
		}
		add(run.Text[done:start], done, start)
		add(shown, at, end)
		from = end
	}
	if done == 0 {
		return []model.InlineContent{run}
	}
	add(run.Text[done:], done, len(run.Text))
	return out
}

// written matches what the editor shows as it is written: an entity, and the
// escapes internal/mdblocks leaves in the text. An escape is matched with its
// character, so that an escaped entity stays text.
var written = regexp.MustCompile(`\\[&:@{]|&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[a-zA-Z][a-zA-Z0-9]{0,31});`)

func resolveEntity(s string) string {
	return string(util.ResolveEntityNames(util.ResolveNumericReferences([]byte(s))))
}

// escaped reports whether a backslash in body escapes byte i of run's text.
// The run may leave that backslash out.
func escaped(body string, run model.InlineContent, i int) bool {
	text, at := run.Text, i
	if end := run.Offset + i; 0 <= run.Offset && end < len(body) && body[end] == text[i] {
		text, at = body, end
	}
	n := 0
	for n < at && text[at-n-1] == '\\' {
		n++
	}
	return n%2 == 1
}

// readCaption is an image's props with the entities of its caption resolved.
func readCaption(props json.RawMessage) json.RawMessage {
	var p struct {
		Caption string `json:"caption"`
		URL     string `json:"url"`
	}
	if json.Unmarshal(props, &p) != nil || p.Caption == "" {
		return props
	}
	p.Caption = resolveEntity(p.Caption)
	out, err := json.Marshal(p)
	if err != nil {
		return props
	}
	return out
}
