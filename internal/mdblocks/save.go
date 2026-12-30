package mdblocks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// MaxSaved is the longest Markdown Save returns.
const MaxSaved = 1 << 20

// ErrTooLong is Save's error for blocks longer than MaxSaved as Markdown.
var ErrTooLong = errors.New("the blocks' Markdown is too large")

// Save returns the Markdown to store for the blocks a person edited in a
// subject ("doc", "rule" or "task"). The Markdown is in its stored form and
// reads back as blocks that show what the person saw: every character, style,
// link, block and place. Blocks that no Markdown reads back as are refused with
// a *model.BlockRefusal, so nothing is lost without a word (WL-REQ-1867).
//
// What may differ is in show's comment. The comparison is made on the blocks
// read back, never on what the writer meant to write.
//
// It writes the blocks and parses the result a few times, so its cost follows
// their length; Normalize and Parse bound their own.
func Save(subject string, blocks []model.EditorBlock) ([]byte, error) {
	attrs := config{subject}.attrs()
	if err := storableBlocks(blocks, attrs, []int{}, 0); err != nil {
		return nil, err
	}
	md, err := newWriter(attrs, blocks).write(blocks)
	if err != nil {
		return nil, err
	}
	if len(md) > MaxSaved {
		return nil, ErrTooLong
	}
	// Storing a body normalises it, so it must be what that gives back. Spelling
	// out a URL as a link can take a step or two more.
	stored := Normalize(md)
	for n := 0; n < 3 && !bytes.Equal(stored, md); n++ {
		md, stored = stored, Normalize(stored)
	}
	if !bytes.Equal(stored, md) {
		return nil, refusal("changed", nil, "This text can't be stored so that it stays as it is.")
	}
	back, err := Parse(stored, Subject(subject))
	if err != nil {
		return nil, err
	}
	bad := firstDifference(show(blocks, attrs, &place{}), show(back, attrs, nil), attrs)
	if bad == nil {
		return stored, nil
	}
	return nil, blame(subject, blocks, bad)
}

// opensWithSource reports whether list item s has source on its own line, or an
// item that does.
func (s shown) opensWithSource() bool {
	return strings.HasSuffix(s.kind, "ListItem") && len(s.text) == 0 && len(s.kids) > 0 &&
		(s.kids[0].kind == "source" || s.kids[0].opensWithSource())
}

// asRead is a block with Markdown source as what that Markdown reads as on its
// own, and whether s is such a block. A person who edits source may make it a
// native block.
func (s shown) asRead(attrs bool) ([]shown, bool) {
	if s.at == nil || s.read {
		return nil, false
	}
	var md []byte
	switch {
	case s.kind == "source":
		md = []byte(sourceOf(*s.at.block))
	case s.opensWithSource():
		// Markdown has the source on the item's own line, so they are one.
		item := *s.at.block
		if s.num > 0 {
			item.Props = startProp(s.num)
		}
		w := newWriter(attrs, []model.EditorBlock{item})
		w.writeBlocks([]model.EditorBlock{item}, "", where{callout: s.at.callout})
		md = []byte(w.String() + "\n")
	default:
		return nil, false
	}
	opts := []Option{}
	if attrs {
		opts = append(opts, Subject("doc"))
	}
	blocks, err := Parse(Normalize(md), opts...)
	if err != nil {
		return nil, false
	}
	out := show(blocks, attrs, nil)
	for i := range out {
		out[i].at, out[i].read = s.at, true
	}
	return out, true
}

// firstDifference is the place of the first block of want that got does not
// show, or nil when they show the same. A place with no block is the end of a
// body that got adds to. A block of source may show as the same source, or as
// what it reads as on its own: a footnote's note makes source of the text with
// its mark, and that is no change.
func firstDifference(want, got []shown, attrs bool) *place {
	var last *place
	for len(want) > 0 {
		w := want[0]
		last = w.at
		at := w.at
		if len(got) > 0 && w.same(got[0]) {
			if at = firstDifference(w.kids, got[0].kids, attrs); at == nil {
				want, got = want[1:], got[1:]
				continue
			} else if at.block == nil {
				at = w.at
			}
		}
		read, ok := w.asRead(attrs)
		if !ok {
			return at
		}
		want = append(read, want[1:]...)
	}
	switch {
	case len(got) == 0:
		return nil
	case last != nil:
		return last
	}
	return &place{}
}

