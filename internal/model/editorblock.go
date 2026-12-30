package model

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// EditorBlock is one block of the body editor's document in BlockNote 0.56's
// model (WL-RULE-1870). Wire names match BlockNote. Blocks exist only between
// lode-server and the SPA while a Markdown field is edited; Range is the
// block's byte span in the stored Markdown. ID is empty on blocks the server
// parses and is then left off the wire: BlockNote mints an id only for an
// absent one, and an empty one hides the table handles (WL-REQ-1871).
type EditorBlock struct {
	ID   string `json:"id,omitempty"`
	Type string `json:"type"`
	// Props is the type's own props object, passed through opaque: its shape
	// varies by Type, and the untyped-map guard refuses map[string]any.
	Props   json.RawMessage `json:"props,omitempty"`
	Content []InlineContent `json:"content,omitempty"`
	// TableContent holds a table block's content. On the wire it is `content`
	// (see MarshalJSON); Content is empty for a table.
	TableContent *TableContent `json:"-"`
	Children     []EditorBlock `json:"children,omitempty"`
	Range        ByteRange     `json:"range"`
}

// InlineContent is a run of text or a link. Type is "text" or "link"; Content
// holds a link's text runs. Offset is the run's byte offset in the stored
// Markdown.
type InlineContent struct {
	Type    string          `json:"type"`
	Text    string          `json:"text,omitempty"`
	Styles  map[string]bool `json:"styles,omitempty"`
	Href    string          `json:"href,omitempty"`
	Content []InlineContent `json:"content,omitempty"`
	Offset  int             `json:"offset"`
	// Broken says the JSON held text that decoding changed (BrokenText).
	Broken bool `json:"-"`
}

