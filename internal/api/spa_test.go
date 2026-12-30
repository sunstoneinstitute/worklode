package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestSPAShellAndAssets checks a spaRoutes path answers index.html, /static/
// serves the build output immutable with a 404 for a missing file
// (WL-REQ-1304), and /assets/ stays the templ cockpit's.
func TestSPAShellAndAssets(t *testing.T) {
	h, _, err := NewServer(store.OpenTestStore(t), Config{WebOpen: true, WebAppForTest: fstest.MapFS{
		"index.html":           {Data: []byte("<div id=root></div>")},
		"static/app-abc123.js": {Data: []byte("console.log(1)")},
	}})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	rec := get("/projects")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("shell: %d %v", rec.Code, rec.Header())
	}
	rec = get("/static/app-abc123.js")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get("/static/missing.js"); rec.Code != 404 {
		t.Fatalf("missing asset = %d, want 404", rec.Code)
	}
	rec = get("/assets/app.css")
	if ct := rec.Header().Get("Content-Type"); rec.Code != 200 || !strings.HasPrefix(ct, "text/css") {
		t.Fatalf("cockpit asset: %d %q", rec.Code, ct)
	}
}

// TestSPAStyleHashesMatchApp checks spaStyleHashes against the checked-in
// web/app/src/style-hashes.json, which a Vitest test checks against the
// stylesheets the libraries inject.
func TestSPAStyleHashesMatchApp(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "app", "src", "style-hashes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fromApp []string
	if err := json.Unmarshal(raw, &fromApp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fromApp, spaStyleHashes) {
		t.Fatalf("web/app/src/style-hashes.json = %v, spaStyleHashes = %v: change both", fromApp, spaStyleHashes)
	}
}

// TestSPAStylePolicy checks the shell's policy is the server's plus
// spaStyleHashes, and the server's own names no hash (WL-REQ-1304).
func TestSPAStylePolicy(t *testing.T) {
	h, _, err := NewServer(store.OpenTestStore(t), Config{WebOpen: true, WebAppForTest: fstest.MapFS{
		"index.html": {Data: []byte("<div id=root></div>")},
	}})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	policy := func(path string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d", path, rec.Code)
		}
		return rec.Header().Get("Content-Security-Policy")
	}
	cockpit := (&server{}).contentSecurityPolicy()
	if !strings.Contains(cockpit, "; style-src 'self'; ") {
		t.Fatalf("base policy = %q, want style-src 'self' alone", cockpit)
	}
	hashes := "'" + strings.Join(spaStyleHashes, "' '") + "'"
	want := strings.Replace(cockpit, "style-src 'self'", "style-src 'self' "+hashes, 1)
	for _, path := range []string{"/projects", "/projects/web/spec/89/edit"} {
		if got := policy(path); got != want {
			t.Errorf("%s policy = %q, want %q", path, got, want)
		}
	}
}

// TestSPAEditRoutes checks both body editor routes answer the SPA shell,
// /edit under a document or task kind through the canonical route
// (spaViaCanonical), and that a version path still reaches the cockpit.
func TestSPAEditRoutes(t *testing.T) {
	h, _, err := NewServer(store.OpenTestStore(t), Config{WebOpen: true, WebAppForTest: fstest.MapFS{
		"index.html": {Data: []byte("<div id=root></div>")},
	}})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	for _, path := range []string{"/projects/web/spec/89/edit", "/projects/web/feature/9/edit", "/projects/web/rule/7/edit"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "id=root") {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/web/spec/89/2", nil))
	if strings.Contains(rec.Body.String(), "id=root") {
		t.Errorf("version path served the SPA shell")
	}
}
