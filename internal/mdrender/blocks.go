package mdrender

import (
	"encoding/json"
	"regexp"
	"strings"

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
// Term marks stay as written: the app links them (WL-REQ-1640), and a
// reference inside one is part of the mark's shown text.
//
// The result must never be saved: a link here is no link in the Markdown. doc
// says the body is a document's, which keeps section anchors in a source
// block's HTML. body is the Markdown the blocks were parsed from. blocks is
// left as it was.
func (c *Cache) ReadingBlocks(keys ProjectKeys, body string, blocks []model.EditorBlock, doc bool) []model.EditorBlock {
	return c.readingBlocks(keys, joinElements(body, blocks), doc)
}

func (c *Cache) readingBlocks(keys ProjectKeys, blocks []model.EditorBlock, doc bool) []model.EditorBlock {
	out := make([]model.EditorBlock, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "codeBlock":
		case "source":
			var shown bool
			if b.Props, shown = c.sourceHTML(keys, b.Props, doc); !shown {
				continue
			}
		case "heading":
			var p struct {
				Anchor string `json:"anchor"`
			}
			_ = json.Unmarshal(b.Props, &p) // no props is no anchor
			b.Content = linkRuns(b.Content, keys, p.Anchor)
		default:
			b.Content = linkRuns(b.Content, keys, "")
		}
		if t := b.TableContent; t != nil {
			linked := *t
			linked.Rows = make([]model.TableRow, len(t.Rows))
			for r, row := range t.Rows {
				cells := make([]model.TableCell, len(row.Cells))
				for j, cell := range row.Cells {
					cell.Content = linkRuns(cell.Content, keys, "")
					cells[j] = cell
				}
				linked.Rows[r] = model.TableRow{Cells: cells}
			}
			b.TableContent = &linked
		}
		if b.Children != nil {
			b.Children = c.readingBlocks(keys, b.Children, doc)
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
// and whether that shows anything.
func (c *Cache) sourceHTML(keys ProjectKeys, props json.RawMessage, doc bool) (json.RawMessage, bool) {
	var p sourceProps
	if err := json.Unmarshal(props, &p); err != nil {
		return props, true
	}
	if doc {
		p.HTML = string(c.DocBody(keys, p.Markdown))
	} else {
		p.HTML = string(c.Body(keys, p.Markdown))
	}
	out, err := json.Marshal(p)
	if err != nil {
		return props, true
	}
	return out, strings.TrimSpace(p.HTML) != ""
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
