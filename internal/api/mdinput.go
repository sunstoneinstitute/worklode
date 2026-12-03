// The MarkdownInput component's endpoint (WL-299). POST /preview renders a
// draft through the same mdrender pipeline every stored body goes through, so
// the preview can never disagree with the page that renders the saved text.

package api

import (
	"io"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
)

// previewMarkdown handles POST /preview: the draft in the "body" form field
// comes back as the sanitized HTML fragment mdrender produces for stored
// task bodies. Same-origin only, like every state-shaped web POST — the
// render is cheap but not free, and the fragment is only meant for the
// cockpit's own component.
func (s *server) previewMarkdown(w http.ResponseWriter, r *http.Request) {
	if !s.sameOriginForm(r) {
		writeErr(w, http.StatusForbidden, "cross-origin form submission rejected")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebForm)
	if err := r.ParseForm(); err != nil {
		writeErr(w, http.StatusBadRequest, "malformed form body")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, string(mdrender.Body(s.projectKeys(r.Context(), ""), r.PostFormValue("body"))))
}
