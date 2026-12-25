package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/githooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/secrets"
)

// fakeEdgeAgent points edgeAgentHealthURL at an httptest.Server for the
// duration of the test and restores the production value on cleanup, so the
// full-command doctor tests (which run the command tree in-process rather than
// through checkEdgeAgent directly) can control what the edge-agent check
// sees without a user-facing config knob.
func fakeEdgeAgent(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	prev := edgeAgentHealthURL
	edgeAgentHealthURL = srv.URL
	t.Cleanup(func() { edgeAgentHealthURL = prev })
}

// fakeLode serves whoami and the project list the way lode doctor consumes
// them, and points LODE_SERVER/LODE_TOKEN at itself.
func fakeLode(t *testing.T, whoamiStatus int, projects string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/whoami":
			w.WriteHeader(whoamiStatus)
			if whoamiStatus == http.StatusOK {
				io.WriteString(w, `{"id":"stig","kind":"human","admin":true}`)
			} else {
				io.WriteString(w, `{"error":"unauthorized"}`)
			}
		case "/api/v1/projects":
			io.WriteString(w, `{"projects":[`+projects+`]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "wl_test")
}

func TestDoctorHealthySetup(t *testing.T) {
	repo := setupRepoConfig(t, "demo")
	initGitRepoInDir(t, repo)
	fakeLode(t, http.StatusOK, `{"id":"demo","name":"Demo","key":"WL","repos":[],"focus":[]}`)
	fakeEdgeAgent(t, http.StatusOK, `{"ok":true}`)
	if _, _, err := githooks.Install(repo); err != nil {
		t.Fatalf("install hooks: %v", err)
	}

	out, err := runLode(t, "doctor")
	if err != nil {
		t.Fatalf("healthy doctor exited non-zero: %v\n%s", err, out)
	}
	for _, want := range []string{"config", "server", "token", "current_project", "hooks", "edge-agent"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q check:\n%s", want, out)
		}
	}
}

// gateCheckIn runs runDoctorChecks from dir and returns the gate entry, or
// fails the test if none is present.
func gateCheckIn(t *testing.T, dir string) doctorCheck {
	t.Helper()
	for _, c := range runDoctorChecks(context.Background(), dir) {
		if c.Name == "gate" {
			return c
		}
	}
	t.Fatal("no gate check in report")
	return doctorCheck{}
}

// TestDoctorGateCheck runs the gate check on its own, out of runDoctorChecks
// directly, since it needs only a [gate] table and none of the other checks'
// server state. It runs from a subdirectory of the repo, not the repo root
// itself, because gate.Load takes a repo root rather than walking up to find
// one the way cli.LoadConfig (checks 1-4) does. A bug here would read as a
// false "not enabled" from anywhere but the root.
func TestDoctorGateCheck(t *testing.T) {
	repo := setupRepoConfig(t, "demo")
	repo = initGitRepoInDir(t, repo)
	content := "current_project = \"demo\"\n\n[gate]\npaths = [\"internal/cmd/**\"]\n"
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	sub := filepath.Join(repo, "internal", "cmd")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	c := gateCheckIn(t, sub)
	if !c.OK || c.Skipped {
		t.Fatalf("gate check from a subdirectory should be OK and not skipped: %+v", c)
	}
}

func TestDoctorFailuresNameTheirFix(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T)
		wantFix string
	}{
		{
			name: "missing config",
			setup: func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				t.Chdir(t.TempDir())
				t.Setenv("LODE_SERVER", "")
				t.Setenv("LODE_TOKEN", "")
			},
			wantFix: "config.toml",
		},
		{
			name: "unreachable server",
			setup: func(t *testing.T) {
				setupRepoConfig(t, "demo")
				// A closed port: connection refused, not a slow timeout.
				t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
				t.Setenv("LODE_TOKEN", "wl_test")
			},
			wantFix: "server",
		},
		{
			name: "invalid token",
			setup: func(t *testing.T) {
				setupRepoConfig(t, "demo")
				fakeLode(t, http.StatusUnauthorized, ``)
			},
			wantFix: "lode login",
		},
		{
			name: "unset current_project",
			setup: func(t *testing.T) {
				setupRepoConfig(t, "")
				fakeLode(t, http.StatusOK, ``)
			},
			wantFix: "current_project",
		},
		{
			name: "missing git hooks",
			setup: func(t *testing.T) {
				repo := setupRepoConfig(t, "demo")
				initGitRepoInDir(t, repo)
				fakeLode(t, http.StatusOK, `{"id":"demo","name":"Demo","key":"WL","repos":[],"focus":[]}`)
				fakeEdgeAgent(t, http.StatusOK, `{"ok":true}`)
			},
			wantFix: "lode install",
		},
		{
			name: "edge agent unreachable",
			setup: func(t *testing.T) {
				repo := setupRepoConfig(t, "demo")
				initGitRepoInDir(t, repo)
				fakeLode(t, http.StatusOK, `{"id":"demo","name":"Demo","key":"WL","repos":[],"focus":[]}`)
				if _, _, err := githooks.Install(repo); err != nil {
					t.Fatalf("install hooks: %v", err)
				}
				prev := edgeAgentHealthURL
				// A closed port: connection refused, not a slow timeout.
				edgeAgentHealthURL = "http://127.0.0.1:1/healthz"
				t.Cleanup(func() { edgeAgentHealthURL = prev })
			},
			wantFix: "Edge Agent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t)
			out, err := runLode(t, "doctor")
			if err == nil {
				t.Fatalf("doctor exited zero on a broken setup:\n%s", out)
			}
			if !strings.Contains(out, tc.wantFix) {
				t.Fatalf("doctor output does not name the fix %q:\n%s", tc.wantFix, out)
			}
		})
	}
}

func TestDoctorEdgeAgentHealth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"healthy", http.StatusOK, `{"ok":true}`, true},
		{"not ready", http.StatusServiceUnavailable, `{"ok":false}`, false},
		{"bad body", http.StatusOK, `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			got := checkEdgeAgent(context.Background(), srv.URL)
			if got.OK != tc.wantOK {
				t.Fatalf("checkEdgeAgent() OK = %v, want %v; detail = %q", got.OK, tc.wantOK, got.Detail)
			}
		})
	}
}

