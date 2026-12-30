package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/blobstore"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// newTestStore opens a fresh migrated per-test Postgres store.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	return store.OpenTestStore(t)
}

// seedActor creates an actor and returns a bearer token for it. Every test
// that needs an identity used to spell out the create-actor, create-token,
// fatal-on-each block itself.
func seedActor(t *testing.T, st *store.Store, id, kind, displayName string, admin bool) string {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateActor(ctx, id, kind, displayName, admin); err != nil {
		t.Fatalf("create actor %s: %v", id, err)
	}
	token, err := st.CreateToken(ctx, id, id+" token", nil)
	if err != nil {
		t.Fatalf("create token for %s: %v", id, err)
	}
	return token
}

// newTestServerWithConfig is newTestServer with the caller's Config, for the
// tests that need a login provider, an embedding provider, or the closed web
// surface wired in.
func newTestServerWithConfig(t *testing.T, cfg api.Config) (*store.Store, http.Handler, string) {
	t.Helper()
	st := newTestStore(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, _, err := api.NewServer(st, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return st, h, token
}

// newTestServer returns a store, a server handler, and a valid bearer token
// for admin actor "alice".
//
// Web tests drive pages anonymously, so WebOpen is set: they are the
// deliberate open case. The refusal itself is tested through
// newTestServerWithConfig in authz_test.go, which does not go through this
// helper.
func newTestServer(t *testing.T) (*store.Store, http.Handler, string) {
	t.Helper()
	return newTestServerWithConfig(t, api.Config{WebOpen: true})
}

// newTestServerBlobs is newTestServer with an in-memory blob store attached,
// for the WL-SPEC-78 blob endpoints. WebOpen matches newTestServer: the blob
// route inherits the UI's posture, and the opted-in instance is the case
// most of these tests are about. The closed instance is covered separately in
// blobs_test.go.
func newTestServerBlobs(t *testing.T) (*store.Store, http.Handler, string, *blobstore.Fake) {
	t.Helper()
	fake := blobstore.NewFake()
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, BlobStoreForTest: fake})
	return st, h, token, fake
}

// newTestServerAdmin returns both the public app handler and the admin handler
// (/healthz, /metrics), for tests that assert on their separation.
func newTestServerAdmin(t *testing.T) (main, admin http.Handler) {
	t.Helper()
	st := newTestStore(t)
	main, admin, err := api.NewServer(st, api.Config{WebOpen: true})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return main, admin
}

// newTestServerWithAdmin is newTestServer plus the admin handler (/metrics),
// for tests that need to read a counter back out as well as drive the app
// through both the JSON API and the web form (WebOpen: true, matching
// newTestServer).
func newTestServerWithAdmin(t *testing.T) (st *store.Store, main, admin http.Handler, token string) {
	t.Helper()
	st = newTestStore(t)
	ctx := context.Background()
	if err := st.CreateActor(ctx, "alice", "human", "Alice", true); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	token, err := st.CreateToken(ctx, "alice", "test token", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	main, admin, err = api.NewServer(st, api.Config{WebOpen: true})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return st, main, admin, token
}

// doReq performs a request against the handler. A non-nil body is JSON-encoded.
// An empty token omits the Authorization header.
func doReq(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// getCanonical GETs path anonymously and follows one redirect to an S20
// canonical URL, the hop the root routes /tasks/{id} and /docs/{ref} take.
func getCanonical(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := doReq(t, h, http.MethodGet, path, "", nil)
	if loc := rr.Header().Get("Location"); rr.Code == http.StatusFound && strings.HasPrefix(loc, "/projects/") {
		return doReq(t, h, http.MethodGet, loc, "", nil)
	}
	return rr
}

func decodeMap(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
	return m
}

// decodeInto decodes a response body into a caller-supplied typed struct,
// for tests that want field access without map[string]any assertions.
func decodeInto(t *testing.T, rr *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), v); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
}

func TestHealthzNoAuth(t *testing.T) {
	t.Parallel()
	_, admin := newTestServerAdmin(t)
	rr := doReq(t, admin, "GET", "/healthz", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", rr.Code)
	}
	if got := decodeMap(t, rr)["status"]; got != "ok" {
		t.Fatalf("healthz status field = %v, want ok", got)
	}
}