// same reports whether s and t show the same, but for the blocks in them.
func (s shown) same(t shown) bool {
	if s.kind == "source" && t.kind == "source" {
		// An item that starts a list may have either mark (numbers).
		s.prop, t.prop = numberMark.ReplaceAllString(s.prop, "$1."), numberMark.ReplaceAllString(t.prop, "$1.")
	}
	return s.kind == t.kind && s.prop == t.prop && s.num == t.num && likeText(s.text, t.text) &&
		slices.EqualFunc(s.rows, t.rows, func(a, b [][]glyph) bool { return slices.EqualFunc(a, b, likeText) })
}

var numberMark = regexp.MustCompile(`\A(\d+)\)`)

// blame is the refusal of blocks whose stored form differs first at at. A
// block that is stored well on its own is changed by a source block near it.
func blame(subject string, blocks []model.EditorBlock, at *place) error {
	if at.block == nil {
		return refusal("changed", nil, "This text can't be stored so that it stays as it is.")
	}
	const swallows = "This Markdown source would change the blocks around it, for example because a code fence, a `:::` or an HTML tag in it is not closed."
	if at.block.Type == "source" {
		return refusal("source", at, swallows)
	}
	var before, after *place
	passed := false
	var walk func(bs []model.EditorBlock, path []int)
	walk = func(bs []model.EditorBlock, path []int) {
		for i := range bs {
			p := &place{block: &bs[i], path: append(slices.Clip(path), i)}
			passed = passed || slices.Equal(p.path, at.path)
			if bs[i].Type == "source" {
				if !passed {
					before = p
				} else if after == nil {
					after = p
				}
			}
			walk(bs[i].Children, p.path)
		}
	}
	walk(blocks, []int{})
	if before == nil {
		before = after
	}
	if before != nil && len(blocks) > 1 {
		if _, err := Save(subject, blocks[at.path[0]:at.path[0]+1]); err == nil {
			return refusal("source", before, swallows)
		}
	}
	return refusal("changed", at, "This "+blockNames[at.block.Type]+" can't be stored as it is: read back, its text, formatting or place would differ. Change its formatting or its line breaks, or move it.")
}

// blockNames is what a person calls each block type.
var blockNames = map[string]string{
	"paragraph": "paragraph", "heading": "heading", "bulletListItem": "list item", "numberedListItem": "numbered item",
	"checkListItem": "task item", "table": "table", "codeBlock": "code block", "quote": "quote", "callout": "callout",
	"image": "image", "source": "Markdown source",
}

func refusal(reason string, at *place, message string) *model.BlockRefusal {
	r := &model.BlockRefusal{Reason: reason, Path: []int{}, Message: message}
	if at != nil && at.block != nil {
		r.Path, r.BlockID, r.BlockType, r.Excerpt = at.path, at.block.ID, at.block.Type, excerpt(*at.block)
	}
	return r
}

// excerpt is the start of b's text, for the person who wrote it.
func excerpt(b model.EditorBlock) string {
	const longest = 40
	var p struct{ Caption, Markdown string }
	_ = json.Unmarshal(b.Props, &p)
	text := []string{p.Caption, p.Markdown, textOf(glyphs(b.Content))}
	if b.TableContent != nil {
		for _, r := range b.TableContent.Rows {
			for _, c := range r.Cells {
				text = append(text, textOf(glyphs(c.Content)))
			}
		}
	}
	t := []rune(strings.Join(strings.Fields(strings.Join(text, " ")), " "))
	if len(t) > longest {
		return string(t[:longest]) + "…"
	}
	return string(t)
}