// secretsDoctorServer is a fake backbone for the secrets sweep: whoami and
// the project list keep the earlier checks green, and taskStatus maps a task
// id to the status GET /api/v1/tasks/{id} answers with. A body is served only
// for 200s; leased names the ids that answer with a live lease.
func secretsDoctorServer(t *testing.T, taskStatus map[string]int, leased map[string]bool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/whoami":
			io.WriteString(w, `{"id":"stig","kind":"human","admin":true}`)
		case r.URL.Path == "/api/v1/projects":
			io.WriteString(w, `{"projects":[{"id":"demo","name":"Demo","key":"WL","repos":[],"focus":[]}]}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
			status, known := taskStatus[id]
			if !known {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
			switch {
			case status != http.StatusOK:
				io.WriteString(w, `{"error":"nope"}`)
			case leased[id]:
				io.WriteString(w, `{"id":"`+id+`","lease":{"task_id":"`+id+
					`","actor_id":"stig","expires_at":"2099-01-01T00:00:00Z"}}`)
			default:
				io.WriteString(w, `{"id":"`+id+`"}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "wl_test")
}

// materialize fakes a completed claim-time ceremony for taskID: a keystore
// item plus the manifest that records it.
func materialize(t *testing.T, taskID string) {
	t.Helper()
	if err := secrets.Put(taskID, "A_TOKEN", "v-"+taskID); err != nil {
		t.Fatalf("put %s: %v", taskID, err)
	}
	if err := secrets.SaveManifest(secrets.Manifest{
		Task: taskID, Materialized: []string{"A_TOKEN"}, At: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("save manifest %s: %v", taskID, err)
	}
}

func materialized(t *testing.T, taskID string) bool {
	t.Helper()
	_, ok := secrets.LoadManifest(taskID)
	return ok
}

// TestDoctorSweepsSecretsForGoneLeases: the lease-expiry sweeper is
// server-side and cannot reach a laptop keystore, so `lode doctor` is what
// reaps a worktree that was abandoned rather than removed (WL-REQ-71). A task
// the backbone answers for definitively — no lease, or gone entirely — is
// purged; one with a live lease is left alone.
func TestDoctorSweepsSecretsForGoneLeases(t *testing.T) {
	keyring.MockInit()
	repo := setupRepoConfig(t, "demo")
	initGitRepoInDir(t, repo)
	if _, _, err := githooks.Install(repo); err != nil {
		t.Fatalf("install hooks: %v", err)
	}
	secretsDoctorServer(t,
		map[string]int{"WL-7": http.StatusOK, "WL-8": http.StatusOK, "WL-9": http.StatusNotFound},
		map[string]bool{"WL-8": true})
	fakeEdgeAgent(t, http.StatusOK, `{"ok":true}`)

	for _, id := range []string{"WL-7", "WL-8", "WL-9"} {
		materialize(t, id)
	}

	out, err := runLode(t, "doctor")
	if err != nil {
		t.Fatalf("doctor exited non-zero: %v\n%s", err, out)
	}
	if materialized(t, "WL-7") {
		t.Errorf("WL-7 has no lease and was not purged:\n%s", out)
	}
	if materialized(t, "WL-9") {
		t.Errorf("WL-9 is gone from the backbone and was not purged:\n%s", out)
	}
	if !materialized(t, "WL-8") {
		t.Errorf("WL-8 holds a live lease and must not be purged:\n%s", out)
	}
	if v, err := secrets.Fetch("WL-7", "A_TOKEN"); err == nil {
		t.Errorf("WL-7 keystore item survived the purge with value %q", v)
	}
	if !strings.Contains(out, "WL-7") || !strings.Contains(out, "WL-9") {
		t.Errorf("doctor swept WL-7 and WL-9 without saying so:\n%s", out)
	}
}

// TestDoctorNeverPurgesOnUncertainty: "is the lease gone" is a backbone
// question asked from a laptop, so it is three-valued. Only a definite answer
// may purge — a secret wrongly reaped costs a fresh consent and Touch ID,
// while one reaped a run later costs nothing.
func TestDoctorNeverPurgesOnUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{
			name: "server unreachable",
			setup: func(t *testing.T) {
				// A closed port: connection refused, not a slow timeout.
				t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
				t.Setenv("LODE_TOKEN", "wl_test")
			},
		},
		{
			name: "task lookup fails",
			setup: func(t *testing.T) {
				secretsDoctorServer(t, map[string]int{"WL-7": http.StatusInternalServerError}, nil)
			},
		},
		{
			name: "token rejected",
			setup: func(t *testing.T) {
				secretsDoctorServer(t, map[string]int{"WL-7": http.StatusUnauthorized}, nil)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			setupRepoConfig(t, "demo")
			tc.setup(t)
			materialize(t, "WL-7")

			out, _ := runLode(t, "doctor")
			if !materialized(t, "WL-7") {
				t.Fatalf("doctor purged WL-7 without a definite answer about its lease:\n%s", out)
			}
		})
	}
}

// TestCheckGatePRs covers the gate-prs decision (WL-REQ-6): a recorded
// PR rule passes, a recorded absence warns without failing the run, and
// anything short of a recorded answer is an "unknown" skip.
func TestCheckGatePRs(t *testing.T) {
	cases := []struct {
		name                       string
		status                     int
		body                       string
		remote                     string
		reachable                  bool
		wantOK, wantWarn, wantSkip bool
		wantDetail                 string
	}{
		{"required", 200, `{"repo":"acme/app","branch":"main","pull_request":true}`, "git@github.com:acme/app.git", true, true, false, false, "requires pull requests"},
		{"not required", 200, `{"repo":"acme/app","branch":"main","pull_request":false}`, "git@github.com:acme/app.git", true, true, true, false, "do not require pull requests"},
		{"not yet read", 200, `{"repo":"acme/app","branch":"main"}`, "git@github.com:acme/app.git", true, true, false, true, "unknown"},
		{"nothing recorded", 404, `{"error":"not found"}`, "git@github.com:acme/app.git", true, true, false, true, "unknown"},
		{"server error", 500, `{"error":"boom"}`, "git@github.com:acme/app.git", true, true, false, true, "unknown"},
		{"no remote", 200, `{}`, "", true, true, false, true, "unknown: no origin remote"},
		{"unreachable", 200, `{}`, "git@github.com:acme/app.git", false, true, false, true, "unknown: server unreachable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotRemote string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/repos/branch-rules" {
					t.Errorf("path = %q", r.URL.Path)
				}
				gotRemote = r.URL.Query().Get("remote")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			c := cli.NewClient(cli.Config{ServerURL: srv.URL})

			got := checkGatePRs(context.Background(), c, tc.remote, tc.reachable)
			if got.Name != "gate-prs" || got.OK != tc.wantOK || got.Warn != tc.wantWarn || got.Skipped != tc.wantSkip ||
				!strings.Contains(got.Detail, tc.wantDetail) {
				t.Fatalf("checkGatePRs = %+v, want ok=%v warn=%v skip=%v detail ~ %q",
					got, tc.wantOK, tc.wantWarn, tc.wantSkip, tc.wantDetail)
			}
			if tc.wantWarn && got.Fix == "" {
				t.Error("a warning must name its fix")
			}
			if tc.reachable && tc.remote != "" && gotRemote != tc.remote {
				t.Errorf("remote sent = %q, want %q", gotRemote, tc.remote)
			}
		})
	}
}

// TestCheckPendingDerive covers the derive check (WL-REQ-295, WL-REQ-1860):
// a node has changes when it has added or removed references or rewrites.
func TestCheckPendingDerive(t *testing.T) {
	node := func(ref, added string, rewrites int) string {
		a := "[]"
		if added != "" {
			a = `[{"field":"body","to_ref":"` + added + `"}]`
		}
		return `{"ref":"` + ref + `","added":` + a + `,"removed":[],"unresolved":[],"rewrites":` + strconv.Itoa(rewrites) + `}`
	}
	cases := []struct {
		name       string
		bodies     map[string]string // kind -> response body
		status     int
		reachable  bool
		project    string
		wantWarn   bool
		wantSkip   bool
		wantDetail string
	}{
		{"clean", map[string]string{"doc": `{"nodes":[` + node("WL-SPEC-1", "", 0) + `]}`, "rule": `{"nodes":[]}`, "task": `{"nodes":[]}`},
			200, true, "demo", false, false, "no node needs derive"},
		{"pending", map[string]string{"doc": `{"nodes":[` + node("WL-SPEC-1", "WL-1", 0) + `,` + node("WL-SPEC-2", "", 2) + `,` + node("WL-SPEC-3", "", 0) + `]}`,
			"rule": `{"nodes":[` + node("WL-REQ-1", "", 1) + `]}`, "task": `{"nodes":[]}`},
			200, true, "demo", true, false, "2 docs, 1 rules, 0 tasks need derive"},
		{"server error", nil, 500, true, "demo", false, true, "unknown"},
		{"unreachable", nil, 200, false, "demo", false, true, "server unreachable"},
		{"no project", nil, 200, true, "", false, true, "no current_project"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/projects/demo/refs/derive" {
					t.Errorf("path = %q", r.URL.Path)
				}
				var in model.RefDeriveParams
				_ = json.NewDecoder(r.Body).Decode(&in)
				if !in.All || !in.DryRun {
					t.Errorf("params = %+v, want All and DryRun", in)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.bodies[string(in.Kind)])
			}))
			t.Cleanup(srv.Close)
			c := cli.NewClient(cli.Config{ServerURL: srv.URL})

			got := checkPendingDerive(context.Background(), c, tc.project, tc.reachable)
			if got.Name != "derive" || !got.OK || got.Warn != tc.wantWarn || got.Skipped != tc.wantSkip ||
				!strings.Contains(got.Detail, tc.wantDetail) {
				t.Fatalf("checkPendingDerive = %+v, want warn=%v skip=%v detail ~ %q", got, tc.wantWarn, tc.wantSkip, tc.wantDetail)
			}
			if tc.wantWarn && got.Fix != "lode doc derive --all, lode rule derive --all, lode task derive --all" {
				t.Errorf("fix = %q", got.Fix)
			}
		})
	}
}

// TestCheckPendingDerivePages: the derive check follows Next and counts the
// nodes of every page (WL-REQ-295).
func TestCheckPendingDerivePages(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var in model.RefDeriveParams
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Limit <= 0 {
			t.Errorf("params = %+v, want a Limit", in)
		}
		rep := model.RefDeriveReport{Nodes: []model.RefDeriveNode{}}
		if in.Kind == "task" {
			rep.Nodes = []model.RefDeriveNode{{Ref: "WL-" + in.After + "x", Rewrites: 1}}
			if in.After == "" {
				rep.Next = "1"
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rep)
	}))
	t.Cleanup(srv.Close)
	c := cli.NewClient(cli.Config{ServerURL: srv.URL})
	got := checkPendingDerive(context.Background(), c, "demo", true)
	if !got.Warn || got.Detail != "0 docs, 0 rules, 2 tasks need derive" || requests != 4 {
		t.Errorf("checkPendingDerive = %+v after %d requests", got, requests)
	}
}