// TestPprofOnAdmin: the profiling endpoints answer on the admin handler.
func TestPprofOnAdmin(t *testing.T) {
	t.Parallel()
	_, admin := newTestServerAdmin(t)
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/goroutine?debug=1", "/debug/pprof/cmdline"} {
		rr := doReq(t, admin, "GET", path, "", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s on admin handler = %d, want 200", path, rr.Code)
		}
	}
}

// /healthz, /metrics and the pprof endpoints live on the admin handler only;
// the public handler (the one behind the ingress) must not serve them.
func TestHealthzAndMetricsNotOnPublicHandler(t *testing.T) {
	t.Parallel()
	main, _ := newTestServerAdmin(t)
	for _, path := range []string{"/healthz", "/metrics", "/debug/pprof/", "/debug/pprof/heap"} {
		rr := doReq(t, main, "GET", path, "", nil)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s on public handler = %d, want 404", path, rr.Code)
		}
	}
}

func TestAPIRequiresAuth(t *testing.T) {
	t.Parallel()
	// A closed instance, not newTestServer: WL-1115 gives a non-bearer
	// /api/v1 request the open subject on a WebOpen instance, which this
	// test must not get — it is about having no credential at all.
	_, h, _ := newTestServerWithConfig(t, api.Config{})
	for name, token := range map[string]string{
		"missing token": "",
		"bad token":     "wl_deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	} {
		t.Run(name, func(t *testing.T) {
			rr := doReq(t, h, "GET", "/api/v1/tasks", token, nil)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rr.Code)
			}
			if got := decodeMap(t, rr)["error"]; got != "unauthorized" {
				t.Fatalf("error = %v, want unauthorized", got)
			}
		})
	}
}

func TestAPIRejectsMalformedAuthHeader(t *testing.T) {
	t.Parallel()
	// A closed instance: see TestAPIRequiresAuth.
	_, h, token := newTestServerWithConfig(t, api.Config{})
	req := httptest.NewRequest("GET", "/api/v1/tasks", nil)
	req.Header.Set("Authorization", "Token "+token) // not Bearer
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
}

func TestBootstrapAdmin(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	tok1 := "wl_" + strings.Repeat("ab", 20)
	if err := st.BootstrapAdmin(ctx, tok1); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	a, _, err := st.Authenticate(ctx, tok1)
	if err != nil {
		t.Fatalf("authenticate bootstrap token: %v", err)
	}
	if a.ID != "admin" || a.Kind != "service" || !a.Admin {
		t.Fatalf("actor = %+v, want id=admin kind=service admin=true", a)
	}

	// Second call must no-op: actors table is no longer empty.
	tok2 := "wl_" + strings.Repeat("cd", 20)
	if err := st.BootstrapAdmin(ctx, tok2); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	if _, _, err := st.Authenticate(ctx, tok2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second token authenticate err = %v, want ErrNotFound", err)
	}
	// First token still works.
	if _, _, err := st.Authenticate(ctx, tok1); err != nil {
		t.Fatalf("first token stopped working: %v", err)
	}
}

func TestBootstrapAdminRejectsMalformedToken(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	for name, tok := range map[string]string{
		"empty":         "",
		"no prefix":     strings.Repeat("ab", 20),
		"too short":     "wl_abcdef",
		"not hex":       "wl_" + strings.Repeat("zz", 20),
		"uppercase hex": "wl_" + strings.Repeat("AB", 20),
	} {
		t.Run(name, func(t *testing.T) {
			if err := st.BootstrapAdmin(ctx, tok); !errors.Is(err, store.ErrInvalidInput) {
				t.Fatalf("BootstrapAdmin(%q) err = %v, want ErrInvalidInput", tok, err)
			}
		})
	}
	// Nothing was created by the rejected attempts.
	if _, err := st.GetActor(ctx, "admin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admin actor after rejected bootstraps: err = %v, want ErrNotFound", err)
	}
}

func TestBootstrapAdminNoOpWithExistingActors(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.CreateActor(ctx, "alice", "human", "Alice", false); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	tok := "wl_" + strings.Repeat("ef", 20)
	if err := st.BootstrapAdmin(ctx, tok); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if _, err := st.GetActor(ctx, "admin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("admin actor err = %v, want ErrNotFound", err)
	}
}

