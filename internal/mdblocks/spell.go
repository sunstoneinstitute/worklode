package mdblocks

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// A block's text can be spelled in several ways. The writer tries the plainest
// first, and takes the first one that reads back as the text (pick).
type spelling struct {
	esc    bool // backslash escapes
	around bool // a link's styles open outside its brackets where the runs beside it share them
	letter bool // whitespace stands outside delimiters, and a letter that keeps one from opening or closing is a numeric entity
	under  bool // italic is _x_, which never joins with the ** of bold
	url    bool // a URL in plain text starts with a numeric entity, so it cannot take in what follows it
	colon  bool // a colon that opens a line is a numeric entity: no callout fence or definition
	brace  bool // braces are numeric entities: no heading attributes
}

// spellings is every spelling worth trying on runs, plainest first.
func spellings(runs []model.InlineContent, l line) []spelling {
	link, styled := false, false
	var text strings.Builder
	for _, r := range runs {
		link = link || r.Type == "link" && len(shared(r)) > 0
		styled = styled || r.Type == "link" || len(r.Styles) > 0
		text.WriteString(r.Text)
	}
	t := text.String()
	out := []spelling{{}, {around: link}, {esc: true}, {esc: true, around: link}}
	more := func(yes bool, change func(*spelling)) {
		if !yes {
			return
		}
		for _, s := range out[:len(out):len(out)] {
			change(&s)
			out = append(out, s)
		}
	}
	more(l.open && colonLine.MatchString(t), func(s *spelling) { s.colon = true })
	more(l.lead == "# " && strings.Contains(t, "}"), func(s *spelling) { s.brace = true })
	n := len(out)
	more(styled, func(s *spelling) { s.letter = true })
	if styled {
		for _, s := range out[n:] {
			s.under = true
			out = append(out, s)
		}
	}
	more(strings.ContainsAny(t, "@") || strings.Contains(t, "://") || strings.Contains(t, "www."), func(s *spelling) { s.url = true })
	return out
}

// colonLine matches text with a line that opens with a colon.
var colonLine = regexp.MustCompile(`(?:\A|\n)[ \t]*:`)

// line says where a block's text stands.
type line struct {
	lead    string // what the block opens with, "" for a paragraph
	open    bool   // the text opens a line, so it can start a block
	cell    bool   // in a table cell
	link    bool   // between a link's brackets
	callout bool   // in a callout, which a line of colons ends
	under   bool   // under a paragraph, whose definition a line after a colon is
}

// piece is one part of a line: a delimiter, text or something else.
type piece struct {
	text  string
	kind  pieceKind
	style string // a delimiter's style
}

type pieceKind int

const (
	other pieceKind = iota // a code span or a link
	words                  // text, escaped
	opens
	closes
)

// writeInline writes runs on one line, except a hard line break, which stays
// "\n" outside a table cell, where it is "<br>". Emphasis delimiters nest: a
// style that runs on longer is opened first, so it closes last. In a table
// cell an unescaped pipe is escaped: the table parser drops the backslash
// inside a code span.
func writeInline(runs []model.InlineContent, s spelling, l line) string {
	runs = mergeText(runs)
	var ps []piece
	var open []string
	keep := make([]map[int]bool, len(runs))
	if s.esc {
		keep = markBrackets(runs, l.link)
	}
	delim := func(style string, kind pieceKind) {
		d := map[string]string{"bold": "**", "italic": "*", "strike": "~~"}[style]
		if s.under && style == "italic" {
			d = "_"
		}
		ps = append(ps, piece{d, kind, style})
	}
	closeTo := func(styles map[string]bool) {
		for len(open) > 0 && !keepAll(open, styles) {
			delim(open[len(open)-1], closes)
			open = open[:len(open)-1]
		}
	}
	last := func() byte { // the last byte written
		for i := len(ps) - 1; i >= 0; i-- {
			if t := ps[i].text; t != "" {
				return t[len(t)-1]
			}
		}
		return 0
	}
	// around is the styles of link i that open or stay open outside it. A
	// delimiter between a link and a word would not read as one.
	around := func(i int) map[string]bool {
		styles := map[string]bool{}
		if !s.around {
			return styles
		}
		for style := range shared(runs[i]) {
			next := i+1 < len(runs) && shared(runs[i+1])[style]
			switch {
			case s.letter:
				styles[style] = next || slices.Contains(open, style)
			case slices.Contains(open, style):
				styles[style] = next || i+1 == len(runs) || runs[i+1].Type == "link" || !isWord(runs[i+1].Text[0])
			default:
				styles[style] = next && !isWord(last())
			}
		}
		return styles
	}
	for i, r := range runs {
		styles := r.Styles
		if r.Type == "link" {
			styles = around(i)
		}
		closeTo(styles)
		var add []string
		for _, s := range styleOrder {
			if styles[s] && !slices.Contains(open, s) {
				add = append(add, s)
			}
		}
		slices.SortStableFunc(add, func(x, y string) int { return lasts(runs[i:], y) - lasts(runs[i:], x) })
		for _, style := range add {
			delim(style, opens)
			open = append(open, style)
		}
		if r.Type == "link" {
			ps = append(ps, piece{text: writeLink(r, open, s, l)})
			continue
		}
		text := r.Text
		if r.Styles["code"] {
			if l.cell {
				text = strings.ReplaceAll(text, "|", `\|`) // a backslash before it is the code's own
			}
			ps = append(ps, piece{text: codeSpan(text)})
			continue
		}
		atStart := l.open && (i == 0 || last() == '\n')
		if s.esc {
			text = escapeText(text, atStart, l.open, l.lead == "# ", keep[i])
		}
		if s.url {
			text = plainURL.ReplaceAllStringFunc(text, func(m string) string {
				at := len(m) - 1
				return m[:at] + numeric(rune(m[at]))
			})
		}
		if s.brace {
			text = strings.ReplaceAll(text, "{", numeric('{'))
		}
		if s.colon && l.open {
			text = colonLine.ReplaceAllStringFunc(text, func(m string) string {
				if m[0] != '\n' && !atStart {
					return m
				}
				return m[:len(m)-1] + numeric(':')
			})
		}
		if l.cell {
			text = strings.ReplaceAll(escapePipes(text), "\n", "<br>")
		}
		ps = append(ps, piece{text: text, kind: words})
	}
	closeTo(nil)
	if s.letter {
		hop(ps)
		letters(ps, s)
	}
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.text)
	}
	return b.String()
}

