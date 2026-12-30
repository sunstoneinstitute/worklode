// webform.go holds the page renderer, the same-origin guard a form
// submission goes through (sameOriginForm), and the gate for the web app's
// writes (sessionWriteAllowed).
package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// maxWebForm caps a web form submission at 256 KiB, small enough that an
// unauthenticated open deployment cannot be made to buffer megabytes per
// request.
const maxWebForm = 256 << 10

// sameOriginForm reports whether a state-changing form submission came from
// this application's own pages. Sec-Fetch-Site is authoritative where the
// browser sends it ("none" is a direct navigation, which a form POST is not,
// but curl and the e2e harness send neither header and must still work);
// otherwise an Origin, if present, must match the request host or
// LODE_PUBLIC_URL's.
func (s *server) sameOriginForm(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "same-site", "cross-site":
		return false
	}
	return s.originAllowed(r)
}

// originAllowed is the Sec-Fetch-Site-less half of the origin check, shared
// by the form guard and the JSON one: an Origin, if present, must match the
// request host or LODE_PUBLIC_URL's (WL-REQ-1308). No Origin at
// all passes — curl and the e2e harness send neither header.
func (s *server) originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if s.cfg.PublicURL != "" {
		if pub, err := url.Parse(s.cfg.PublicURL); err == nil && pub.Host != "" && strings.EqualFold(u.Host, pub.Host) {
			return true
		}
	}
	return false
}

// --- page-script writes (WL-REQ-1338) -----------------------------------

// maxJSONPost caps a page-script write body at 64 KiB. These bodies name
// documents and plans; nothing legitimate approaches the cap.
const maxJSONPost = 64 << 10

// pageHeaderName and sessionPageHeaderValue are the custom header the web app
// sends on every write (WL-REQ-1770). An HTML form cannot set it, and a
// cross-origin script that tries triggers a preflight this server never
// answers, so it is a lock independent of the session cookie and of the origin
// check.
const (
	pageHeaderName         = "X-Requested-With"
	sessionPageHeaderValue = "lode-web"
)

// sameOriginFetch is sameOriginForm's strict twin for script-issued writes
// (WL-REQ-1338 rule 2): where the form guard accepts Sec-Fetch-Site: none
// because a person may submit a form from a bookmark, a fetch has no such
// case — "none" is a user-typed navigation, which a fetch never is.
func (s *server) sameOriginFetch(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	return s.originAllowed(r)
}

// sessionWriteAllowed is apiGuard's CSRF gate for a non-bearer subject on a
// state-changing /api/v1 request (WL-REQ-1770): same origin, the page
// header, and — when the request carries a body — a JSON content type. It
// writes the refusal itself and returns false; the caller then returns.
func (s *server) sessionWriteAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !s.sameOriginFetch(r) {
		s.observeAPISessionRequest("refused_origin")
		writeErr(w, http.StatusForbidden, "cross-site request refused")
		return false
	}
	if r.Header.Get(pageHeaderName) != sessionPageHeaderValue {
		s.observeAPISessionRequest("refused_header")
		writeErr(w, http.StatusForbidden, "missing page header")
		return false
	}
	hasBody := r.ContentLength != 0 || len(r.TransferEncoding) > 0
	if hasBody {
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			s.observeAPISessionRequest("refused_content_type")
			writeErr(w, http.StatusUnsupportedMediaType, "the body must be application/json")
			return false
		}
	}
	return true
}

// readActBody reads the JSON object an act posts into dst, which may be nil
// for a route that takes no fields and so may be sent no body. It returns what
// is wrong with the body, or "".
func readActBody(w http.ResponseWriter, r *http.Request, dst any) string {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONPost)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return "the body could not be read"
	}
	if dst == nil && len(raw) == 0 {
		return ""
	}
	// Read once into raw fields before decoding into dst, so a body naming
	// an actor is refused by the rule it breaks rather than as an unknown
	// field. Rule 6: the acting actor is the session's, never the body's.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "the body is not a JSON object"
	}
	if _, named := fields["actor"]; named {
		return "the actor is the session"
	}
	if dst != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst); err != nil {
			return "the body could not be read: " + err.Error()
		}
		if err := storableText(dst, "json"); err != nil {
			return err.Error()
		}
	}
	return ""
}
