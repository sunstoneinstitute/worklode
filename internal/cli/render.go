// This file holds only shared rendering helpers used by more than one
// feature; each feature's own *Table/*Render functions live in that
// feature's file (tasks.go, docs.go, ...).
package cli

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Much of what lode prints was written by somebody else: titles, bodies,
// comments, names, a server's error message. A terminal obeys the escape
// sequences in such text, and one of them writes the clipboard. So whatever a
// command prints passes through Printable, which internal/cmd puts around the
// output of the whole command tree.
//
// Sequences of lode's own (colour, styled markdown, links) would not get
// through. A renderer that adds some cleans the text first, with Clean, and
// then writes to Raw.

// Clean drops what a terminal obeys or does not show: control and format
// characters. Tabs, line breaks and the joiners inside emoji and words stay.
// The visible rest of an escape sequence stays too, so a reader sees that
// something was there.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\u200c' || r == '\u200d':
			return r
		case r == '\r' || r == '\v' || r == '\f' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.In(r, unicode.Cc, unicode.Cf):
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// OneLine is Clean for what has one line: a title, a name, a branch, a
// heading. A line of its own could pass for one of lode's, such as "state:
// ready" under a task's title. A long run of spaces becomes one too, because it
// can reach the next line of the terminal.
func OneLine(s string) string {
	const longest = 8
	var b strings.Builder
	spaces, other := 0, false // the white space since the last word
	end := func() {
		switch {
		case other || spaces > longest:
			b.WriteByte(' ')
		default:
			b.WriteString(strings.Repeat(" ", spaces))
		}
		spaces, other = 0, false
	}
	for _, r := range Clean(s) {
		switch {
		case r == ' ':
			spaces++
		case unicode.IsSpace(r):
			other = true
		default:
			end()
			b.WriteRune(r)
		}
	}
	end()
	return b.String()
}

// Fprintf is fmt.Fprintf with every text in args put on one line, so that only
// format can start another. The renderers print through it. A body, which has
// lines of its own, goes through Markdown or fmt.
func Fprintf(w io.Writer, format string, args ...any) {
	for i, a := range args {
		args[i] = oneLineArg(a)
	}
	fmt.Fprintf(w, format, args...)
}

// Fprintln is Fprintf for args with a space between them.
func Fprintln(w io.Writer, args ...any) {
	for i, a := range args {
		args[i] = oneLineArg(a)
	}
	fmt.Fprintln(w, args...)
}

// oneLineArg leaves numbers alone, and spaces that are an indent.
func oneLineArg(a any) any {
	var s string
	switch v := reflect.ValueOf(a); {
	case v.Kind() == reflect.String:
		s = v.String()
	default:
		err, ok := a.(error)
		if !ok {
			return a
		}
		s = err.Error()
	}
	if strings.Trim(s, " ") == "" {
		return s
	}
	return OneLine(s)
}

// indentLines puts a body under the line before it: every line of it starts with
// indent, so none can pass for one of lode's.
func indentLines(body, indent string) string {
	return indent + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n"+indent)
}

// Printable returns a writer that cleans what goes to w. To a renderer it is
// the same terminal as w.
func Printable(w io.Writer) io.Writer {
	if _, ok := w.(*printable); ok {
		return w
	}
	return &printable{w: w, clean: Clean}
}

type printable struct {
	mu    sync.Mutex
	w     io.Writer
	clean func(string) string
	rest  []byte // the start of a character whose end is in the next write
}

func (p *printable) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	text := append(p.rest, b...)
	n := wholeRunes(text)
	p.rest = bytes.Clone(text[n:])
	if _, err := io.WriteString(p.w, p.clean(string(text[:n]))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// wholeRunes is how much of b can be cleaned now. The rest is the beginning of
// a character, or a carriage return that may belong to a line break.
func wholeRunes(b []byte) int {
	if len(b) > 0 && b[len(b)-1] == '\r' {
		return len(b) - 1
	}
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			break
		}
	}
	return len(b)
}

// Raw returns the writer under Printable, or w itself. It is for a child
// program that gets the terminal, and for text that Clean has seen and lode has
// styled since.
func Raw(w io.Writer) io.Writer {
	if p, ok := w.(*printable); ok {
		return p.w
	}
	return w
}

// Exact returns the writer for text that a program or a file takes back byte
// for byte, such as a body to edit. On a terminal it is w, cleaning and all.
func Exact(w io.Writer) io.Writer {
	if _, isTTY := terminalFd(w); isTTY {
		return w
	}
	return Raw(w)
}

