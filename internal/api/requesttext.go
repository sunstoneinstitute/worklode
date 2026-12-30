package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// What a request may say and Postgres cannot store: a NUL character in any
// text or jsonb column, and, from a URL or a form, bytes that are not UTF-8
// (encoding/json replaces those in a body). Both are refused where the request
// is read, so that no handler has to think of them and none answers 500.

// nulError names the part of a request that holds a NUL character.
type nulError struct{ where string }

func (e *nulError) Error() string {
	return e.where + " holds a NUL character (\\u0000), which cannot be stored; remove it"
}

// readBody reads the whole of a JSON request body, at most limit bytes. Write
// its error with writeBodyErr.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	if where := nulInJSON(raw); where != "" {
		return nil, &nulError{where}
	}
	return raw, nil
}

// nulInJSON says where in raw a string holds a NUL character, as the path of
// keys to it ("on.actor"), or "" when none does. It reads the raw text, because
// decoding loses what the target type has no field for and which key held it.
// Whether raw is JSON at all is for the decoder to say.
func nulInJSON(raw []byte) string {
	if !bytes.Contains(raw, []byte(`\u0000`)) && bytes.IndexByte(raw, 0) < 0 {
		return ""
	}
	type container struct {
		object bool
		key    string // of the value being read, in an object
	}
	var open []container
	path := func() string {
		var keys []string
		for _, c := range open {
			if c.key != "" {
				keys = append(keys, c.key)
			}
		}
		if len(keys) == 0 {
			return "the body"
		}
		return strings.Join(keys, ".")
	}
	atKey := false // the next string is a key
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '{', '[':
			atKey = raw[i] == '{'
			open = append(open, container{object: atKey})
		case '}', ']':
			atKey = false
			open = open[:max(len(open)-1, 0)]
		case ',':
			atKey = len(open) > 0 && open[len(open)-1].object
		case '"':
			start, nul := i, false
			for i++; i < len(raw) && raw[i] != '"'; i++ {
				nul = nul || raw[i] == 0 || bytes.HasPrefix(raw[i:], []byte(`\u0000`))
				if raw[i] == '\\' {
					i++ // whatever is escaped, a quote or a backslash too
				}
			}
			if atKey {
				open[len(open)-1].key = ""
			}
			if nul && atKey {
				return "a key in " + path()
			}
			if nul {
				return path()
			}
			if atKey && i < len(raw) {
				_ = json.Unmarshal(raw[start:i+1], &open[len(open)-1].key)
				atKey = false
			}
		}
	}
	return ""
}

// unstorable says what is wrong with s as a text to store, "" for nothing.
func unstorable(s string) string {
	switch {
	case strings.IndexByte(s, 0) >= 0:
		return "holds a NUL character, which cannot be stored; remove it"
	case !utf8.ValidString(s):
		return "is not valid UTF-8"
	}
	return ""
}

// unstorableValue is unstorable for the values of a query string or a form,
// naming the first at fault.
func unstorableValue(vs url.Values) string {
	for _, name := range slices.Sorted(maps.Keys(vs)) {
		for _, v := range vs[name] {
			if why := unstorable(v); why != "" {
				return name + " " + why
			}
		}
	}
	return ""
}

// storableURL answers 422 through refuse for a path or a query string that
// could not be looked up in the database.
func storableURL(refuse func(http.ResponseWriter, int, string), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		why := unstorableValue(r.URL.Query())
		if bad := unstorable(r.URL.Path); bad != "" {
			why = "the path " + bad
		}
		if why != "" {
			refuse(w, http.StatusUnprocessableEntity, why)
			return
		}
		next(w, r)
	}
}
