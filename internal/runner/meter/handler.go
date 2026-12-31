package meter

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// handler answers the agents. a is the launch that the socket belongs to, or
// nil on TCP, where only the key tells.
type handler struct {
	m *Meter
	a *account
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect:
		if a := h.proxyCaller(w, r); a != nil {
			h.m.connect(w, r, a)
		}
	case r.URL.IsAbs():
		if a := h.proxyCaller(w, r); a != nil {
			h.m.plain(w, r, a)
		}
	case h.m.cfg.NoModel && strings.HasPrefix(r.URL.Path, "/v1/"):
		h.m.cfg.Metrics.refused(refusedPath)
		fail(w, http.StatusForbidden, "permission_error", "There is no model here. The agent's program runs outside of this sandbox.", final)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		if a := h.modelCaller(w, r); a != nil {
			h.m.messages(w, r, a)
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/count_tokens":
		if a := h.modelCaller(w, r); a != nil {
			h.m.countTokens(w, r, a)
		}
	case strings.HasPrefix(r.URL.Path, packagesPath) && h.a != nil:
		if a := h.proxyCaller(w, r); a != nil {
			h.m.packages.serve(w, r, a)
		}
	default:
		h.m.cfg.Metrics.refused(refusedPath)
		fail(w, http.StatusNotFound, "not_found_error", "The meter passes on model calls and token counts, and hands out packages on an agent's socket.", final)
	}
}

// modelCaller returns the launch that a call belongs to, or answers it. Every
// key in the request must be the key of the launch that the socket belongs to.
func (h *handler) modelCaller(w http.ResponseWriter, r *http.Request) *account {
	keys := r.Header.Values("X-Api-Key")
	for _, v := range r.Header.Values("Authorization") {
		scheme, token, _ := strings.Cut(v, " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		keys = append(keys, strings.TrimSpace(token))
	}
	a := h.a
	if a == nil && len(keys) > 0 {
		a = h.m.byKey(keys[0])
	}
	ok := a != nil && len(keys) > 0
	for _, key := range keys {
		ok = ok && a.matches(key)
	}
	if !ok {
		h.m.cfg.Metrics.refused(refusedKey)
		fail(w, http.StatusUnauthorized, "authentication_error", "The key is not this launch's key.", final)
		return nil
	}
	return a
}

// proxyCaller returns the launch that a proxy request belongs to, or answers
// it. A socket is proof enough; on TCP the key must be the proxy password. A
// password that is there must be right in both cases.
func (h *handler) proxyCaller(w http.ResponseWriter, r *http.Request) *account {
	var key string
	header := r.Header.Get("Proxy-Authorization")
	if scheme, coded, _ := strings.Cut(header, " "); strings.EqualFold(scheme, "Basic") {
		if plain, err := base64.StdEncoding.DecodeString(strings.TrimSpace(coded)); err == nil {
			_, key, _ = strings.Cut(string(plain), ":")
		}
	}
	a := h.a
	if a == nil {
		a = h.m.byKey(key)
	}
	if a == nil || header != "" && !a.matches(key) {
		h.m.cfg.Metrics.refused(refusedKey)
		w.Header().Set("Proxy-Authenticate", `Basic realm="worklode meter"`)
		http.Error(w, "The proxy password must be this launch's key.", http.StatusProxyAuthRequired)
		return nil
	}
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		h.m.cfg.Metrics.refused(refusedClosed)
		http.Error(w, "The launch has ended.", http.StatusForbidden)
		return nil
	}
	return a
}

// final marks an answer that a retry cannot change. Claude Code obeys the
// header that it becomes, also when it is told to retry for as long as it takes.
const final = -1

// fail answers in the provider's error format. retryAfter is final or a number
// of seconds.
func fail(w http.ResponseWriter, status int, kind, message string, retryAfter int) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if retryAfter == final {
		h.Set("X-Should-Retry", "false")
	} else {
		h.Set("X-Should-Retry", "true")
		h.Set("Retry-After", strconv.Itoa(retryAfter))
	}
	type detail struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Type  string `json:"type"`
		Error detail `json:"error"`
	}{"error", detail{kind, message}})
}

// failFor answers a call that was not admitted.
func failFor(w http.ResponseWriter, a *account, err error) {
	var no refused
	switch {
	case errors.Is(err, errShort):
		// 402 is the one status after which Claude Code ends at once and sends
		// nothing more. After a 400 it tries again with other request fields.
		fail(w, http.StatusPaymentRequired, "billing_error",
			"The spending limit of this launch is reached: what this call could cost does not fit in what is left.", final)
	case errors.Is(err, errStopped):
		a.mu.Lock()
		why := a.stopped
		a.mu.Unlock()
		fail(w, http.StatusPaymentRequired, "billing_error", "This launch is stopped: "+why+".", final)
	case errors.Is(err, errClosed):
		fail(w, http.StatusForbidden, "permission_error", "This launch has ended.", final)
	case errors.Is(err, errPaused):
		fail(w, statusOverloaded, "overloaded_error", "Model calls are paused.", 30)
	case errors.Is(err, errBusy):
		fail(w, http.StatusTooManyRequests, "rate_limit_error", "Other calls of this launch hold the money that this one needs, or it is not reported to the server yet.", 15)
	case errors.Is(err, errJournal):
		fail(w, http.StatusInternalServerError, "api_error", "The meter cannot write its journal.", final)
	case errors.Is(err, errTooLarge):
		fail(w, http.StatusRequestEntityTooLarge, "request_too_large", "The request is too large.", final)
	case errors.Is(err, errJSON):
		fail(w, http.StatusBadRequest, "invalid_request_error", err.Error(), final)
	case errors.As(err, &no):
		fail(w, http.StatusForbidden, "permission_error", no.Error()+".", final)
	default:
		fail(w, statusOverloaded, "overloaded_error", "The model provider did not answer.", 10)
	}
}

// statusOverloaded is the provider's status for being too busy.
const statusOverloaded = 529
