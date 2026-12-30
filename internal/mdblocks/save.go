package mdblocks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	stored := Normalize(md)
	if !bytes.Equal(stored, md) && !bytes.Equal(Normalize(stored), stored) {
		return nil, refusal("changed", nil, "This text can't be stored so that it stays as it is.")
	}
	back, err := Parse(stored, Subject(subject))
	if err != nil {
		return nil, err
	}
	bad := firstDifference(expected(blocks, attrs, []int{}), show(back, attrs, nil))
	if bad == nil {
		return stored, nil
	}
	return nil, blame(subject, blocks, bad)
}

// expected is blocks as they should show once stored. A source block shows
// what its Markdown reads as on its own.
func expected(blocks []model.EditorBlock, attrs bool, path []int) []shown {
	want := show(blocks, attrs, path)
	return withSource(want, attrs)
}

func withSource(want []shown, attrs bool) []shown {
	var out []shown
	for _, s := range want {
		var md []byte
		switch {
		case s.kind == "source":
			md = []byte(sourceOf(*s.at.block))
		case strings.HasSuffix(s.kind, "ListItem") && len(s.text) == 0 && len(s.kids) > 0 && s.kids[0].kind == "source":
			// Markdown has the source on the item's own line, so they are one.
			item := *s.at.block
			if s.num > 0 {
				item.Props = startProp(s.num)
			}
			md, _ = newWriter(attrs, []model.EditorBlock{item}).write([]model.EditorBlock{item})
		default:
			s.kids = withSource(s.kids, attrs)
			out = append(out, s)
			continue
		}
		opts := []Option{}
		if attrs {
			opts = append(opts, Subject("doc"))
		}
		read, err := Parse(Normalize(md), opts...)
		if err != nil {
			out = append(out, s)
			continue
		}
		for _, r := range show(read, attrs, nil) {
			r.at = s.at
			out = append(out, r)
		}
	}
	return out
}

// firstDifference is the place of the first block of want that got does not
// show, or nil when they show the same. A place with no block is the end of a
// body that got adds to.
func firstDifference(want, got []shown) *place {
	for i, w := range want {
		if i == len(got) {
			return w.at
		}
		g := got[i]
		same := w.kind == g.kind && w.prop == g.prop && w.num == g.num && likeText(w.text, g.text) &&
			slices.EqualFunc(w.rows, g.rows, func(a, b [][]glyph) bool { return slices.EqualFunc(a, b, likeText) })
		if !same {
			return w.at
		}
		if at := firstDifference(w.kids, g.kids); at != nil {
			if at.block == nil {
				return w.at
			}
			return at
		}
	}
	if len(got) <= len(want) {
		return nil
	}
	if len(want) > 0 && want[len(want)-1].at != nil {
		return want[len(want)-1].at
	}
	return &place{}
}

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
			p := &place{&bs[i], append(slices.Clip(path), i)}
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
		at := &place{b, append(slices.Clip(path), i)}
		name, known := blockNames[b.Type]
		if !known {
			return refusal("unknown_block", at, fmt.Sprintf("Worklode can't store a block of type %q.", b.Type))
		}
		holds := isItem(*b) || b.Type == "callout"
		if (holds || b.Type == "quote") && depth >= model.MaxBlockNesting || depth > model.MaxBlockNesting {
			return refusal("too_deep", at, fmt.Sprintf("Blocks can be nested %d deep at most.", model.MaxBlockNesting))
		}
		if !holds && len(b.Children) > 0 && len(show(b.Children, attrs, nil)) > 0 {
			child := &place{&b.Children[0], append(slices.Clip(at.path), 0)}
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
		if back, err := parse(md); err != nil || len(back) != 1 || firstDifference(show([]model.EditorBlock{{Type: "codeBlock", Props: b.Props}}, attrs, []int{}), show(back, attrs, nil)) != nil {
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
