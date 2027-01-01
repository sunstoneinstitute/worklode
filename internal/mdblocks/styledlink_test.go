package mdblocks_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func styled(text string, styles ...string) model.InlineContent {
	r := model.InlineContent{Type: "text", Text: text}
	for _, s := range styles {
		if r.Styles == nil {
			r.Styles = map[string]bool{}
		}
		r.Styles[s] = true
	}
	return r
}

func linked(content ...model.InlineContent) model.InlineContent {
	return model.InlineContent{Type: "link", Href: "u", Content: content}
}

// letters is each character of runs but spaces, with its styles and link.
func letters(runs []model.InlineContent, href string) string {
	var b strings.Builder
	for _, r := range runs {
		if r.Type == "link" {
			b.WriteString(letters(r.Content, r.Href))
			continue
		}
		for _, c := range strings.ReplaceAll(r.Text, " ", "") {
			fmt.Fprintf(&b, "%c%v%s ", c, r.Styles, href)
		}
	}
	return strings.ReplaceAll(b.String(), "map[]", "")
}

// TestStyledRunAroundLink: a styled run that starts with, ends with or goes
// around a link keeps its styles and link when blocks are written
// (WL-REQ-1867). STYLE stands for each style.
func TestStyledRunAroundLink(t *testing.T) {
	const S = "STYLE"
	for _, c := range []struct {
		name string
		runs []model.InlineContent
		want string // with ** as the style's delimiter
	}{
		{"starts with a link", []model.InlineContent{linked(styled("a", S)), styled(" c", S), styled(" d")}, "**[a](u) c** d"},
		{"ends with a link", []model.InlineContent{styled("x "), styled("c ", S), linked(styled("a", S)), styled(" d")}, "x **c [a](u)** d"},
		{"link in the middle", []model.InlineContent{styled("c ", S), linked(styled("a", S)), styled(" e", S), styled(" d")}, "**c **[**a**](u)** e** d"},
		{"two links", []model.InlineContent{linked(styled("a", S)), styled(" and ", S), linked(styled("b", S)), styled(".")}, "**[a](u) and [b](u)**."},
		{"only a link", []model.InlineContent{linked(styled("a", S)), styled(" d")}, "[**a**](u) d"},
		{"only a link in a word", []model.InlineContent{styled("x"), linked(styled("a", S)), styled("y")}, "x[**a**](u)y"},
		{"link against a word", []model.InlineContent{styled("x"), linked(styled("a", S)), styled("c", S), styled(" d")}, "x[**a**](u)**c** d"},
		{"one of each", []model.InlineContent{styled("x"), linked(styled("a", S)), styled("c", S), styled(" "), linked(styled("b", S)), styled(" e", S), styled(" d")},
			"x[**a**](u)**c** **[b](u) e** d"},
		{"text to escape", []model.InlineContent{styled("*x* "), linked(styled("a", S)), styled(" c", S), styled(" d")}, `\*x\* **[a](u) c** d`},
		{"second style inside", []model.InlineContent{linked(styled("a", S, "code")), styled(" c", S), styled(" d")}, "**[`a`](u) c** d"},
		{"empty run after the link", []model.InlineContent{styled("c ", S), linked(styled("a", S)), styled("")}, "**c [a](u)**"},
		{"part of the link", []model.InlineContent{linked(styled("a", S), styled(" b")), styled(" d")}, "[**a** b](u) d"},
	} {
		for style, delim := range map[string]string{"bold": "**", "italic": "*", "strike": "~~"} {
			t.Run(c.name+"/"+style, func(t *testing.T) {
				var name func(runs []model.InlineContent) []model.InlineContent
				name = func(runs []model.InlineContent) []model.InlineContent {
					out := make([]model.InlineContent, len(runs))
					for i, r := range runs {
						out[i] = r
						out[i].Content = name(r.Content)
						if r.Styles[S] {
							out[i].Styles = map[string]bool{style: true}
							if r.Styles["code"] {
								out[i].Styles["code"] = true
							}
						}
					}
					return out
				}
				runs := name(c.runs)
				cell := model.TableCell{Content: runs}
				for _, b := range []model.EditorBlock{
					{Type: "paragraph", Content: runs},
					{Type: "bulletListItem", Content: runs},
					{Type: "table", TableContent: &model.TableContent{Type: "tableContent", Rows: []model.TableRow{{Cells: []model.TableCell{cell}}}}},
				} {
					md, err := mdblocks.Write([]model.EditorBlock{b})
					if err != nil {
						t.Fatal(err)
					}
					back, err := mdblocks.Parse(md)
					if err != nil || len(back) != 1 || back[0].Type != b.Type {
						t.Fatalf("%s: %q read back as %+v, %v", b.Type, md, back, err)
					}
					got := back[0].Content
					if b.Type == "table" {
						got = back[0].TableContent.Rows[0].Cells[0].Content
					}
					if got, want := letters(got, ""), letters(runs, ""); got != want {
						t.Errorf("%s: wrote %q, read back\n%s, want\n%s", b.Type, md, got, want)
					}
					if want := strings.ReplaceAll(c.want, "**", delim); b.Type == "paragraph" && string(md) != want+"\n" {
						t.Errorf("wrote %q, want %q", md, want+"\n")
					}
				}
			})
		}
	}
}

// TestStyledLinkStoredForm: a stored spelling of a styled link is kept.
func TestStyledLinkStoredForm(t *testing.T) {
	for _, md := range []string{
		"[**a**](u) d\n", "**[a](u) c** d\n", "**c**[**a**](u) d\n", "**c [a](u)** d\n", "[**a** b](u)\n", "~~[a](u) c~~ *[b](u) e*\n",
	} {
		if got := string(mdblocks.Normalize([]byte(md))); got != md {
			t.Errorf("%q: saved %q", md, got)
		}
	}
}
