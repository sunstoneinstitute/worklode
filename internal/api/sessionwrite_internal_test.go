package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSessionWriteAllowed: a browser session's write is admitted only from the
// web app itself (WL-REQ-1338, WL-REQ-1770). Each refusal is JSON, so a
// navigation never renders one as a page.
func TestSessionWriteAllowed(t *testing.T) {
	t.Parallel()
	s := &server{log: slog.Default(), cfg: Config{PublicURL: "https://worklode.test"}}
	for _, tc := range []struct {
		name          string
		header, value string // one change to the app's own request; "" removes the header
		drop          string
		want          int
		msg           string
	}{
		{"the app's own request", "", "", "", http.StatusOK, ""},
		{"cross-site", "Sec-Fetch-Site", "cross-site", "", http.StatusForbidden, "cross-site request refused"},
		{"same-site", "Sec-Fetch-Site", "same-site", "", http.StatusForbidden, "cross-site request refused"},
		// Stricter than sameOriginForm: a fetch is never a typed address.
		{"Sec-Fetch-Site none", "Sec-Fetch-Site", "none", "", http.StatusForbidden, "cross-site request refused"},
		{"another Origin and no Sec-Fetch-Site", "Origin", "https://evil.example", "Sec-Fetch-Site", http.StatusForbidden, "cross-site request refused"},
		{"LODE_PUBLIC_URL's Origin and no Sec-Fetch-Site", "Origin", "https://worklode.test", "Sec-Fetch-Site", http.StatusOK, ""},
		{"no page header", "X-Requested-With", "", "", http.StatusForbidden, "missing page header"},
		{"another page header", "X-Requested-With", "XMLHttpRequest", "", http.StatusForbidden, "missing page header"},
		// The old interface's own scripts, still open in somebody's tab.
		{"the old interface's header", "X-Requested-With", "lode-cockpit", "", http.StatusForbidden, "missing page header"},
		{"a form's body", "Content-Type", "application/x-www-form-urlencoded", "", http.StatusUnsupportedMediaType, "application/json"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "lode-web")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		req.Header.Del(tc.drop)
		rr := httptest.NewRecorder()
		ok := s.sessionWriteAllowed(rr, req)
		if ok != (tc.want == http.StatusOK) || rr.Code != tc.want || !strings.Contains(rr.Body.String(), tc.msg) {
			t.Errorf("%s: admitted = %v, %d %s; want %d %q", tc.name, ok, rr.Code, rr.Body, tc.want, tc.msg)
		}
		if ct := rr.Header().Get("Content-Type"); !ok && ct != "application/json" {
			t.Errorf("%s: Content-Type = %q, want application/json", tc.name, ct)
		}
	}
}
