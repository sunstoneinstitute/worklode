package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/blobstore"
)

// getPage fetches a web page anonymously (newTestServerBlobs opts into
// WebOpen) and fails unless it renders.
func getPage(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := getCanonical(t, h, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, body %s", path, rec.Code, rec.Body)
	}
	return rec
}

// TestTaskPageCSPNamesTheBlobOrigin: GET /blob/{hash} redirects to presigned
// object storage, and a redirect target is matched against the source list by
// origin, so an embedded image loads only if the CSP names that origin.
func TestTaskPageCSPNamesTheBlobOrigin(t *testing.T) {
	t.Parallel()
	const origin = "https://hel1.your-objectstorage.com"
	st, h, token := newTestServerWithConfig(t, api.Config{
		WebOpen:          true,
		BlobStoreForTest: blobstore.NewFake(),
		// The path is deliberately present: only the origin belongs in a CSP.
		BlobEndpoint: origin + "/some/path",
	})
	createProject(t, st, "proj")
	created := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "shot", "priority": "medium", "kind": "bug",
	})

	csp := getPage(t, h, "/tasks/"+created["id"].(string)).Header().Get("Content-Security-Policy")
	for _, want := range []string{"img-src 'self' " + origin + ";", "media-src 'self' " + origin + ";"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP missing %q: %q", want, csp)
		}
	}
	if strings.Contains(csp, origin+"/some/path") {
		t.Errorf("CSP carries the endpoint path, not just its origin: %q", csp)
	}
}
