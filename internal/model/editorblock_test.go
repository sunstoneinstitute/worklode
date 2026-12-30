package model_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestEditorBlockRejectsUnknownType(t *testing.T) {
	b := model.EditorBlock{Type: "video"}
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "video") {
		t.Fatalf("Validate() = %v, want an error naming video", err)
	}
}

func TestEditorBlockValidatesChildren(t *testing.T) {
	ok := model.EditorBlock{Type: "paragraph", Children: []model.EditorBlock{{Type: "callout"}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	bad := model.EditorBlock{Type: "quote", Children: []model.EditorBlock{{Type: "audio"}}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "audio") {
		t.Fatalf("Validate() = %v, want an error naming audio", err)
	}
}

func roundTrip(t *testing.T, in model.EditorBlock) (map[string]any, model.EditorBlock) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	var out model.EditorBlock
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return generic, out
}

func TestEditorBlockTableContentIsContentOnTheWire(t *testing.T) {
	w := 100
	in := model.EditorBlock{ID: "t", Type: "table", TableContent: &model.TableContent{
		Type: "tableContent", ColumnWidths: []*int{&w, nil},
		Rows: []model.TableRow{{Cells: []model.TableCell{
			{Content: []model.InlineContent{{Type: "text", Text: "a"}}},
			{Type: "tableCell", Props: json.RawMessage(`{"colspan":1}`), Content: []model.InlineContent{{Type: "text", Text: "b"}}},
		}}},
	}}
	generic, out := roundTrip(t, in)
	c, ok := generic["content"].(map[string]any)
	if !ok || c["type"] != "tableContent" {
		t.Fatalf("content = %v, want a tableContent object", generic["content"])
	}
	if _, ok := generic["tableContent"]; ok {
		t.Fatal("tableContent leaked onto the wire")
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip: got %+v", out)
	}
}

// An empty cell is [] on the wire: the web app reads a cell without a null check.
func TestEmptyTableCellMarshalsAsEmptyList(t *testing.T) {
	for cell, want := range map[*model.TableCell]string{
		{}:                  `[]`,
		{Type: "tableCell"}: `{"type":"tableCell","content":[]}`,
	} {
		got, err := json.Marshal(cell)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestEditorBlockParagraphRoundTrip(t *testing.T) {
	in := model.EditorBlock{ID: "p", Type: "paragraph", Content: []model.InlineContent{{Type: "text", Text: "hi", Styles: map[string]bool{"bold": true}}}}
	generic, out := roundTrip(t, in)
	if _, ok := generic["content"].([]any); !ok {
		t.Fatalf("content = %v, want an array", generic["content"])
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip: got %+v", out)
	}
}

// TestEditorBlockNesting: blocks nested up to MaxBlockNesting deep are read and
// accepted, and deeper ones refused.
func TestEditorBlockNesting(t *testing.T) {
	nested := func(depth int) []byte {
		cell := `{"type":"table","content":{"type":"tableContent","columnWidths":[],"rows":[{"cells":[[{"type":"link","href":"u","content":[{"type":"text","text":"{[","styles":{"bold":true}}]}]]}]}}`
		return []byte(strings.Repeat(`{"type":"callout","children":[`, depth) + cell + strings.Repeat("]}", depth))
	}
	for _, c := range []struct {
		depth         int
		reads, passes bool
	}{{model.MaxBlockNesting, true, true}, {model.MaxBlockNesting + 1, true, false}, {4 * model.MaxBlockNesting, false, false}} {
		var b model.EditorBlock
		if err := json.Unmarshal(nested(c.depth), &b); (err == nil) != c.reads {
			t.Errorf("read %d deep: %v", c.depth, err)
		} else if err == nil && (b.Validate() == nil) != c.passes {
			t.Errorf("validate %d deep: %v", c.depth, b.Validate())
		}
	}
}

func TestBrokenText(t *testing.T) {
	for raw, want := range map[string]bool{
		`"😀"`: false, `"\ud83d\ude00"`: false, `"\uD83D\uDE00x"`: false, `"\ufffd"`: false, "\"\ufffd\"": false, `"\\ud83d"`: false, `"\n\u0041"`: false,
		`"\ud83d"`: true, `"\ude00"`: true, `"\ude00\ud83d"`: true, `"\ud83d\\ude00"`: true, `"\ud83dx\ude00"`: true, `"\\\ud83d"`: true, `"\ud83d\ud83d\ude00"`: true,
		"\"\xff\"": true, "\"\xf0\x9f\"": true, "\"\xed\xa0\xbd\"": true,
	} {
		if got := model.BrokenText([]byte(raw)); got != want {
			t.Errorf("%q: %v, want %v", raw, got, want)
		}
	}
}
