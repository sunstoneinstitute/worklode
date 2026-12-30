package api

// loginpages.go holds the pages lode-server writes itself, outside the web
// app: the one-time code of a manual `lode login` (WL-REQ-58), the consent
// page of an MCP login (WL-REQ-1838) and the error page. A person meets them
// in the middle of a login, so they hold their answer in the page and never in
// a JSON API, they load nothing but the app's font, and they work with scripts
// off.

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/webapp"
)

//go:embed loginpages
var loginPageFiles embed.FS

var (
	loginCSS    = loginFont(webapp.FS()) + mustReadLoginPage("page.css")
	loginCopyJS = mustReadLoginPage("copy.js")

	loginPages = template.Must(template.New("").Funcs(template.FuncMap{
		"css":    func() template.CSS { return template.CSS(loginCSS) },
		"copyJS": func() template.JS { return template.JS(loginCopyJS) },
	}).ParseFS(loginPageFiles, "loginpages/page.html"))

	// loginCSP lets a page load its own style element and the font, and
	// nothing else.
	loginCSP = "default-src 'none'; style-src " + cspHash(loginCSS) + "; font-src 'self'; " +
		"base-uri 'none'; frame-ancestors 'none'"
)

func mustReadLoginPage(name string) string {
	b, err := loginPageFiles.ReadFile("loginpages/" + name)
	if err != nil {
		panic(err) // embedded, so a missing file is a broken build
	}
	return string(b)
}

// loginFont declares the web app's font from its build, or "" when the binary
// embeds no build: the pages then use the system's font.
func loginFont(dist fs.FS) string {
	names, _ := fs.Glob(dist, "static/dm-sans-latin-wght-normal-*.woff2")
	if len(names) == 0 {
		return ""
	}
	return `@font-face{font-family:"DM Sans Variable";src:url("/` + names[0] +
		`") format("woff2-variations");font-weight:100 1000;font-display:swap}` + "\n"
}

// cspHash is the source expression that allows the inline element holding
// exactly text.
func cspHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// renderLoginPage writes one page of page.html. Nothing may store it: the code
// page holds a live credential, and an error may end tomorrow.
func renderLoginPage(w http.ResponseWriter, status int, name, csp string, view any) {
	var b bytes.Buffer
	if err := loginPages.ExecuteTemplate(&b, name, view); err != nil {
		slog.Error("render page", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// renderCLICode shows the one-time code for the user to copy back into their
// terminal, ending a manual-mode login (WL-REQ-58). Only the code reaches the page:
// the 30-day token it redeems for is minted later, at /auth/cli/token, and
// never leaves the CLI process.
func renderCLICode(w http.ResponseWriter, actorID, code string) {
	renderLoginPage(w, http.StatusOK, "code",
		loginCSP+"; form-action 'none'; script-src "+cspHash(loginCopyJS),
		struct{ Title, ActorID, Code, ExpiresIn string }{
			"worklode: finish signing in", actorID, code, humanizeDuration(cliCodeTTL),
		})
}

// renderConsent asks the signed-in user to Allow or Deny an MCP client before
// any authorization code exists (WL-RULE-1837).
//
// The policy names no form-action on purpose. A browser applies it to every
// redirect a form post leads to, and both answers redirect to the client, which
// may redirect again: "form-action 'self'" would stop Allow and Deny.
func renderConsent(w http.ResponseWriter, actorID, destination, consentID string) {
	renderLoginPage(w, http.StatusOK, "consent", loginCSP,
		struct{ Title, ActorID, Destination, ConsentID, Action string }{
			"worklode: connect", actorID, destination, consentID, consentPath,
		})
}

// webErr answers a page request that cannot be served, with a way back into
// Worklode.
func webErr(w http.ResponseWriter, code int, msg string) {
	if msg == "not found" { // what most handlers say, and the heading says it
		msg = "there is nothing at this address"
	}
	renderErrorPage(w, code, webErrHeading(code), msg, "/", "Go to Worklode")
}

// webStoreErr maps a store error to an error page: 404 for ErrNotFound, else
// 500, which is logged and says nothing more (as mapStoreErr does for the JSON
// API).
func (s *server) webStoreErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	s.log.Error("internal error", "err", err)
	webErr(w, http.StatusInternalServerError, "internal error")
}

// loginErr is webErr for a login that did not finish. The person is signed
// out, or signed in as someone Worklode does not let in.
func loginErr(w http.ResponseWriter, code int, msg string) {
	renderErrorPage(w, code, "You are not signed in", msg, "/auth/login", "Sign in again")
}

func renderErrorPage(w http.ResponseWriter, code int, heading, msg, linkURL, linkText string) {
	renderLoginPage(w, code, "error", loginCSP+"; form-action 'none'",
		struct {
			Title, Heading, Message, LinkURL, LinkText string
			Status                                     int
		}{"worklode: " + strings.ToLower(heading), heading, sentence(msg), linkURL, linkText, code})
}

// sentence makes a page's sentence of an error message, which the JSON API
// words in lower case with no full stop. A leading identifier keeps its case.
func sentence(msg string) string {
	first, _, _ := strings.Cut(msg, " ")
	if msg == "" || strings.Contains(first, "_") {
		return msg
	}
	return strings.ToUpper(msg[:1]) + strings.TrimSuffix(msg[1:], ".") + "."
}

// webErrHeading says in plain words what a status means to the person who
// opened the page.
func webErrHeading(code int) string {
	switch code {
	case http.StatusNotFound:
		return "Page not found"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "You cannot do this"
	case http.StatusServiceUnavailable:
		return "Worklode is not available"
	}
	if code >= http.StatusInternalServerError {
		return "Something went wrong"
	}
	return "That did not work"
}
