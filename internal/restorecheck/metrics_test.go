package restorecheck

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func writeResult(t *testing.T, dir, key string, r model.RestoreCheck) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMetricsReportTheRecordedResults(t *testing.T) {
	dir := t.TempDir()
	reg := prometheus.NewRegistry()
	RegisterMetrics(reg, dir)
	RegisterMetrics(nil, dir) // no registry: nothing to do
	RegisterMetrics(reg, "")  // backups off: nothing to do

	expect := func(want string) {
		t.Helper()
		if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "worklode_restore_check_last_run_ok",
			"worklode_restore_check_last_success_timestamp_seconds", "worklode_restore_check_mismatches"); err != nil {
			t.Fatal(err)
		}
	}
	text := func(ok, success, mismatches string) string {
		return `
# HELP worklode_restore_check_last_run_ok 1 when the last restore check passed, 0 when it failed.
# TYPE worklode_restore_check_last_run_ok gauge
worklode_restore_check_last_run_ok ` + ok + `
# HELP worklode_restore_check_last_success_timestamp_seconds When a restored backup last matched the live database; 0 when none has.
# TYPE worklode_restore_check_last_success_timestamp_seconds gauge
worklode_restore_check_last_success_timestamp_seconds ` + success + `
# HELP worklode_restore_check_mismatches Objects that differed or were damaged in the last restore check.
# TYPE worklode_restore_check_mismatches gauge
worklode_restore_check_mismatches ` + mismatches + "\n"
	}
	// Before the first run the success time is 0, so an age alert fires.
	expect(text("0", "0", "0"))

	writeResult(t, dir, lastKey, model.RestoreCheck{FinishedAt: time.Unix(2000, 0), MismatchCount: 3})
	writeResult(t, dir, lastSuccessKey, model.RestoreCheck{FinishedAt: time.Unix(1000, 0), OK: true})
	expect(text("0", "1000", "3"))

	if err := os.WriteFile(filepath.Join(dir, lastKey), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Gather(); err == nil {
		t.Fatal("an unreadable result gathers without an error")
	}
}

func TestHandlerServesBothResults(t *testing.T) {
	dir := t.TempDir()
	writeResult(t, dir, lastKey, model.RestoreCheck{Error: "no"})
	writeResult(t, dir, lastSuccessKey, model.RestoreCheck{OK: true, Tables: 9})
	rr := httptest.NewRecorder()
	Handler(dir).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/restore-check", nil))
	var st model.RestoreCheckStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Last == nil || st.Last.Error != "no" || st.LastSuccess == nil || st.LastSuccess.Tables != 9 {
		t.Fatalf("GET /restore-check = %s", rr.Body)
	}
}