// TestNewServerBootstrapsAdminOnFreshDatabase pins the ordering between
// NewServer's service-actor inserts and BootstrapAdmin: BootstrapAdmin
// no-ops once the actors table is non-empty (TestBootstrapAdminNoOpWithExistingActors
// above), so a service actor created ahead of it on a fresh database would
// silently swallow the bootstrap admin and its token (WL-545 regression).
func TestNewServerBootstrapsAdminOnFreshDatabase(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	tok := "wl_" + strings.Repeat("12", 20)
	h, _, err := api.NewServer(st, api.Config{BootstrapToken: tok})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	rr := doReq(t, h, "GET", "/api/v1/tasks", tok, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/tasks with bootstrap token = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	a, err := st.GetActor(context.Background(), "admin")
	if err != nil {
		t.Fatalf("get admin actor: %v", err)
	}
	if !a.Admin {
		t.Fatalf("admin actor = %+v, want Admin=true", a)
	}
}

func TestOversizedBody413(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	// A syntactically valid JSON body just over the 1 MiB cap.
	body := []byte(`{"title":"` + strings.Repeat("a", 1<<20) + `"}`)
	req := httptest.NewRequest("POST", "/api/v1/tasks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rr.Code)
	}
	if got := decodeMap(t, rr)["error"]; got != "request body too large" {
		t.Fatalf("error = %v, want request body too large", got)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	t.Parallel()
	main, admin := newTestServerAdmin(t)
	// Generate at least one recorded request on the public handler first (an
	// unauthenticated API call is fine — it still passes through the metrics
	// middleware). Metrics are then read from the admin handler.
	doReq(t, main, "GET", "/api/v1/tasks", "", nil)

	rr := doReq(t, admin, "GET", "/metrics", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "http_requests_total") {
		t.Fatalf("metrics body missing http_requests_total:\n%s", body)
	}
	if !strings.Contains(body, "http_request_duration_seconds") {
		t.Fatalf("metrics body missing http_request_duration_seconds")
	}
}

// TestMetricsEndpointDomainFamilies wires a shared registry through both the
// store and the server, the way serve.go does, and asserts the domain
// families appear on the admin /metrics alongside the HTTP ones.
func TestMetricsEndpointDomainFamilies(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	st := store.OpenTestStore(t, store.WithMetrics(reg))
	main, admin, err := api.NewServer(st, api.Config{Metrics: reg})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	doReq(t, main, "GET", "/api/v1/tasks", "", nil)

	rr := doReq(t, admin, "GET", "/metrics", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{
		"http_requests_total",
		"worklode_leases_active",
		"go_sql_open_connections",
		"worklode_skill_sync_runs_total",
		"worklode_skill_sync_duration_seconds",
		"worklode_event_log_horizon_id",
		"worklode_deletes_total",
		"worklode_review_rounds_total",
		"worklode_review_open_threads",
		"worklode_review_skimmed_blocks_total",
		"worklode_body_locks_held",
		"worklode_merge_status_posts_total",
		"worklode_body_lock_events_total",
		"worklode_body_save_conflicts_total",
		// The one otlp instrument that carries no label: the three
		// CounterVecs report nothing until a request gives them a label
		// value, so this is what proves registration happened.
		"worklode_otlp_forward_queue_dropped_total",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %s", want)
		}
	}
}

// TestRestoreCheckIsServedOnlyWhereBackupsAreOn covers the admin listener's
// view of the nightly restore check, and its absence without a result
// directory.
func TestRestoreCheckIsServedOnlyWhereBackupsAreOn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "last.json"), []byte(`{"ok":true,"tables":83}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir  string
		code int
		seen bool
	}{{dir, http.StatusOK, true}, {"", http.StatusNotFound, false}} {
		reg := prometheus.NewRegistry()
		main, admin, err := api.NewServer(newTestStore(t), api.Config{Metrics: reg, RestoreCheckDir: tc.dir})
		if err != nil {
			t.Fatal(err)
		}
		rr := doReq(t, admin, "GET", "/restore-check", "", nil)
		if rr.Code != tc.code || strings.Contains(rr.Body.String(), `"tables":83`) != tc.seen {
			t.Errorf("dir %q: GET /restore-check = %d %s", tc.dir, rr.Code, rr.Body)
		}
		body := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
		if strings.Contains(body, "worklode_restore_check_last_run_ok 1") != tc.seen {
			t.Errorf("dir %q: restore-check metrics present = %v, want %v", tc.dir, !tc.seen, tc.seen)
		}
		if rr := doReq(t, main, "GET", "/restore-check", "", nil); strings.Contains(rr.Body.String(), `"tables"`) {
			t.Errorf("dir %q: the public listener serves the restore check", tc.dir)
		}
	}
}

// TestNewServerRejectsMalformedPublicURL and TestNewServerRejectsBadTokenEncKey
// re-home from the deleted githubweb_test.go: they cover config validation
// that survives the GitHub App OAuth client (dormant, WL-REQ-64), not the
// login flow that was removed.
func TestNewServerRejectsMalformedPublicURL(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	_, _, err := api.NewServer(st, api.Config{
		GitHubClientID:     "cid",
		GitHubClientSecret: "secret",
		SessionSecret:      "sekret",
		PublicURL:          "not-a-url",
		TokenEncKey:        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if err == nil {
		t.Fatal("expected error for malformed PublicURL")
	}
}

func TestNewServerRejectsBadTokenEncKey(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	_, _, err := api.NewServer(st, api.Config{
		GitHubClientID:     "cid",
		GitHubClientSecret: "secret",
		SessionSecret:      "sekret",
		PublicURL:          "https://wl.test",
		TokenEncKey:        "abcd",
	})
	if err == nil {
		t.Fatal("expected error for bad-length TokenEncKey")
	}
}

type failingCollector struct{ desc *prometheus.Desc }

func (c failingCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }
func (c failingCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(c.desc, errors.New("collector boom"))
}

// A failing collector must not take the whole scrape down with it.
func TestMetricsEndpointSurvivesCollectorFailure(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	reg.MustRegister(failingCollector{prometheus.NewDesc("worklode_test_failing_collector", "test", nil, nil)})
	main, admin, err := api.NewServer(newTestStore(t), api.Config{Metrics: reg})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	doReq(t, main, "GET", "/api/v1/tasks", "", nil)

	// Two scrapes: the body is encoded from the snapshot Gather() returned, and
	// the error counter increments after it, so the failure only shows up next scrape.
	doReq(t, admin, "GET", "/metrics", "", nil)
	rr := doReq(t, admin, "GET", "/metrics", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "http_requests_total") {
		t.Fatalf("healthy family dropped:\n%s", body)
	}
	if !strings.Contains(body, `promhttp_metric_handler_errors_total{cause="gathering"} 1`) {
		t.Fatalf("collector failure not surfaced:\n%s", body)
	}
	if strings.Contains(body, "worklode_test_failing_collector") {
		t.Fatalf("failing collector's family should be absent:\n%s", body)
	}
}

// TestNewServerValidatesIntakeProject: a LODE_INTAKE_PROJECT naming no project
// fails the boot with a message naming the variable (WL-REQ-1799).
func TestNewServerValidatesIntakeProject(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	_, _, err := api.NewServer(st, api.Config{IntakeProject: "nope"})
	if err == nil || !strings.Contains(err.Error(), "LODE_INTAKE_PROJECT") {
		t.Fatalf("NewServer with an unknown intake project: err = %v, want one naming LODE_INTAKE_PROJECT", err)
	}
	createProject(t, st, "intake")
	if _, _, err := api.NewServer(st, api.Config{IntakeProject: "intake"}); err != nil {
		t.Fatalf("NewServer with an existing intake project: %v", err)
	}
}

// TestTypeSafeMetricsRegistered checks NewServer registers the TypeSafe
// instruments whether or not a key is configured (WL-REQ-32).
func TestTypeSafeMetricsRegistered(t *testing.T) {
	reg := prometheus.NewRegistry()
	newTestServerWithConfig(t, api.Config{Metrics: reg})
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "worklode_typesafe_request_seconds" {
			return
		}
	}
	t.Fatal("worklode_typesafe_request_seconds is not registered")
}
