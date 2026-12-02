// The MarkdownInput component's preview endpoint (WL-299).

package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestPreviewRendersSanitizedMarkdown pins that POST /preview is the same
// pipeline a stored body renders through: markdown becomes HTML, and markup
// the sanitizer strips from stored bodies is stripped here too.
func TestPreviewRendersSanitizedMarkdown(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	rr := doForm(t, h, "/preview",
		url.Values{"body": {"**bold** text\n\n<script>alert(1)</script>"}}, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "<strong>bold</strong>") {
		t.Errorf("preview did not render markdown: %q", body)
	}
	if strings.Contains(body, "<script") {
		t.Errorf("preview leaked a script tag: %q", body)
	}

	// Cross-origin is refused like every state-shaped web POST.
	rr = doForm(t, h, "/preview", url.Values{"body": {"x"}},
		map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-origin preview status = %d, want 403", rr.Code)
	}
}
