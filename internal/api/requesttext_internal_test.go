package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestNULInJSON(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		`{"title": "a"}`:                                "",
		`{"title": "a\u0000b"}`:                         "title",
		"{\"title\": \"a\x00b\"}":                       "title",
		`{"title": "write \\u0000"}`:                    "",
		`{"title": "write \\\u0000"}`:                   "title",
		`{"title": "a\\\\u0000"}`:                       "",
		`{"title": "\"\u0000"}`:                         "title",
		`{"title": "\\", "body": "\\u0000"}`:            "",
		`{"title": "a", "body": "\u0000"}`:              "body",
		`{"on": {"to": "x"}, "tail": "\u0000"}`:         "tail",
		`{"deliverables": ["manual", "\u0000"]}`:        "deliverables",
		`{"a": [{"b": 1}, {"on": {"actor":"\u0000"}}]}`: "a.on.actor",
		`{"a": {"\u0000": 1}}`:                          "a key in a",
		`{"\u0000": 1}`:                                 "a key in the body",
		`{"a\u0062c": "\u0000"}`:                        "abc",
		`["x", "\u0000"]`:                               "the body",
		`"\u0000"`:                                      "the body",
		// Not JSON: the decoder's to refuse, without a panic here.
		"\x00":           "",
		`}],"\u0000`:     "the body",
		`{"a": "\u0000\`: "a",
		`{"\u0000`:       "a key in the body",
	} {
		if got := nulInJSON([]byte(raw)); got != want {
			t.Errorf("nulInJSON(%q) = %q, want %q", raw, got, want)
		}
	}
}

var wildcardRE = regexp.MustCompile(`\{[^{}$]+\}`)

// TestNoRouteTakesUnstorableText sends every route a NUL character and bytes
// that are not UTF-8, in each path segment, in the query string and in a body.
// None may get as far as the database, which would answer 500.
func TestNoRouteTakesUnstorableText(t *testing.T) {
	t.Parallel()
	st := store.OpenTestStore(t)
	if err := st.CreateActor(t.Context(), "root", "human", "Root", true); err != nil {
		t.Fatal(err)
	}
	token, err := st.CreateToken(t.Context(), "root", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := NewServer(st, Config{WebOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, target, body string) *httptest.ResponseRecorder {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		// A route that streams must fail here and not run on.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, method, target, rd)
		req.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(target, "/api/") {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	bodies, named := 0, 0
	for pattern, g := range routeGuards {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			method, path = http.MethodGet, pattern
		}
		if path == "/mcp" {
			continue // its tools call the routes below
		}
		path = strings.ReplaceAll(path, "{$}", "")
		plain := wildcardRE.ReplaceAllString(path, "1")
		refused := func(what, target string) {
			t.Helper()
			rr := do(method, target, "")
			if rr.Code >= 500 && rr.Code != http.StatusServiceUnavailable && rr.Code != http.StatusNotImplemented ||
				g.perm != permPublic && rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s with %s = %d %.200s", pattern, what, rr.Code, rr.Body)
			}
		}
		for _, bad := range []string{"a%00b", "a%ffb"} {
			for _, at := range wildcardRE.FindAllStringIndex(path, -1) {
				one := func(s string) string { return wildcardRE.ReplaceAllString(s, "1") }
				refused("a path of "+bad, one(path[:at[0]])+bad+one(path[at[1]:]))
			}
			refused("a query of "+bad, plain+"?q="+bad)
		}
		if doc, ok := routeDocs[pattern]; !ok || doc.request == nil {
			continue
		}
		bodies++
		rr := do(method, plain, `{"x": ["a\u0000b"]}`)
		switch {
		case strings.Contains(rr.Body.String(), "x holds a NUL character") && rr.Code == http.StatusUnprocessableEntity:
			named++
		case rr.Code == http.StatusNotFound, rr.Code == http.StatusNotImplemented, strings.Contains(rr.Body.String(), "must look like WL-REQ-12"):
			// It looks for the thing in its path before it reads the body.
		default:
			t.Errorf("%s with a NUL in its body = %d %.200s", pattern, rr.Code, rr.Body)
		}
	}
	if named < bodies*3/4 {
		t.Errorf("only %d of %d routes with a body named the NUL", named, bodies)
	}
}

func TestUnstorableValueNamesTheField(t *testing.T) {
	t.Parallel()
	got := unstorableValue(url.Values{"name": {"fine"}, "note": {"a", "b\x00"}, "zip": {"\xff"}})
	if !strings.HasPrefix(got, "note holds a NUL character") {
		t.Errorf("unstorableValue = %q", got)
	}
	if got := unstorable("\xff"); got != "is not valid UTF-8" {
		t.Errorf("unstorable = %q", got)
	}
	if slices.ContainsFunc([]string{"", "ü", "\u2028", `\u0000`}, func(s string) bool { return unstorable(s) != "" }) {
		t.Error("ordinary text refused")
	}
}
