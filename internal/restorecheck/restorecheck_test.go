package restorecheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	clustersPath = "/apis/postgresql.cnpg.io/v1/namespaces/worklode/clusters"
	copyPath     = clustersPath + "/pg-restore-check"
)

// fakeCluster answers the API calls a run makes and remembers every write.
type fakeCluster struct {
	mu        sync.Mutex
	copyDSN   string // what the copy's -app Secret holds
	copyPhase string
	live      map[string]any
	copy      map[string]any // nil while the copy does not exist
	created   map[string]any
	writes    []string
	results   map[string]string
}

func newFakeCluster(copyDSN string) *fakeCluster {
	return &fakeCluster{copyDSN: copyDSN, copyPhase: phaseHealthy, live: map[string]any{
		"metadata": map[string]any{"name": "pg", "uid": "live"},
		"spec": map[string]any{
			"imageName": "pg:17", "imagePullSecrets": []any{map[string]any{"name": "pull"}},
			"storage":    map[string]any{"size": "10Gi", "storageClass": "retain"},
			"bootstrap":  map[string]any{"initdb": map[string]any{"database": "app", "owner": "owner"}},
			"postgresql": map[string]any{"parameters": map[string]any{"max_connections": "200"}},
			"plugins": []any{map[string]any{"name": barmanPlugin, "isWALArchiver": true,
				"parameters": map[string]any{"barmanObjectName": "store"}}},
		},
	}}
}

func (f *fakeCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	missing := func() {
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]string{"message": "not found"})
	}
	switch r.Method + " " + r.URL.Path {
	case "GET " + clustersPath + "/pg":
		reply(f.live)
	case "GET /apis/postgresql.cnpg.io/v1/namespaces/worklode/backups":
		item := func(name, cluster, phase string, stopped time.Time) map[string]any {
			return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"cluster": map[string]any{"name": cluster}},
				"status": map[string]any{"phase": phase, "backupId": "id-" + name, "stoppedAt": stopped}}
		}
		now := time.Now().UTC()
		reply(map[string]any{"items": []any{
			item("old", "pg", "completed", now.Add(-24*time.Hour)),
			item("newest", "pg", "completed", now.Add(-time.Hour)),
			item("failed", "pg", "failed", now),
			item("someone-elses", "other", "completed", now),
		}})
	case "POST " + clustersPath:
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		meta := f.created["metadata"].(map[string]any)
		meta["uid"] = "copy"
		f.copy = map[string]any{"metadata": meta, "status": map[string]any{"phase": f.copyPhase, "readyInstances": 1}}
		reply(f.copy)
	case "GET " + copyPath:
		if f.copy == nil {
			missing()
			return
		}
		reply(f.copy)
	case "DELETE " + copyPath:
		var opts struct{ Preconditions struct{ UID string } }
		_ = json.NewDecoder(r.Body).Decode(&opts)
		if uid := f.copy["metadata"].(map[string]any)["uid"]; opts.Preconditions.UID != uid {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.copy = nil
		reply(map[string]any{})
	case "GET /api/v1/namespaces/worklode/secrets/pg-restore-check-app":
		reply(map[string]any{"data": map[string]any{"uri": []byte(f.copyDSN)}})
	case "GET /api/v1/namespaces/worklode/secrets/pg-restore-check-superuser":
		u, _ := url.Parse(store.TestDSN())
		password, _ := u.User.Password()
		reply(map[string]any{"data": map[string]any{"username": []byte(u.User.Username()), "password": []byte(password)}})
	case "PATCH /api/v1/namespaces/worklode/configmaps/worklode-restore-check":
		var p struct{ Data map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.results = p.Data
		reply(map[string]any{})
	default:
		w.WriteHeader(http.StatusForbidden)
		reply(map[string]string{"message": "forbidden"})
	}
}

func (f *fakeCluster) start(t *testing.T) *kube {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &kube{base: srv.URL, namespace: "worklode", http: srv.Client()}
}

func (f *fakeCluster) result(t *testing.T, key string) model.RestoreCheck {
	t.Helper()
	var r model.RestoreCheck
	if err := json.Unmarshal([]byte(f.results[key]), &r); err != nil {
		t.Fatalf("result %s = %q: %v", key, f.results[key], err)
	}
	return r
}

func testConfig(dsn string) Config {
	return Config{Cluster: "pg", DSN: dsn, QuietTimeout: 3 * time.Minute, RestoreTimeout: 5 * time.Second,
		CleanupTimeout: 5 * time.Second, Poll: 10 * time.Millisecond,
		archived: func(context.Context, string, string, time.Duration) (time.Time, error) {
			return time.Now().Add(90 * time.Second), nil
		}}.withDefaults()
}

