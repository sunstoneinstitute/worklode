// oidcweb.go gates the read-only web UI behind Keycloak, worklode's sole
// interactive login provider (WL-RULE-46):
//   - webGuard (authz.go) wraps each web page and, when unauthenticated,
//     302s to loginTarget (/auth/login). It is a passthrough only when OIDC
//     is unconfigured (the UI stays open, as in v1).
//   - GET /auth/login starts an auth-code + PKCE flow: it sets a signed
//     oauth-state cookie and redirects to Keycloak's authorize URL.
//   - GET /auth/callback redeems the code, verifies the ID token, provisions
//     the actor (shared provisionActor), sets the session cookie, and 302s to
//     the originally requested page.
//
// No server-side session state; cookies expire (no logout endpoint).
package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
)

// oidcScopes are requested on every login. The client-roles-as-groups mapper
// adds the groups claim without an extra scope.
var oidcScopes = []string{"openid", "profile"}

// randToken returns 16 random bytes as hex, for the CSRF state value.
func randToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// safeNext returns next only if it is a safe same-origin path (single leading
// slash, not a "//" scheme-relative URL, no backslash); otherwise "/". Guards
// the ?next parameter against open redirects.
func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}
	return next
}

// callbackURL is the web redirect URI: /auth/callback on LODE_PUBLIC_URL,
// never a raw Host header (WL-REQ-1308).
func (s *server) callbackURL() string {
	return strings.TrimRight(s.cfg.PublicURL, "/") + "/auth/callback"
}

// loginTarget returns where webGuard sends unauthenticated users. Keycloak is
// worklode's only interactive login provider (WL-RULE-46); the dormant
// GitHub App OAuth client (s.gh, WL-REQ-64) never affects this.
func (s *server) loginTarget(next string) string {
	return "/auth/login?next=" + url.QueryEscape(next)
}

// authLogin handles GET /auth/login: begin the auth-code + PKCE flow. A plain
// login abandons any CLI or MCP login in flight, so it clears both intent
// cookies (WL-REQ-1835).
func (s *server) authLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		webErr(w, http.StatusNotFound, "not found")
		return
	}
	clearAuthCookie(w, cliCookieName)
	clearAuthCookie(w, mcpCookieName)
	s.startLogin(w, r, safeNext(r.URL.Query().Get("next")), "")
}

// startLogin sets the signed oauth-state cookie and redirects to Keycloak.
// nonce is empty for a plain login; an intent's starter passes the nonce its
// intent cookie carries, which finishLogin compares (WL-REQ-1835).
func (s *server) startLogin(w http.ResponseWriter, r *http.Request, next, nonce string) {
	state, err := randToken()
	if err != nil {
		s.log.Error("generate login state", "err", err)
		webErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	verifier := oauth2.GenerateVerifier()

	setAuthCookie(w, oauthCookieName, "/auth/",
		signOAuthState(s.cfg.SessionSecret, oauthState{State: state, Verifier: verifier, Next: next, Nonce: nonce, Exp: s.now().Add(oauthStateMaxAge).Unix()}),
		oauthStateMaxAge)

	cfg := s.oidc.OAuth2Config(s.callbackURL(), oidcScopes)
	http.Redirect(w, r, cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

// loginExpired answers a callback that belongs to no login this browser has
// under way. The reason is logged and not shown: the person does the same thing
// about each.
func (s *server) loginExpired(w http.ResponseWriter, reason string) {
	s.log.Info("login callback refused", "reason", reason)
	loginErr(w, http.StatusBadRequest,
		"this sign-in expired, or it was started in another browser. If you came from a terminal or an app, start again there")
}

// authCallback handles GET /auth/callback: finish the flow and set the session.
func (s *server) authCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		webErr(w, http.StatusNotFound, "not found")
		return
	}

	c, err := r.Cookie(oauthCookieName)
	if err != nil {
		s.loginExpired(w, "no state cookie")
		return
	}
	st, ok := verifyOAuthState(s.cfg.SessionSecret, c.Value, s.st.Now())
	if !ok {
		s.loginExpired(w, "state cookie invalid or expired")
		return
	}
	if r.URL.Query().Get("state") != st.State {
		s.loginExpired(w, "state mismatch")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		loginErr(w, http.StatusBadRequest, "the login provider did not sign you in")
		return
	}

	cfg := s.oidc.OAuth2Config(s.callbackURL(), oidcScopes)
	tok, err := cfg.Exchange(r.Context(), code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		s.log.Error("oidc code exchange", "err", err)
		loginErr(w, http.StatusBadGateway, "the login provider could not confirm who you are")
		return
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok || rawID == "" {
		loginErr(w, http.StatusBadGateway, "the login provider sent no id token")
		return
	}
	claims, err := s.oidc.Verify(r.Context(), rawID)
	if err != nil {
		s.log.Error("oidc id token verify", "err", err)
		loginErr(w, http.StatusUnauthorized, "the login provider sent an id token that is not valid")
		return
	}
	if claims.PreferredUsername == "" {
		loginErr(w, http.StatusUnauthorized, "the login provider sent an id token with no preferred_username")
		return
	}

	username, err := s.provisionActor(r.Context(), claims)
	if code, msg, refused := provisionRefusal(err); refused {
		loginErr(w, code, msg)
		return
	}
	if err != nil {
		s.webStoreErr(w, err)
		return
	}

	s.finishLogin(w, r, username, st)
}
