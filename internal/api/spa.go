// spa.go serves the embedded SPA (WL-REQ-1304).
package api

import (
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/webapp"
)

// spaStyleHashes are the stylesheets the SPA's libraries inject at run time,
// which style-src 'self' alone would block (WL-REQ-1304).
// web/app/src/style-hashes.json carries the same list;
// TestSPAStyleHashesMatchApp fails when the two disagree.
var spaStyleHashes = []string{
	"sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=", // the empty string: sonner and BlockNote's placeholder plugin
	"sha256-StEaX+se6YS7pqjzrzMIA0KaX9zF/8zAhvQXZAe5epY=", // sonner
	"sha256-PlumsSlvJ7vvWzjqibGAYKq92O3y/4JTxWWsWJvyUYA=", // @tiptap/core
}

// spaFS returns the SPA's build output: Config.WebAppForTest when a test
// injected one, else webapp.FS().
func (s *server) spaFS() fs.FS {
	if s.cfg.WebAppForTest != nil {
		return s.cfg.WebAppForTest
	}
	return webapp.FS()
}

// registerSPA registers /static/, and every spaRoutes pattern to the SPA's
// shell (WL-REQ-1303).
func (s *server) registerSPA(r *router) {
	r.public("GET /static/", s.spaAssetHandler())
	for _, route := range spaRoutes {
		if spaViaCanonical[route] {
			continue
		}
		r.web("GET "+muxPattern(route), s.spaShell)
	}
}

// spaAssetHandler serves the content-hashed build output, immutable. A
// missing file is a 404, never index.html.
func (s *server) spaAssetHandler() http.Handler {
	assets, err := fs.Sub(s.spaFS(), "static")
	if err != nil {
		panic(err) // "static" is a valid path; Sub cannot fail
	}
	fileServer := http.StripPrefix("/static/", http.FileServer(http.FS(assets)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		fileServer.ServeHTTP(sw, r)
		if sw.status == http.StatusNotFound {
			s.observeSPA(spaAssetNotFound)
		} else {
			s.observeSPA(spaAsset)
		}
	})
}

// spaShell answers a spaRoutes path with index.html.
func (s *server) spaShell(w http.ResponseWriter, _ *http.Request) {
	s.serveSPAShell(w, spaPage)
}

// serveSPAShell writes index.html and records outcome.
func (s *server) serveSPAShell(w http.ResponseWriter, outcome string) {
	b, err := fs.ReadFile(s.spaFS(), "index.html")
	if err != nil {
		// dist/index.html is committed, so this is a broken build.
		s.log.Error("spa shell: index.html unreadable", "err", err)
		webErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.setWebHeaders(w)
	w.Header().Set("Content-Security-Policy", s.contentSecurityPolicy(spaStyleHashes...))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	w.Write(b)
	s.observeSPA(outcome)
}

// blobOrigin is the object-storage origin a /blob/{hash} redirect lands on,
// for the content security policy: a redirect target must match the source list by origin
// (paths are ignored on a redirect), so img-src/media-src have to name it.
// Empty when blob storage is unconfigured — a server with no blob storage
// serves no blob redirect, so there is nothing to allow.
func (s *server) blobOrigin() string {
	if s.cfg.BlobEndpoint == "" {
		return ""
	}
	u, err := url.Parse(s.cfg.BlobEndpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// contentSecurityPolicy is the policy every reply of the web app's surface
// carries (WL-REQ-1304). The sign-in pages have a stricter one of their own
// (loginCSP). Each directive is what the app loads:
//
//   - script-src and font-src 'self': the hashed files under /static/. The
//     app has no inline script.
//   - style-src 'self' plus styleHashes: only the app's shell passes any
//     (spaStyleHashes). An inline style attribute is refused.
//   - img-src/media-src: a body embeds /blob/{hash}, which redirects to
//     presigned object storage (blobOrigin).
//   - object-src/base-uri/frame-ancestors 'none': nothing here embeds a
//     plugin, sets a <base>, or is meant to be framed.
//
// default-src 'self' covers the rest (connect, worker, manifest, frame).
func (s *server) contentSecurityPolicy(styleHashes ...string) string {
	media := selfAnd(s.blobOrigin())
	styleSrc := "style-src 'self'"
	for _, h := range styleHashes {
		styleSrc += " '" + h + "'"
	}
	return strings.Join([]string{
		"default-src 'self'",
		"img-src " + media,
		"media-src " + media,
		"script-src 'self'",
		styleSrc,
		"font-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
		"form-action 'self'",
	}, "; ")
}

// setWebHeaders sets the content type and the Content-Security-Policy of a web
// reply. A write's JSON reply calls it too, for frame-ancestors 'none'
// (WL-REQ-1338), and overwrites the content type.
func (s *server) setWebHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", s.contentSecurityPolicy())
}

// selfAnd builds a source list of 'self' plus one optional origin, without
// the stray space an unconfigured origin would otherwise leave behind.
func selfAnd(origin string) string {
	if origin == "" {
		return "'self'"
	}
	return "'self' " + origin
}