func TestAPassingRunIsRecordedAndLeavesNothing(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	f := newFakeCluster(testDB(t, live))
	// A leftover of an earlier, killed run.
	f.copy = map[string]any{"metadata": map[string]any{"uid": "leftover", "labels": map[string]any{copyLabel: "true"}}}
	if err := run(context.Background(), f.start(t), testConfig(readerDSN(t, live)), &jobRef{"job", "job-uid"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	r := f.result(t, lastSuccessKey)
	if !r.OK || r.Backup != "newest" || r.Tables != 4 || r.Rows != 207 || r.TargetLSN == "" || r.Indexes < 100 || r.SoundnessSeconds <= 0 || r.ArchiveDelaySeconds < 80 || r.RestoreSeconds <= 0 {
		t.Fatalf("recorded %+v", r)
	}
	if f.copy != nil {
		t.Fatal("the copy is still there")
	}
	want := []string{"DELETE " + copyPath, "POST " + clustersPath, "DELETE " + copyPath,
		"PATCH /api/v1/namespaces/worklode/configmaps/worklode-restore-check"}
	if strings.Join(f.writes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes:\n%s\nwant:\n%s", strings.Join(f.writes, "\n"), strings.Join(want, "\n"))
	}
	spec := f.created["spec"].(map[string]any)
	for _, forbidden := range []string{"plugins", "backup"} {
		if _, ok := spec[forbidden]; ok {
			t.Errorf("the copy has spec.%s, so it could write to the backup store", forbidden)
		}
	}
	b, _ := json.Marshal(f.created)
	for _, want := range []string{`"backupID":"id-newest"`, `"exclusive":true`, `"targetLSN":"` + r.TargetLSN + `"`,
		`"barmanObjectName":"store"`, `"serverName":"pg"`, `"uid":"job-uid"`, `"max_connections":"200"`, `"log_min_messages":"log"`, `"log_error_verbosity":"terse"`, `"name":"pull"`, `"enableSuperuserAccess":true`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the copy's manifest lacks %s:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "storageClass") {
		t.Error("the copy takes the live storage class, whose volumes may outlive it")
	}
}

func TestAFailedRunIsRecordedAndKeepsTheLastSuccess(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	reader := readerDSN(t, live)
	good, bad, unsound := testDB(t, live), testDB(t, live), testDB(t, live)
	execSQL(t, bad, `DELETE FROM people WHERE id = 3`)
	execSQL(t, unsound, `CREATE INDEX no_check ON people USING brin (id)`)

	for _, tc := range []struct {
		name, want string
		setup      func(*fakeCluster, *Config)
	}{
		{"a row is missing", "table public.people", func(f *fakeCluster, _ *Config) { f.copyDSN = bad }},
		{"an index cannot be vouched for", "damaged in the restored copy", func(f *fakeCluster, _ *Config) { f.copyDSN = unsound }},
		{"recovery fails", "could not be recovered", func(f *fakeCluster, _ *Config) { f.copyPhase = phaseUnrecoverable }},
		{"the copy never comes up", "timed out", func(f *fakeCluster, c *Config) {
			f.copyPhase, c.RestoreTimeout = "Setting up primary", 50*time.Millisecond
		}},
		{"WAL never arrives", "not archived", func(_ *fakeCluster, c *Config) {
			c.archived = func(context.Context, string, string, time.Duration) (time.Time, error) {
				return time.Time{}, failf(nil, "not archived")
			}
		}},
		{"the backup is too old", "contents match, but", func(_ *fakeCluster, c *Config) { c.MaxBackupAge = time.Minute }},
		{"every backup is from before a rebuild", "no completed backup", func(f *fakeCluster, _ *Config) {
			f.live["metadata"].(map[string]any)["creationTimestamp"] = time.Now()
		}},
		{"backups are off", "backups are off", func(f *fakeCluster, _ *Config) { delete(f.live["spec"].(map[string]any), "plugins") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, cfg := newFakeCluster(good), testConfig(reader)
			tc.setup(f, &cfg)
			err := run(context.Background(), f.start(t), cfg, nil, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run = %v, want %q", err, tc.want)
			}
			if r := f.result(t, lastKey); r.OK || !strings.Contains(r.Error, tc.want) {
				t.Fatalf("recorded %+v", r)
			}
			if _, ok := f.results[lastSuccessKey]; ok {
				t.Error("a failure replaced the last success")
			}
			if f.copy != nil {
				t.Error("the copy is still there")
			}
		})
	}
}

func TestACancelledRunStillRemovesTheCopy(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	f := newFakeCluster(live)
	f.copyPhase = "Setting up primary"
	cfg := testConfig(readerDSN(t, live))
	cfg.RestoreTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	k := f.start(t)
	go func() {
		for range time.Tick(5 * time.Millisecond) {
			f.mu.Lock()
			up := f.created != nil
			f.mu.Unlock()
			if up {
				cancel() // what a SIGTERM does
				return
			}
		}
	}()
	if err := run(ctx, k, cfg, nil, io.Discard); err == nil {
		t.Fatal("a cancelled run passed")
	}
	if f.copy != nil {
		t.Fatal("the copy is still there")
	}
	if f.result(t, lastKey).OK {
		t.Fatal("a cancelled run was recorded as passed")
	}
}

func TestOnlyAMarkedCopyIsDeleted(t *testing.T) {
	t.Parallel()
	f := newFakeCluster("")
	k := f.start(t)
	for _, name := range []string{"pg", "", copySuffix} {
		if err := k.deleteCopy(context.Background(), name, time.Millisecond); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("deleteCopy(%q) = %v, want a refusal", name, err)
		}
	}
	f.copy = map[string]any{"metadata": map[string]any{"uid": "x"}} // someone else's, without the label
	if err := k.deleteCopy(context.Background(), "pg"+copySuffix, time.Millisecond); err == nil || !strings.Contains(err.Error(), "lacks the label") {
		t.Errorf("deleteCopy of an unmarked cluster = %v, want a refusal", err)
	}
	if len(f.writes) != 0 {
		t.Errorf("writes %q, want none", f.writes)
	}
}