// plainURL matches up to the character of a URL or an email address that
// keeps goldmark from making it a link once it is an entity.
var plainURL = regexp.MustCompile(`(?:^|[\s*_~(])(?:h|f|w)|@`)

// hop moves whitespace at the edge of a styled stretch out of its delimiters,
// which open and close beside other characters only.
func hop(ps []piece) {
	for i := range ps {
		if ps[i].kind != closes || i == 0 {
			continue
		}
		// Of a row of closing delimiters, the first moves the whitespace past all.
		if p := &ps[i-1]; p.kind == words {
			t := strings.TrimRightFunc(p.text, unicode.IsSpace)
			if t == p.text {
				continue
			}
			j := i
			for j < len(ps) && ps[j].kind == closes {
				j++
			}
			ps[j-1].text += p.text[len(t):]
			p.text = t
		}
	}
	for i := len(ps) - 1; i >= 0; i-- {
		if ps[i].kind != opens || i+1 == len(ps) {
			continue
		}
		if p := &ps[i+1]; p.kind == words {
			t := strings.TrimLeftFunc(p.text, unicode.IsSpace)
			if t == p.text {
				continue
			}
			j := i
			for j > 0 && ps[j-1].kind == opens {
				j--
			}
			ps[j].text = p.text[:len(p.text)-len(t)] + ps[j].text
			p.text = t
		}
	}
}