// JSON returns the writer for JSON. A program gets every byte. On a terminal
// the characters that JSON leaves as they are, and that Clean would drop, are
// written as \u escapes: the value is the same.
func JSON(w io.Writer) io.Writer {
	if _, isTTY := terminalFd(w); !isTTY {
		return Raw(w)
	}
	return &printable{w: Raw(w), clean: escapeJSON}
}

func escapeJSON(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch c := string(r); {
		// JSON itself escapes what is below a space, inside a string.
		case r < ' ' || Clean(c) == c:
			b.WriteString(Clean(c))
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, "\\u%04x", u)
			}
		}
	}
	return b.String()
}

// newTabwriter returns a tabwriter configured the same way for every table
// in this package: 2 spaces of padding between columns.
func newTabwriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
}

// dash renders an unset string as the "-" every view uses for "not set".
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// DocNumber renders a document's number, or "-" for a plan, which carries
// none (WL-REQ-168).
func DocNumber(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

// DocRef is a document's formatted id: <KEY>-<KIND>-<N>, the WL-REQ-168
// shorthand as widened by WL-REQ-122 — "WL-SPEC-29", "WL-ADR-43", "WL-PLAN-7".
// It is what a person cites, which the integer id and the bare corpus number
// are not, so it replaces both wherever a document lists.
//
// Every kind takes the same form, plans included. They were the exception
// while WL-REQ-168 gave them no number; WL-REQ-122 puts them on their project's
// sequence, so nothing here special-cases a kind.
//
// An unknown project key degrades to the unqualified "SPEC-29" rather than
// guessing one or printing a leading dash: the number is still true, and only
// the corpus it is scoped to went missing. A document with no number at all
// predates WL-REQ-122's backfill and renders as its kind, which is what the whole
// column said for plans before.
func DocRef(d model.Doc) string {
	return d.FormatRef()
}

// LocalTime formats t in the local zone, or "-" for the zero value. Every
// timestamp the CLI prints goes through it, including the one-line
// confirmations in internal/cmd, so a lease expiry reads the same wherever it
// appears.
func LocalTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(time.RFC3339)
}

// Age renders how long ago t was, in whole days: "31d", "0d" for today, "-"
// for the zero value. A future t reads "0d" rather than a negative age.
func Age(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	days := int(time.Since(t).Hours() / 24)
	if days < 0 {
		days = 0
	}
	return strconv.Itoa(days) + "d"
}

// HumanTokens abbreviates a token count for a table cell: 1.2k, 11.8M. Token
// counts run to eight digits in an agentic session, where the exact figure is
// noise and the magnitude is the point.
func HumanTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// Money renders a stored decimal amount for reading, at two decimal
// places. See model.Money for the rounding rule.
func Money(amount string) string {
	return model.Money(amount)
}

// KeySuffix renders " (WL)" for a known task-id key, or nothing.
func KeySuffix(key string) string {
	if key == "" {
		return ""
	}
	return " (" + key + ")"
}

// CostRender writes one block per currency: a headline total, a row per day,
// and — when some tokens were billed on a model with no price on file — the
// shortfall that headline therefore omits.
func CostRender(w io.Writer, cost model.CostReport, window string) {
	if len(cost.Totals) == 0 {
		Fprintf(w, "\ncost, %s: none recorded\n", window)
		return
	}
	// No currency symbol: a vendor need not bill in dollars, and one block per
	// currency already names it in the header. "$12.000000 EUR" is the kind of
	// wrong a symbol table earns you.
	for _, total := range cost.Totals {
		Fprintf(w, "\ncost, %s: %s %s\n", window, Money(total.CostAmount), total.Currency)
		tw := newTabwriter(w)
		for _, d := range cost.Days {
			if d.Currency != total.Currency {
				continue
			}
			Fprintf(tw, "  %s\t%s\tin %s\tcache-w %s\tcache-r %s\tout %s\n",
				d.Day, Money(d.CostAmount),
				HumanTokens(d.InputTokens),
				HumanTokens(d.CacheWrite5mTokens+d.CacheWrite1hTokens),
				HumanTokens(d.CacheReadTokens),
				HumanTokens(d.OutputTokens))
		}
		tw.Flush()
		if total.UnpricedTokens > 0 {
			Fprintf(w, "note: %s tokens from models with no price on file are excluded from the total.\n",
				HumanTokens(total.UnpricedTokens))
		}
	}
}