// UnmarshalJSON reads a run. A style with a value, such as a text colour, is
// kept as set, so a write can refuse it by name (BlockRefusal).
func (c *InlineContent) UnmarshalJSON(data []byte) error {
	type plain InlineContent
	var raw struct {
		plain
		Styles map[string]json.RawMessage `json:"styles"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = InlineContent(raw.plain)
	c.Broken = BrokenText(data)
	for style, v := range raw.Styles {
		switch string(v) {
		case "false", "null", `""`, `"default"`:
		default:
			if c.Styles == nil {
				c.Styles = map[string]bool{}
			}
			c.Styles[style] = true
		}
	}
	return nil
}

// BrokenText reports whether JSON holds what decoding turns into U+FFFD without
// a word: half of a character that UTF-16 writes in two, such as an emoji cut in
// two in the browser, or bytes that are no UTF-8. A U+FFFD of its own is text.
func BrokenText(raw []byte) bool {
	if !utf8.Valid(raw) {
		return true
	}
	unit := func(i int) uint64 { // the \uXXXX at i, or 0
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0
		}
		u, _ := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		return u
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		switch u := unit(i); {
		case u < 0xd800 || u > 0xdfff:
			i++ // past the character that the backslash escapes
		case u < 0xdc00 && unit(i+6) >= 0xdc00 && unit(i+6) <= 0xdfff:
			i += 11
		default:
			return true
		}
	}
	return false
}

// TableContent is BlockNote 0.56's tableContent. HeaderRows and HeaderCols are
// optional there. A column width is null when unset.
type TableContent struct {
	Type         string     `json:"type"`
	ColumnWidths []*int     `json:"columnWidths"`
	HeaderRows   *int       `json:"headerRows,omitempty"`
	HeaderCols   *int       `json:"headerCols,omitempty"`
	Rows         []TableRow `json:"rows"`
}

// TableRow is one row of a TableContent.
type TableRow struct {
	Cells []TableCell `json:"cells"`
}

// TableCell is a cell as BlockNote 0.56 accepts it: a bare array of inline
// content, or a "tableCell" object with props. Type is empty for the bare form.
type TableCell struct {
	Type    string          `json:"type,omitempty"`
	Props   json.RawMessage `json:"props,omitempty"`
	Content []InlineContent `json:"content"`
}

// MarshalJSON writes the bare array form when Type is empty. An empty cell's
// content is [], never null.
func (c TableCell) MarshalJSON() ([]byte, error) {
	if c.Content == nil {
		c.Content = []InlineContent{}
	}
	if c.Type == "" {
		return json.Marshal(c.Content)
	}
	type plain TableCell
	return json.Marshal(plain(c))
}

// UnmarshalJSON reads either cell form.
func (c *TableCell) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		*c = TableCell{}
		return json.Unmarshal(b, &c.Content)
	}
	type plain TableCell
	return json.Unmarshal(b, (*plain)(c))
}

// ByteRange is a half-open byte span [Start, End) in the stored Markdown.
type ByteRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// BlocksBody is a body served as blocks (WL-REQ-1867): what GET on a
// document, rule or task adds with ?as=blocks, and nothing otherwise.
// BodySHA256 is the hex SHA-256 of the stored body the blocks came from.
type BlocksBody struct {
	Blocks     []EditorBlock `json:"blocks,omitempty"`
	BodySHA256 string        `json:"body_sha256,omitempty"`
}

// BlockRefusal is why a blocks write was refused, and the block it is about.
// A write is stored only when its Markdown reads back as the blocks sent
// (WL-REQ-1867).
type BlockRefusal struct {
	// Reason is one of RefusalReasons.
	Reason string `json:"reason"`
	// Path leads to the block: its index among the blocks sent, then its index
	// among its parent's children, and so on. Empty for the whole body.
	Path      []int  `json:"path"`
	BlockID   string `json:"block_id,omitempty"` // the block's id, when it was sent with one
	BlockType string `json:"block_type,omitempty"`
	// Message says it to the person who wrote the block.
	Message string `json:"message"`
	// Excerpt is the start of the block's text.
	Excerpt string `json:"excerpt,omitempty"`
}

func (r *BlockRefusal) Error() string { return r.Message }

// RefusalReasons is every BlockRefusal.Reason.
var RefusalReasons = []string{
	"unknown_block", "nested", "too_deep", "style", "format", "table", "heading_break",
	"anchor", "code_language", "character", "source", "changed",
}

// BodyRefusal is the 422 of a refused blocks write: nothing was stored. Its
// error is what ErrorResponse holds, for a client that knows no more. Refused
// is absent when the write was refused for another reason.
type BodyRefusal struct {
	Error   string        `json:"error"`
	Refused *BlockRefusal `json:"refused,omitempty"`
}

// EditorCheckInput is the body of POST /api/v1/editor-checks: whether the blocks
// a save stored show what the editor showed. It holds no text of the body.
type EditorCheckInput struct {
	Kind   string `json:"kind"`   // doc | rule | task
	Result string `json:"result"` // same | different
	// BlockType is the type of the first block that differs.
	BlockType string `json:"block_type,omitempty"`
}

// SavedDoc, SavedRule and SavedTask answer a write that may hold a body. With
// ?as=blocks, the body as stored comes as blocks too, for the editor to compare
// with what it shows.
type (
	SavedDoc struct {
		Doc
		BlocksBody
	}
	SavedRule struct {
		Rule
		BlocksBody
	}
	SavedTask struct {
		Task
		BlocksBody
	}
)

// EditorBlockTypes is every block type a body may hold (WL-REQ-1871).
func EditorBlockTypes() []string { return slices.Clone(editorBlockTypes) }

// BodyParams is the query of GET /api/v1/docs/{id}, /rules/{id} and
// /tasks/{id}, and of the writes of their bodies: with As, "blocks" or empty,
// the answer holds the stored body as blocks.
type BodyParams struct {
	As string `query:"as"`
}

// editorBlockTypes is the block list of WL-REQ-1871 (Worklode Markdown).
var editorBlockTypes = []string{
	"paragraph", "heading", "bulletListItem", "numberedListItem", "checkListItem",
	"table", "codeBlock", "quote", "callout", "image", "source",
}

// MaxBlockNesting is how many blocks a block may be nested in.
const MaxBlockNesting = 32

var errNesting = fmt.Errorf("editor blocks are nested more than %d deep", MaxBlockNesting)

// Validate refuses a block, or a descendant, whose type is not in
// WL-REQ-1871's list, naming the type, or that is nested too deep.
func (b EditorBlock) Validate() error { return b.validate(0) }

func (b EditorBlock) validate(depth int) error {
	if depth > MaxBlockNesting {
		return errNesting
	}
	if !slices.Contains(editorBlockTypes, b.Type) {
		return fmt.Errorf("editor block type %q is not in Worklode Markdown (WL-REQ-1871)", b.Type)
	}
	for _, c := range b.Children {
		if err := c.validate(depth + 1); err != nil {
			return err
		}
	}
	return nil
}

// MarshalJSON puts a table block's TableContent under `content`, as BlockNote does.
func (b EditorBlock) MarshalJSON() ([]byte, error) {
	type plain EditorBlock
	if b.Type != "table" || b.TableContent == nil {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		plain
		Content *TableContent `json:"content"`
	}{plain(b), b.TableContent})
}

// UnmarshalJSON reads `content` as a TableContent for a table block, and as
// inline content for every other type.
func (b *EditorBlock) UnmarshalJSON(data []byte) error {
	// Each block reads its children's JSON again. A block takes two levels of
	// it, and its content a few more.
	if jsonNesting(data) > 3*MaxBlockNesting {
		return errNesting
	}
	type plain EditorBlock
	var raw struct {
		plain
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*b = EditorBlock(raw.plain)
	if len(raw.Content) == 0 || string(raw.Content) == "null" {
		return nil
	}
	if b.Type == "table" {
		b.TableContent = new(TableContent)
		return json.Unmarshal(raw.Content, b.TableContent)
	}
	return json.Unmarshal(raw.Content, &b.Content)
}

// jsonNesting is how deep the arrays and objects of valid JSON nest.
func jsonNesting(data []byte) int {
	depth, deepest, quoted := 0, 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case c == '"':
			quoted = !quoted
		case quoted && c == '\\':
			i++
		case !quoted && (c == '{' || c == '['):
			depth++
			deepest = max(deepest, depth)
		case !quoted && (c == '}' || c == ']'):
			depth--
		}
	}
	return deepest
}
