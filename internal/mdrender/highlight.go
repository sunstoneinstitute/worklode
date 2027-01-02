package mdrender

import (
	"encoding/json"
	"html/template"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	highlighting "github.com/yuin/goldmark-highlighting/v2"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// classPrefix namespaces every class Chroma emits. Chroma's own names are one
// to three letters ("k", "s", "nf"), which any page's own stylesheet may use.
// The prefix also makes the sanitiser rule below something an author cannot
// spoof with an ordinary class name.
const classPrefix = "hl-"

// highlightExt colours fenced code blocks server-side, into classes rather
// than inline style attributes: the web app's CSP refuses a style attribute
// (contentSecurityPolicy in internal/api/spa.go), even if the sanitiser kept
// it.
//
// WithAllClasses gives every token type its own class. Without it Chroma emits
// only the classes the chosen style defines and collapses the rest to a
// parent, which would make the stylesheet's rules depend on which style was
// passed. Nothing here depends on the style otherwise — with classes on, it
// picks class names, not colours.
var highlightExt = highlighting.NewHighlighting(
	highlighting.WithFormatOptions(
		chromahtml.WithClasses(true),
		chromahtml.WithAllClasses(true),
		chromahtml.ClassPrefix(classPrefix),
	),
)

// highlightClass is the class values buildPolicy allows on a highlighted
// block's elements, built from Chroma's own table so it cannot drift from what
// the formatter emits. It is the same kind of scoped reopening of class as
// calloutClass: an exact set of known values, not a general styling hook.
//
// A body author who writes <span class="hl-k"> by hand gets keyword colour in
// prose. That is cosmetic — these classes carry no URL and reach no script —
// and it is the price of not hand-maintaining a list of 80 token names.
var highlightClass = buildHighlightClass()

func buildHighlightClass() *regexp.Regexp {
	seen := map[string]bool{}
	names := make([]string, 0, len(chroma.StandardTypes))
	for _, name := range chroma.StandardTypes {
		// The empty entry is the "no class" token; anything non-word would
		// need escaping and Chroma has never emitted one.
		if name == "" || seen[name] || !isClassWord(name) {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	// Longest first so the alternation cannot match a prefix of a longer
	// name and leave the rest to fail against \z.
	sort.Slice(names, func(i, j int) bool {
		if len(names[i]) != len(names[j]) {
			return len(names[i]) > len(names[j])
		}
		return names[i] < names[j]
	})
	return regexp.MustCompile(`\A` + classPrefix + `(?:` + strings.Join(names, "|") + `)\z`)
}

func isClassWord(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// hujsonLexer aliases HuJSON to Chroma's JavaScript lexer. HuJSON is JSON plus
// // and /* */ comments and trailing commas, all of which JavaScript already
// lexes and Chroma's JSON lexer does not — its JSON lexer takes a block
// comment apart into one error token per character. Registering the alias is
// Chroma's documented extension point; the wrapper delegates everything but
// the name.
type hujsonLexer struct {
	chroma.Lexer
	config *chroma.Config
}

func (l hujsonLexer) Config() *chroma.Config { return l.config }

func init() {
	js := lexers.Get("javascript")
	if js == nil {
		return
	}
	lexers.Register(hujsonLexer{
		Lexer:  js,
		config: &chroma.Config{Name: "HuJSON", Aliases: []string{"hujson"}, Filenames: []string{"*.hujson"}},
	})
}

// Coloured is blocks with the syntax colours of every code block in them,
// children included. It colours as a fence in a body's HTML is coloured, by the
// language the block names and never by a guess. blocks is left as it was.
func (c *Cache) Coloured(blocks []model.EditorBlock) []model.EditorBlock {
	if blocks == nil {
		return nil
	}
	out := slices.Clone(blocks)
	for i := range out {
		if out[i].Type == "codeBlock" {
			out[i].Colours = c.colours(out[i])
		}
		out[i].Children = c.Coloured(out[i].Children)
	}
	return out
}

// colours are the syntax colours of one code block, from the cache when it has
// them.
func (c *Cache) colours(b model.EditorBlock) []model.CodeColour {
	var p struct {
		Language string `json:"language"`
	}
	_ = json.Unmarshal(b.Props, &p) // no props is no language
	if p.Language == "" {
		return nil
	}
	var text strings.Builder
	for _, run := range b.Content {
		text.WriteString(run.Text)
	}
	if c == nil {
		return codeColours(p.Language, text.String())
	}
	if text.Len() > maxColoured {
		c.metrics.render(kindCode, outcomeOversize)
		return nil
	}
	var out []model.CodeColour
	key := keyOf(kindCode, ProjectKeys{}, p.Language+"\x00"+text.String())
	if kept, ok := c.get(key); ok {
		c.metrics.lookup(kindCode, "hit")
		_ = json.Unmarshal([]byte(kept), &out) // put below
		return out
	}
	c.metrics.lookup(kindCode, "miss")
	c.metrics.render(kindCode, outcomeOK)
	out = codeColours(p.Language, text.String())
	if kept, err := json.Marshal(out); err == nil {
		c.put(key, template.HTML(kept))
	}
	return out
}

// maxColoured is the longest code, in bytes, that gets colours. Each token is
// an element on the page, and a block of some ten thousand of them is slow to
// open.
const maxColoured = 32 << 10

// maxColouring ends the colouring of code a lexer is slow on.
const maxColouring = 200 * time.Millisecond

func codeColours(language, code string) []model.CodeColour {
	lexer := lexers.Get(language)
	if lexer == nil || len(code) > maxColoured {
		return nil
	}
	// The default options would make a line break of \r\n one character
	next, err := chroma.Coalesce(lexer).Tokenise(&chroma.TokeniseOptions{State: "root"}, code)
	if err != nil {
		return nil
	}
	var out []model.CodeColour
	start := time.Now()
	at, bytes := 0, 0
	for token := next(); token != chroma.EOF; token = next() {
		if time.Since(start) > maxColouring {
			return nil
		}
		// Some lexers end the code with a line break of their own
		value := token.Value[:min(len(token.Value), len(code)-bytes)]
		bytes += len(value)
		end := at
		for _, r := range value {
			end += utf16.RuneLen(r)
		}
		if hasColour(token.Type) && end > at {
			out = append(out, model.CodeColour{Class: chroma.StandardTypes[token.Type], Start: at, End: end})
		}
		at = end
	}
	return out
}

// hasColour says whether the app's stylesheet has a colour for a kind of token
// (web/app/src/index.css). Names and punctuation are most of any code, and
// plain.
func hasColour(t chroma.TokenType) bool {
	switch t {
	case chroma.NameBuiltin, chroma.NameBuiltinPseudo, chroma.NameClass, chroma.NameException, chroma.NameConstant, chroma.NameAttribute, chroma.NameNamespace,
		chroma.NameFunction, chroma.NameFunctionMagic, chroma.NameDecorator, chroma.NameTag,
		chroma.GenericInserted, chroma.GenericDeleted:
		return true
	}
	return t.InCategory(chroma.Keyword) || t.InCategory(chroma.Comment) || t.InCategory(chroma.Literal)
}
