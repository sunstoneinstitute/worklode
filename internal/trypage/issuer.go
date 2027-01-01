//go:build js && wasm && trypage

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// The in-page login provider. It stands where Keycloak stands: the server
// runs its own code flow against it, with PKCE, a signed ID token and the
// session cookie, and has no idea that anyone can be anyone here.
const (
	issuerHost     = "login.page.invalid"
	issuerURL      = "https://" + issuerHost
	issuerClientID = "worklode"
	issuerKeyID    = "page"
)

// persona is one person the visitor can be.
type persona struct {
	Username string   `json:"username"`
	Name     string   `json:"name"`
	Groups   []string `json:"groups"`
}

type issuer struct {
	key      *ecdsa.PrivateKey
	redirect string // the only redirect_uri accepted
	personas map[string]persona

	mu    sync.Mutex
	codes map[string]grant
}

type grant struct {
	persona   persona
	challenge string
	expires   time.Time
}

func newIssuer(ps []persona, origin string) (*issuer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	iss := &issuer{key: key, redirect: origin + "/auth/callback", personas: map[string]persona{}, codes: map[string]grant{}}
	for _, p := range ps {
		iss.personas[p.Username] = p
	}
	return iss, nil
}

func (i *issuer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{
			"issuer":                                issuerURL,
			"authorization_endpoint":                issuerURL + "/authorize",
			"token_endpoint":                        issuerURL + "/token",
			"jwks_uri":                              issuerURL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"ES256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &i.key.PublicKey, KeyID: issuerKeyID, Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /authorize", i.authorize)
	mux.HandleFunc("POST /token", i.token)
	return mux
}

// authorize issues a code for ?login_hint=<username>, the persona the visitor
// picked on the page.
func (i *issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, ok := i.personas[q.Get("login_hint")]
	if !ok || q.Get("client_id") != issuerClientID || q.Get("redirect_uri") != i.redirect || q.Get("code_challenge_method") != "S256" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := randomHex(16)
	i.mu.Lock()
	i.codes[code] = grant{persona: p, challenge: q.Get("code_challenge"), expires: time.Now().Add(time.Minute)}
	i.mu.Unlock()
	http.Redirect(w, r, i.redirect+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
}

func (i *issuer) token(w http.ResponseWriter, r *http.Request) {
	code := r.PostFormValue("code")
	i.mu.Lock()
	g, ok := i.codes[code]
	delete(i.codes, code)
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !ok || time.Now().After(g.expires) || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	idToken, err := i.sign(g.persona)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	answer(w, map[string]any{"access_token": randomHex(16), "token_type": "Bearer", "expires_in": 60, "id_token": idToken})
}

func (i *issuer) sign(p persona) (string, error) {
	now := time.Now()
	payload, err := json.Marshal(map[string]any{
		"iss": issuerURL, "aud": issuerClientID, "sub": p.Username,
		"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(),
		"preferred_username": p.Username, "name": p.Name,
		"email": p.Username + "@example.org", "groups": append([]string{"user"}, p.Groups...),
	})
	if err != nil {
		return "", err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: i.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", issuerKeyID))
	if err != nil {
		return "", err
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return obj.CompactSerialize()
}

// RoundTrip answers the server's outbound calls to the issuer and refuses
// every other host: this server has no network.
func (i *issuer) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != issuerHost {
		return nil, fmt.Errorf("trypage: no network here, refused %s", r.URL.Redacted())
	}
	req := r.Clone(r.Context())
	req.Host, req.RequestURI = issuerHost, r.URL.RequestURI()
	if req.Body == nil {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	i.handler().ServeHTTP(rec, req)
	return rec.Result(), nil
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return strings.ToLower(hex.EncodeToString(b))
}
