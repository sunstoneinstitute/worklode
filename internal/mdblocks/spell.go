package mdblocks

import (
	"fmt"
	"maps"
	"math"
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
	bars   bool // bold is __x__
	loose  bool // _ opens right after another delimiter has closed, which Pandoc does not read
	url    bool // a URL in plain text starts with a numeric entity, so it cannot take in what follows it
	auto   bool // a URL in plain text is written as a link, which ends where it does
	colon  bool // a colon that opens a line is a numeric entity: no callout fence or definition
	split  bool // a style that ends before one that opens after it is closed first and opened again, so none cross
	brace  bool // braces are numeric entities: no heading attributes
}

// spellings is every spelling worth trying on runs, plainest first, or with few
// only some.
func spellings(runs []model.InlineContent, l line, attrs, few bool) []spelling {
	link, styled := false, false
	for _, r := range runs {
		link = link || r.Type == "link" && len(shared(r)) > 0
		styled = styled || r.Type == "link" || len(r.Styles) > 0
	}
	t := linkedText(runs)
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
	more(!l.cell && colonLine.MatchString(t), func(s *spelling) { s.colon = true })
	more(attrs && l.lead == "# " && strings.Contains(t, "}"), func(s *spelling) { s.brace = true })
	n := len(out)
	more(true, func(s *spelling) { s.letter = true })
	if styled {
		for _, s := range out[n:] {
			s.under = true
			out = append(out, s)
		}
		for _, s := range out[n:] {
			s.split = true
			out = append(out, s)
		}
		for _, s := range out[n:] {
			if !s.under {
				s.bars = true
				out = append(out, s)
			}
		}
		for _, s := range out[n:] {
			if s.under {
				s.loose = true
				out = append(out, s)
			}
		}
	}
	n = len(out)
	if strings.Contains(t, "://") || strings.Contains(t, "www.") {
		for _, s := range out[:n:n] {
			s.auto, s.around = true, true
			out = append(out, s)
		}
	}
	if strings.ContainsAny(t, "@") || strings.Contains(t, "://") || strings.Contains(t, "www.") {
		for _, s := range out[:n:n] {
			s.url = true
			out = append(out, s)
		}
	}
	if few || len(t) > longText {
		// Each spelling is a parse, so a long text gets the plainest ones, then
		// those that spell out all they can, and a very long one only a few.
		last := out[len(out)-1]
		kept := out[:4:4]
		for _, s := range out[4:] {
			if s.letter && s.colon == last.colon && s.brace == last.brace {
				kept = append(kept, s)
			}
		}
		if few || len(t) > 8*longText {
			few := []spelling{kept[0], kept[2]}
			for _, s := range kept[4:] {
				if s.esc && (s.split || !styled) && !s.bars && !s.loose {
					few = append(few, s)
				}
			}
			return few
		}
		return kept
	}
	return out
}

// longText is how long a text is to get few spellings.
const longText = 4 << 10

// maxTried is how much Markdown a body's texts may try before the rest get few
// spellings.
const maxTried = 512 << 10

// linkURLs makes each URL in runs that goldmark would take for a link one, up
// to the last character that belongs to it.
func linkURLs(runs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for _, r := range runs {
		from := 0
		if r.Type == "text" && !r.Styles["code"] {
			for _, m := range urlText.FindAllStringSubmatchIndex(r.Text, -1) {
				url, _, _ := strings.Cut(r.Text[m[2]:m[3]], ">")
				url = strings.TrimRight(url, `?!.,:*_~)]}'"`)
				before, text, link := r, r, model.InlineContent{Type: "link", Href: url}
				before.Text, text.Text = r.Text[from:m[2]], url
				if strings.HasPrefix(url, "www.") {
					link.Href = "http://" + url
				}
				link.Content = []model.InlineContent{text}
				out = append(out, before, link)
				from = m[2] + len(url)
			}
		}
		r.Text = r.Text[from:]
		out = append(out, r)
	}
	return out
}

// linkedText is the text of runs, with that of their links.
func linkedText(runs []model.InlineContent) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.Text)
		b.WriteString(linkedText(r.Content))
	}
	return b.String()
}

// colonLine matches text with a line that opens with a colon.
var colonLine = regexp.MustCompile(`(?:\A|\n)[ \t]*:`)

// line says where a block's text stands.
type line struct {
	lead string // what the block opens with, "" for a paragraph
	open bool   // the text opens a line, so it can start a block
	cell bool   // in a table cell
	link bool   // between a link's brackets
	where
}