// letters spells as a numeric entity each letter beside a delimiter that could
// not open or close there (CommonMark's flanking rules): a delimiter between
// punctuation and a letter belongs to the letter. The entity is punctuation on
// both its ends.
func letters(ps []piece, s spelling) {
	for changed, n := true, 0; changed && n < 8; n++ {
		changed = false
		for i, p := range ps {
			if p.kind != opens && p.kind != closes {
				continue
			}
			before, out := runeBefore(ps, i)
			after, in := runeAfter(ps, i)
			left := !isSpace(after) && (!isPunct(after) || isSpace(before) || isPunct(before))
			right := !isSpace(before) && (!isPunct(before) || isSpace(after) || isPunct(after))
			ok := left
			if p.kind == closes {
				ok, out = right, in
			}
			if strings.HasPrefix(strings.TrimSpace(p.text), "_") {
				ok = p.kind == opens && left && (!right || isPunct(before)) || p.kind == closes && right && (!left || isPunct(after))
			}
			if ok || out < 0 {
				continue
			}
			if q := &ps[out]; p.kind == opens {
				r, n := utf8.DecodeLastRuneInString(q.text)
				rest := q.text[:len(q.text)-n]
				if slashes := len(rest) - len(strings.TrimRight(rest, `\`)); slashes%2 == 1 {
					rest += `\` // else it would escape the entity
				}
				q.text = rest + numeric(r)
			} else {
				r, n := utf8.DecodeRuneInString(q.text)
				q.text = numeric(r) + q.text[n:]
			}
			changed = true
		}
	}
}

// runeBefore is the character before piece i, a space at the start, and the
// piece of text it is the last letter of, or -1.
func runeBefore(ps []piece, i int) (rune, int) {
	if t := strings.TrimLeftFunc(ps[i].text, unicode.IsSpace); t != ps[i].text {
		return ' ', -1
	}
	for j := i - 1; j >= 0; j-- {
		if r, n := utf8.DecodeLastRuneInString(ps[j].text); n > 0 {
			return r, letterOf(ps, j, r)
		}
	}
	return ' ', -1
}

func runeAfter(ps []piece, i int) (rune, int) {
	if t := strings.TrimRightFunc(ps[i].text, unicode.IsSpace); t != ps[i].text {
		return ' ', -1
	}
	for j := i + 1; j < len(ps); j++ {
		if r, n := utf8.DecodeRuneInString(ps[j].text); n > 0 {
			return r, letterOf(ps, j, r)
		}
	}
	return ' ', -1
}

func letterOf(ps []piece, i int, r rune) int {
	if ps[i].kind != words || isSpace(r) || isPunct(r) || r < ' ' || r >= 1e6 {
		return -1
	}
	return i
}

func isPunct(r rune) bool { return util.IsPunctRune(r) }
func isSpace(r rune) bool { return util.IsSpaceRune(r) }

// numeric is r as the writer's own numeric entity. Its leading zero sets it
// apart from an entity in a person's text, which stays as it is written.
func numeric(r rune) string { return fmt.Sprintf("&#0%d;", r) }

var ownEntity = regexp.MustCompile(`^&#0([1-9][0-9]{1,5});`)

// maxEntity is the longest ownEntity.
const maxEntity = len("&#0999999;")

// ownRune is the character of an entity that numeric wrote.
func ownRune(m string) (rune, bool) {
	n, err := strconv.Atoi(m[len("&#0") : len(m)-1])
	return rune(n), err == nil && n > ' ' && utf8.ValidRune(rune(n))
}

// tidy is runs as they can be written: a line break ends a code span and a
// link's text, and a style on whitespace goes unless it is on both sides.
func tidy(runs []model.InlineContent) []model.InlineContent {
	return bareSpaces(splitBreaks(runs), false)
}

func splitBreaks(runs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for _, r := range runs {
		if r.Type == "link" {
			in := splitBreaks(r.Content)
			var before, after []model.InlineContent
			if n := len(in); n > 0 && in[0].Type == "text" && !in[0].Styles["code"] {
				if t := strings.TrimLeft(in[0].Text, "\n"); t != in[0].Text {
					before = []model.InlineContent{{Type: "text", Text: in[0].Text[:len(in[0].Text)-len(t)]}}
					in[0].Text = t
				}
			}
			if n := len(in); n > 0 && in[n-1].Type == "text" && !in[n-1].Styles["code"] {
				if t := strings.TrimRight(in[n-1].Text, "\n"); t != in[n-1].Text {
					after = []model.InlineContent{{Type: "text", Text: in[n-1].Text[len(t):]}}
					in[n-1].Text = strings.TrimRight(t, " \t")
				}
			}
			r.Content = bareSpaces(in, true)
			out = append(out, before...)
			if len(r.Content) > 0 || len(before)+len(after) == 0 {
				out = append(out, r)
			}
			out = append(out, after...)
			continue
		}
		r.Styles = maps.Clone(r.Styles)
		maps.DeleteFunc(r.Styles, func(_ string, on bool) bool { return !on })
		if !r.Styles["code"] || !strings.Contains(r.Text, "\n") {
			out = append(out, r)
			continue
		}
		plain := maps.Clone(r.Styles)
		delete(plain, "code")
		for i, t := range strings.Split(r.Text, "\n") {
			if i > 0 {
				out = append(out, model.InlineContent{Type: "text", Text: "\n", Styles: plain})
			}
			if t != "" {
				out = append(out, model.InlineContent{Type: "text", Text: t, Styles: r.Styles})
			}
		}
	}
	return mergeText(out)
}

// bareSpaces takes a style from whitespace unless the characters before and
// after it, and all of it, have the style. With edges, whitespace at either end
// of runs keeps its own: the styles of a link's text may open outside it.
func bareSpaces(runs []model.InlineContent, edges bool) []model.InlineContent {
	blank := func(r model.InlineContent, t string) bool {
		return r.Type == "text" && !r.Styles["code"] && strings.TrimSpace(t) == ""
	}
	// Whitespace becomes runs of its own.
	var out []model.InlineContent
	for _, r := range runs {
		if r.Type != "text" || r.Styles["code"] || len(r.Styles) == 0 {
			out = append(out, r)
			continue
		}
		t := strings.TrimLeftFunc(r.Text, unicode.IsSpace)
		mid := strings.TrimRightFunc(t, unicode.IsSpace)
		for _, part := range []string{r.Text[:len(r.Text)-len(t)], mid, t[len(mid):]} {
			if part != "" {
				p := r
				p.Text = part
				out = append(out, p)
			}
		}
	}
	for i, j := 0, 0; i < len(out); i = j {
		j = i + 1
		if !blank(out[i], out[i].Text) {
			continue
		}
		for j < len(out) && blank(out[j], out[j].Text) {
			j++
		}
		styles := map[string]bool{}
		for _, s := range styleOrder {
			styles[s] = (i > 0 && shared(out[i-1])[s] || i == 0 && edges) && (j < len(out) && shared(out[j])[s] || j == len(out) && edges)
			for k := i; k < j; k++ {
				styles[s] = styles[s] && out[k].Styles[s]
			}
			if !styles[s] {
				delete(styles, s)
			}
		}
		for k := i; k < j; k++ {
			if len(out[k].Styles) > 0 {
				out[k].Styles = styles
			}
		}
	}
	return mergeText(out)
}
