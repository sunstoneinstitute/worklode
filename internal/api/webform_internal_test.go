package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestOriginAllowedRejectsUnknownHost checks an Origin matching neither the
// request host nor LODE_PUBLIC_URL is refused (WL-REQ-1308).
func TestOriginAllowedRejectsUnknownHost(t *testing.T) {
	t.Parallel()
	s := &server{cfg: Config{PublicURL: "https://worklode.test"}}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Host = "worklode.test"
	req.Header.Set("Origin", "https://evil.example")
	if s.originAllowed(req) {
		t.Error("originAllowed should reject an unrelated Origin")
	}
}