// where says what a block is in.
type where struct {
	item    bool // in a list item, where text that opens with a box is a checkbox
	callout bool // in a callout, which a line of colons ends
	under   bool // under a paragraph, whose definition a line after a colon is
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
	if s.auto && !l.link {
		runs = linkURLs(runs)
	}
	runs = mergeText(runs)
	var ps []piece
	var open []string
	keep, marks := make([]map[int]bool, len(runs)), make([]map[int]bool, len(runs))
	if s.esc {
		keep = markBrackets(runs, l.link)
	}
	if s.esc && s.letter && l.link {
		marks = markBrackets(runs, false)
	}
	under := map[string]bool{} // the styles open as _ or __
	delim := func(style string, kind pieceKind) {
		d := map[string]string{"bold": "**", "italic": "*", "strike": "~~"}[style]
		if kind == opens {
			// Pandoc opens no _ after another delimiter has closed.
			under[style] = (s.under && style == "italic" || s.bars && style == "bold") &&
				(s.loose || len(ps) == 0 || ps[len(ps)-1].kind != closes)
		}
		if under[style] {
			d = strings.ReplaceAll(d, "*", "_")
		}
		ps = append(ps, piece{d, kind, style})
	}
	closeTo := func(styles map[string]bool) {
		for len(open) > 0 && !keepAll(open, styles) {
			delim(open[len(open)-1], closes)
			open = open[:len(open)-1]
		}
	}
	lasts := map[string][]int{"code": make([]int, len(runs)+1)}
	for _, style := range styleOrder {
		lasts[style] = make([]int, len(runs)+1)
		for i, r := range slices.Backward(runs) {
			if shared(r)[style] {
				lasts[style][i] = lasts[style][i+1] + 1
			}
		}
	}
	length := func(i int, style string) int { // how many runs from i have it
		if s.split && style == "strike" && lasts[style][i] > 0 {
			return math.MaxInt // outside the others: it shows on the spaces they lose
		}
		return lasts[style][i]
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
			case s.auto && isURL(runs[i]):
				styles[style] = true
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
		if s.split {
			longest := 0
			for style := range styles {
				if style != "code" && !slices.Contains(open, style) {
					longest = max(longest, length(i, style))
				}
			}
			stay := maps.Clone(styles)
			for _, style := range open {
				if length(i, style) < longest {
					delete(stay, style)
				}
			}
			closeTo(stay)
		}
		bare := s.split && r.Type == "text" && !r.Styles["code"] && strings.TrimSpace(r.Text) == "" // no style opens on spaces
		var add []string
		for _, s := range styleOrder {
			if styles[s] && !slices.Contains(open, s) && !bare {
				add = append(add, s)
			}
		}
		slices.SortStableFunc(add, func(x, y string) int { return length(i, y) - length(i, x) })
		for _, style := range add {
			delim(style, opens)
			open = append(open, style)
		}
		if r.Type == "link" {
			text := writeLink(r, open, s, l)
			if l.open && i == 0 && strings.Contains(text, "]:") {
				text = strings.TrimSuffix(text, ")") + " )" // else it can define a label
			}
			ps = append(ps, piece{text: text})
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
		atStart := l.open && i == 0 || !l.cell && last() == '\n'
		if s.esc {
			text = escapeText(text, atStart, !l.cell, l.lead == "# " && i == len(runs)-1 && len(r.Styles) == 0, s.letter, keep[i], marks[i])
		}
		if s.url {
			ends := plainURL.FindAllStringIndex(text, -1)
			// An address may start here and go on in the code after this.
			n := len(text)
			if c := text[n-1]; addressInCode(runs[i+1:]) && c > ' ' && c < utf8.RuneSelf && (len(ends) == 0 || ends[len(ends)-1][1] < n) {
				if n > 1 && notEscaped(text[:n-1]) != text[:n-1] {
					text = text[:n-2] + string(c)
				}
				ends = append(ends, []int{0, len(text)})
			}
			text = asEntities(text, ends)
		}
		if s.url || s.auto {
			// A shortcode is left only in a URL, which may not read as one here.
			text = asEntities(text, shortcodes(text))
		}
		if s.brace {
			text = asEntities(text, brace.FindAllStringIndex(text, -1))
		}
		if s.colon && !l.cell {
			ends := colonLine.FindAllStringIndex(text, -1)
			if len(ends) > 0 && !atStart && text[ends[0][0]] != '\n' {
				ends = ends[1:]
			}
			text = asEntities(text, ends)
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

// asEntities is t with the last byte of each match, an ASCII character, as a
// numeric entity.
func asEntities(t string, matches [][]int) string {
	var b strings.Builder
	from := 0
	for _, m := range matches {
		at := m[1] - 1
		b.WriteString(t[from:at])
		b.WriteString(notEscaped(t[from:at])[at-from:])
		b.WriteString(numeric(rune(t[at])))
		from = m[1]
	}
	b.WriteString(t[from:])
	return b.String()
}

// addressInCode reports whether runs open with code that has an @ in it, which
// can make an address with the text before them.
func addressInCode(runs []model.InlineContent) bool {
	for _, r := range runs {
		if !r.Styles["code"] {
			return false
		}
		if strings.Contains(r.Text, "@") {
			return true
		}
	}
	return false
}

// notEscaped is t with one backslash more when it ends in one that would
// escape what follows.
func notEscaped(t string) string {
	if n := len(t) - len(strings.TrimRight(t, `\`)); n%2 == 1 {
		return t + `\`
	}
	return t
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
			p.text = notEscaped(t) // the space kept a backslash from escaping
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
			first, last := delimRun(ps, i)
			before, out := runeBefore(ps, first)
			// No ~~ opens or closes after another tilde, even an escaped one.
			if p.style == "strike" && before == '~' && i > 0 && ps[i-1].kind == words && strings.HasSuffix(ps[i-1].text, `\~`) {
				ps[i-1].text = strings.TrimSuffix(ps[i-1].text, `\~`) + numeric('~')
				before = ';'
			}
			after, in := runeAfter(ps, last)
			ok := true
			for _, isPunct := range []func(rune) bool{isPunct, isPunctOnly, isPunctLow} {
				left := !isSpace(after) && (!isPunct(after) || isSpace(before) || isPunct(before))
				right := !isSpace(before) && (!isPunct(before) || isSpace(after) || isPunct(after))
				switch under := strings.HasPrefix(strings.TrimSpace(p.text), "_"); {
				case p.kind == opens:
					ok = ok && left && (!under || !right || isPunct(before))
				default:
					ok = ok && right && (!under || !left || isPunct(after))
				}
			}
			if p.kind == closes {
				out = in
			}
			if ok || out < 0 {
				continue
			}
			if q := &ps[out]; p.kind == opens {
				r, n := utf8.DecodeLastRuneInString(q.text)
				q.text = notEscaped(q.text[:len(q.text)-n]) + numeric(r)
			} else {
				r, n := utf8.DecodeRuneInString(q.text)
				q.text = numeric(r) + q.text[n:]
			}
			changed = true
		}
	}
}

// delimRun is the first and last of the delimiters that make one run of the
// same character with piece i.
func delimRun(ps []piece, i int) (first, last int) {
	mark := strings.TrimSpace(ps[i].text)[0]
	in := func(j int) bool {
		return j >= 0 && j < len(ps) && (ps[j].kind == opens || ps[j].kind == closes) && strings.Trim(ps[j].text, string(mark)) == ""
	}
	first, last = i, i
	for ; in(i) && in(first-1); first-- {
	}
	for ; in(i) && in(last+1); last++ {
	}
	return first, last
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
	if ps[i].kind != words || isSpace(r) || isPunctOnly(r) || r < ' ' || r >= 1e6 {
		return -1
	}
	return i
}

func isPunct(r rune) bool { return util.IsPunctRune(r) }
func isSpace(r rune) bool { return util.IsSpaceRune(r) }

// isPunctOnly leaves out the symbols, such as emoji, that some readers of
// Markdown take for letters beside a delimiter.
func isPunctOnly(r rune) bool { return isPunct(r) && !isSymbol(r) }

// isPunctLow leaves out those above the basic plane.
func isPunctLow(r rune) bool { return isPunct(r) && (r <= 0xffff || !isSymbol(r)) }

func isSymbol(r rune) bool {
	return r >= utf8.RuneSelf && isPunct(r) && (r > 0xffff || unicode.IsSymbol(r))
}

// symbolBeside matches text with a symbol beside what may be a delimiter.
var symbolBeside = regexp.MustCompile(`[*_~][^\x00-\x7f\pL]|[^\x00-\x7f\pL][*_~]`)

// asLetters is t with a letter for each symbol, or only for those above the
// basic plane, which JavaScript may see as two halves.
func asLetters(t string, high bool) string {
	return strings.Map(func(r rune) rune {
		if !isSymbol(r) || high && r <= 0xffff {
			return r
		}
		return '\u4e00'
	}, t)
}

func runsAsLetters(runs []model.InlineContent, high bool) []model.InlineContent {
	out := slices.Clone(runs)
	for i := range out {
		out[i].Text = asLetters(out[i].Text, high)
		out[i].Content = runsAsLetters(out[i].Content, high)
	}
	return out
}

// shortcodes is where the colons are that open an emoji shortcode.
func shortcodes(t string) [][]int {
	var out [][]int
	for i := range len(t) {
		if t[i] != ':' {
			continue
		}
		if n := strings.IndexByte(t[i+1:], ':'); n > 0 && n < 64 {
			if _, ok := emojis.Get(t[i+1 : i+1+n]); ok {
				out = append(out, []int{i, i + 1})
			}
		}
	}
	return out
}

var brace = regexp.MustCompile(`\{`)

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
// link's text, spaces and tabs at the ends of a line go, as Markdown drops
// them, and so does a style on whitespace unless it is on both sides.
func tidy(runs []model.InlineContent) []model.InlineContent {
	runs = splitCode(runs, false)
	trimLines(runs)
	return bareSpaces(splitLinks(runs), false)
}

// isURL reports whether link r is only its own URL.
func isURL(r model.InlineContent) bool {
	t, href := hrefShown(plainText(r.Content)), hrefShown(r.Href)
	return t != "" && (href == t || href == "http://"+t || href == "mailto:"+t)
}

// splitCode ends each code span at a line break, and has the emoji of a
// shortcode, which a body is stored with. The runs are copies.
func splitCode(runs []model.InlineContent, link bool) []model.InlineContent {
	var out []model.InlineContent
	for _, r := range mergeText(runs) {
		if r.Type == "link" {
			r.Content = splitCode(r.Content, !isURL(r))
			out = append(out, r)
			continue
		}
		if !r.Styles["code"] {
			r.Text = readEmoji(r.Text, link)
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
	return out
}

// trimLines drops the spaces and tabs at the ends of each line of runs, and
// the line breaks after the last text.
func trimLines(runs []model.InlineContent) {
	var texts []*string // of the runs in order, nil for a code span
	var add func([]model.InlineContent)
	add = func(rs []model.InlineContent) {
		for i := range rs {
			switch r := &rs[i]; {
			case r.Type == "link":
				add(r.Content)
			case r.Styles["code"]:
				if r.Text != "" {
					texts = append(texts, nil)
				}
			default:
				texts = append(texts, &r.Text)
			}
		}
	}
	add(runs)
	start := true
	for _, t := range texts {
		if t == nil {
			start = false
			continue
		}
		var b strings.Builder
		for i := 0; i < len(*t); i++ {
			c := (*t)[i]
			if start && (c == ' ' || c == '\t') {
				continue
			}
			start = c == '\n'
			b.WriteByte(c)
		}
		*t = b.String()
	}
	end, last := true, true // at a line's end, and with no text after it
	for _, t := range slices.Backward(texts) {
		if t == nil {
			end, last = false, false
			continue
		}
		keep := make([]byte, 0, len(*t))
		for i := len(*t) - 1; i >= 0; i-- {
			c := (*t)[i]
			switch {
			case end && (c == ' ' || c == '\t'), last && c == '\n':
				continue
			case c == '\n':
				end = true
			default:
				end, last = false, false
			}
			keep = append(keep, c)
		}
		slices.Reverse(keep)
		*t = string(keep)
	}
}

// splitLinks moves the line breaks at the ends of a link's text out of it. A
// link of breaks alone is only the breaks.
func splitLinks(runs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for _, r := range runs {
		if r.Type != "link" {
			out = append(out, r)
			continue
		}
		in := mergeText(r.Content)
		cut := func(i int, trim func(string, string) string) int {
			if len(in) == 0 || in[i].Type != "text" || in[i].Styles["code"] {
				return 0
			}
			t := trim(in[i].Text, "\n")
			n := len(in[i].Text) - len(t)
			in[i].Text = t
			return n
		}
		before, after := cut(0, strings.TrimLeft), 0
		for len(in) > 0 && in[0].Type == "text" && in[0].Text == "" {
			in = in[1:]
			before += cut(0, strings.TrimLeft)
		}
		for after = cut(len(in)-1, strings.TrimRight); len(in) > 0 && in[len(in)-1].Text == ""; {
			in = in[:len(in)-1]
			after += cut(len(in)-1, strings.TrimRight)
		}
		r.Content = bareSpaces(in, true)
		out = append(out, model.InlineContent{Type: "text", Text: strings.Repeat("\n", before)})
		if len(r.Content) > 0 {
			out = append(out, r)
		}
		out = append(out, model.InlineContent{Type: "text", Text: strings.Repeat("\n", after)})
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
