package meter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// value is one JSON value of a request. encoding/json would do for reading,
// but it takes the last of two equal keys and ignores their case; the provider
// may do otherwise, and then the meter would have checked another request
// than the one that is billed. parseJSON refuses what can be read two ways.
type value struct {
	kind byte // one of { [ " 0 t f n
	raw  []byte
	keys []string // of an object, in order
	vals []value  // of an object or an array
}

const (
	maxDepth  = 200
	maxValues = 1_000_000
)

var errJSON = errors.New("the body is not valid JSON")

type parser struct {
	in     []byte
	pos    int
	values int
}

func parseJSON(in []byte) (value, error) {
	if !utf8.Valid(in) {
		return value{}, fmt.Errorf("%w: it is not UTF-8", errJSON)
	}
	// Valid checks the grammar once, so the parser below only has to find
	// where things begin and end.
	if !json.Valid(in) {
		return value{}, errJSON
	}
	p := &parser{in: in}
	return p.value(0)
}

func (p *parser) space() {
	for p.pos < len(p.in) && (p.in[p.pos] == ' ' || p.in[p.pos] == '\t' || p.in[p.pos] == '\n' || p.in[p.pos] == '\r') {
		p.pos++
	}
}

func (p *parser) value(depth int) (value, error) {
	p.values++
	if depth > maxDepth || p.values > maxValues {
		return value{}, fmt.Errorf("%w: it has too many values", errJSON)
	}
	p.space()
	start := p.pos
	v := value{kind: p.in[start]}
	switch v.kind {
	case '{', '[':
		seen := map[string]bool{}
		p.pos++
		for {
			p.space()
			switch p.in[p.pos] {
			case '}', ']':
				p.pos++
				v.raw = p.in[start:p.pos]
				return v, nil
			case ',':
				p.pos++
				p.space()
			}
			if v.kind == '{' {
				key := value{kind: '"', raw: p.string()}.str()
				if seen[key] {
					return value{}, fmt.Errorf("%w: the key %q appears twice in one object", errJSON, clip(key))
				}
				seen[key] = true
				v.keys = append(v.keys, key)
				p.space()
				p.pos++ // the colon
			}
			item, err := p.value(depth + 1)
			if err != nil {
				return value{}, err
			}
			v.vals = append(v.vals, item)
		}
	case '"':
		v.raw = p.string()
		return v, nil
	case 't', 'f', 'n':
		p.pos += 4
		if v.kind == 'f' {
			p.pos++
		}
	default:
		v.kind = '0'
		for p.pos < len(p.in) && bytes.IndexByte([]byte("+-.0123456789eE"), p.in[p.pos]) >= 0 {
			p.pos++
		}
	}
	v.raw = p.in[start:p.pos]
	return v, nil
}

// string returns the string that starts here, quotes included.
func (p *parser) string() []byte {
	start := p.pos
	for p.pos++; p.in[p.pos] != '"'; p.pos++ {
		if p.in[p.pos] == '\\' {
			p.pos++
		}
	}
	p.pos++
	return p.in[start:p.pos]
}

func (v value) isNull() bool { return v.kind == 'n' || v.kind == 0 }

// str is the text of a string, and empty for anything else.
func (v value) str() string {
	if v.kind != '"' {
		return ""
	}
	var s string
	if json.Unmarshal(v.raw, &s) != nil {
		return ""
	}
	return s
}

// get returns an object's member. A missing one and null are the same.
func (v value) get(key string) value {
	for i, k := range v.keys {
		if k == key {
			return v.vals[i]
		}
	}
	return value{kind: 'n'}
}

// memberTokens is what the provider may add for each member of an object when
// it writes the request out for the model, for example the tags around a tool's
// parameter.
const memberTokens = 8

// tokens is a number that the value's tokens cannot exceed. Every token stands
// for at least one byte of text, so bytes bound tokens. Two things can make the
// text longer than it is here: Unicode normalisation, which turns some
// characters into many, and a number with an exponent that is written out.
func (v value) tokens() int64 {
	switch v.kind {
	case '{', '[':
		n := int64(2)
		for i, item := range v.vals {
			n += item.tokens() + 1
			if v.kind == '{' {
				n += textTokens([]byte(v.keys[i])) + 3 + memberTokens
			}
		}
		return n
	case '"':
		if plainASCII(v.raw) {
			return int64(len(v.raw))
		}
		return max(int64(len(v.raw)), textTokens([]byte(v.str()))+2)
	case '0':
		return max(int64(len(v.raw)), 24)
	}
	return int64(len(v.raw))
}

func textTokens(text []byte) int64 {
	n := len(text)
	if !plainASCII(text) {
		n = max(n, len(norm.NFKC.Bytes(text)), len(norm.NFKD.Bytes(text)))
	}
	return int64(n)
}

// plainASCII reports whether text holds no character outside ASCII, written
// out or as a \u escape.
func plainASCII(text []byte) bool {
	for i, c := range text {
		if c >= utf8.RuneSelf || c == '\\' && i+1 < len(text) && text[i+1] == 'u' {
			return false
		}
	}
	return true
}