// storableBlocks refuses what no Markdown can hold, by name. depth is how many
// blocks blocks are in.
func storableBlocks(blocks []model.EditorBlock, attrs bool, path []int, depth int) error {
	for i := range blocks {
		b := &blocks[i]
		at := &place{block: b, path: append(slices.Clip(path), i)}
		name, known := blockNames[b.Type]
		if !known {
			return refusal("unknown_block", at, fmt.Sprintf("Worklode can't store a block of type %q.", b.Type))
		}
		holds := isItem(*b) || b.Type == "callout"
		if (holds || b.Type == "quote") && depth >= model.MaxBlockNesting || depth > model.MaxBlockNesting {
			return refusal("too_deep", at, fmt.Sprintf("Blocks can be nested %d deep at most.", model.MaxBlockNesting))
		}
		if !holds && len(b.Children) > 0 && len(show(b.Children, attrs, nil)) > 0 {
			child := &place{block: &b.Children[0], path: append(slices.Clip(at.path), 0)}
			return refusal("nested", child, "This block is nested under a "+name+". Only list items and callouts can hold other blocks.")
		}
		if err := storableBlock(b, at, attrs); err != nil {
			return err
		}
		if holds {
			if err := storableBlocks(b.Children, attrs, at.path, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func storableBlock(b *model.EditorBlock, at *place, attrs bool) error {
	name := blockNames[b.Type]
	if model.BrokenText(b.Props) || slices.ContainsFunc(cellsAndText(b), func(r model.InlineContent) bool { return r.Broken }) {
		return refusal("character", at, "This "+name+" holds a broken character, such as half an emoji, that can't be stored. Delete it, or type it again.")
	}
	if key := unstorable(b.Props, b.Type); key != "" {
		return refusal("format", at, "Markdown can't hold this "+name+"'s "+formatNames(key)+".")
	}
	var p struct {
		Level                                          int
		Anchor, Language, Kind, Caption, URL, Markdown string
	}
	if err := json.Unmarshal(b.Props, &p); len(b.Props) > 0 && err != nil {
		return refusal("format", at, "This "+name+"'s properties can't be read.")
	}
	texts := []string{p.Caption, p.URL, p.Markdown, p.Language}
	if len(b.Content) > 0 && (b.Type == "image" || b.Type == "source" || b.Type == "table") {
		return refusal("changed", at, "Markdown can't hold text inside this "+name+".")
	}
	if err := storableRuns(b.Content, at, &texts); err != nil {
		return err
	}
	switch b.Type {
	case "heading":
		if p.Level < 0 || p.Level > 6 {
			return refusal("format", at, "A heading's level is 1 to 6.")
		}
		if slices.ContainsFunc(glyphs(b.Content), func(g glyph) bool { return g.r == '\n' }) {
			return refusal("heading_break", at, "A heading is one line. Take out its line break, or make it two blocks.")
		}
		if p.Anchor != "" && !attrs {
			return refusal("anchor", at, "A heading in a task has no anchor.")
		}
		if strings.ContainsFunc(p.Anchor, func(r rune) bool {
			return isSpace(r) || r < utf8.RuneSelf && isPunct(r) && !strings.ContainsRune("_-:.", r)
		}) {
			return refusal("anchor", at, "An anchor holds letters, digits, and - _ : . only.")
		}
	case "callout":
		if !slices.Contains([]string{"", "note", "warning", "important", "tip", "caution"}, p.Kind) {
			return refusal("format", at, fmt.Sprintf("There is no callout of kind %q.", p.Kind))
		}
	case "codeBlock":
		md, _ := Write([]model.EditorBlock{{Type: "codeBlock", Props: b.Props}})
		if back, err := parse(md); err != nil || len(back) != 1 || firstDifference(show([]model.EditorBlock{{Type: "codeBlock", Props: b.Props}}, attrs, &place{}), show(back, attrs, nil), attrs) != nil {
			return refusal("code_language", at, fmt.Sprintf("Markdown can't hold %q as the name of a code language.", p.Language))
		}
	case "table":
		if err := storableTable(b.TableContent, at, &texts); err != nil {
			return err
		}
	}
	for _, t := range texts {
		if i := strings.IndexFunc(t, func(r rune) bool { return r < ' ' && r != '\n' && r != '\t' }); i >= 0 {
			return refusal("character", at, fmt.Sprintf("This %s holds a control character (U+%04X) that can't be stored. Delete it, or type the text again.", name, t[i]))
		}
	}
	return nil
}

// cellsAndText is the runs of b, with those of its cells.
func cellsAndText(b *model.EditorBlock) []model.InlineContent {
	if b.TableContent == nil {
		return b.Content
	}
	runs := slices.Clone(b.Content)
	for _, r := range b.TableContent.Rows {
		for _, c := range r.Cells {
			runs = append(runs, c.Content...)
		}
	}
	return runs
}

func storableRuns(runs []model.InlineContent, at *place, texts *[]string) error {
	for _, r := range runs {
		if r.Type != "text" && r.Type != "link" {
			return refusal("style", at, fmt.Sprintf("Markdown can't hold inline content of type %q.", r.Type))
		}
		for _, style := range slices.Sorted(maps.Keys(r.Styles)) {
			if r.Styles[style] && style != "code" && !slices.Contains(styleOrder, style) {
				return refusal("style", at, "Markdown can't hold "+formatNames(style)+".")
			}
		}
		*texts = append(*texts, r.Text, r.Href)
		if r.Type == "link" {
			if slices.ContainsFunc(r.Content, func(c model.InlineContent) bool { return c.Type == "link" }) {
				return refusal("style", at, "A link can't be inside another link.")
			}
			if err := storableRuns(r.Content, at, texts); err != nil {
				return err
			}
		}
	}
	return nil
}

func storableTable(tc *model.TableContent, at *place, texts *[]string) error {
	if tc == nil || len(tc.Rows) == 0 || !slices.ContainsFunc(tc.Rows, func(r model.TableRow) bool { return len(r.Cells) > 0 }) {
		return refusal("table", at, "A table needs a row and a column.")
	}
	if tc.HeaderRows != nil && *tc.HeaderRows > 1 {
		return refusal("table", at, "Markdown can't hold a table with more than one header row.")
	}
	// The editor says a table of one row, all header, has a header column too.
	if tc.HeaderCols != nil && *tc.HeaderCols > 0 && len(tc.Rows) > 1 {
		return refusal("table", at, "Markdown can't hold a table with a header column.")
	}
	for _, r := range tc.Rows {
		for _, c := range r.Cells {
			if key := unstorable(c.Props, "cell"); key != "" {
				return refusal("table", at, "Markdown can't hold a table with "+formatNames(key)+".")
			}
			if err := storableRuns(c.Content, at, texts); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownProps is what each type's block may say that is stored, or that an image
// shows without saying: BlockNote names it after its file.
var ownProps = map[string][]string{
	"heading": {"level", "anchor"}, "numberedListItem": {"start"}, "checkListItem": {"checked"}, "codeBlock": {"language"},
	"callout": {"kind"}, "image": {"caption", "url", "name"}, "source": {"markdown"},
}

// unstorable is the first of a block's or a cell's props that says something
// Markdown cannot hold, or "". A prop at its default says nothing.
func unstorable(raw json.RawMessage, typ string) string {
	var props map[string]json.RawMessage
	if json.Unmarshal(raw, &props) != nil {
		return ""
	}
	for _, key := range slices.Sorted(maps.Keys(props)) {
		if slices.Contains(ownProps[typ], key) {
			continue
		}
		v := string(props[key])
		switch key {
		case "colspan", "rowspan":
			if v == "1" {
				continue
			}
		case "textAlignment":
			if v == `"left"` {
				continue
			}
		case "showPreview":
			if v == "true" {
				continue
			}
		}
		if !slices.Contains([]string{"null", `""`, "false", `"default"`}, v) || key == "showPreview" {
			return key
		}
	}
	return ""
}

// formatNames is what a person calls a prop or a style.
func formatNames(key string) string {
	if n, ok := map[string]string{
		"textColor": "text colour", "backgroundColor": "background colour", "textAlignment": "text alignment",
		"colspan": "merged cells", "rowspan": "merged cells", "previewWidth": "size", "showPreview": "hidden preview",
		"underline": "underlined text",
	}[key]; ok {
		return n
	}
	return fmt.Sprintf("%q", strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, key))
}
