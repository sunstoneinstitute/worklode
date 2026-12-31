// sessionwrite.go holds the checks that a browser's write came from this
// server's own pages, and from a page of the person who is signed in. The
// session cookie is already SameSite=Lax; these are the second lock, and the
// one that still holds in a deployment with no login provider, where there is
// no cookie to withhold (WL-REQ-1338, WL-REQ-1770).
package api

import (
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// pageHeaderName and pageHeaderValue are the header the web app sends on every
// write (WL-REQ-1770). An HTML form cannot set it, and a cross-origin script
// that tries triggers a preflight this server never answers.
const (
	pageHeaderName  = "X-Requested-With"
	pageHeaderValue = "lode-web"
)

// pageActorHeader is the header in which the web app names, percent-encoded,
// the actor its page was loaded for. It never says who acts (WL-REQ-1338): it
// only stops a request of one person's page from being made as another, who has
// since signed in in the same browser.
const pageActorHeader = "X-Lode-Actor"

// sameOriginForm reports whether a state-changing form submission came from
// this server's own pages (the MCP consent page's). Sec-Fetch-Site is authoritative where the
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
	if r.Header.Get(pageHeaderName) != pageHeaderValue {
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

// pageActorSignedIn refuses a request whose page was loaded for somebody else
// than the session is for now, reads included: a page shows and sends only what
// is its own reader's. The header is optional, so a client that does not send it
// is not checked. The answer is a 401, because the session that the page knew
// has ended. It writes the refusal itself and returns false; the caller then
// returns.
func (s *server) pageActorSignedIn(w http.ResponseWriter, r *http.Request, sub Subject) bool {
	named := r.Header.Get(pageActorHeader)
	if named == "" || sub.Via != authSession {
		return true
	}
	if actor, err := url.PathUnescape(named); err == nil && actor == sub.ActorID {
		return true
	}
	s.observeAPISessionRequest("refused_actor")
	writeErr(w, http.StatusUnauthorized, "somebody else is signed in now")
	return false
}
