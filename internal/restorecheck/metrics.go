package restorecheck

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Status reads the outcomes the CronJob recorded. dir is the mounted result
// ConfigMap; a key that is not there yet leaves its half nil.
func Status(dir string) (model.RestoreCheckStatus, error) {
	var st model.RestoreCheckStatus
	var err error
	if st.Last, err = readResult(filepath.Join(dir, lastKey)); err != nil {
		return st, err
	}
	st.LastSuccess, err = readResult(filepath.Join(dir, lastSuccessKey))
	return st, err
}

func readResult(path string) (*model.RestoreCheck, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r model.RestoreCheck
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Handler answers GET /restore-check on the admin listener with the last run
// and the last successful one.
func Handler(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		st, err := Status(dir)
		if err != nil {
			http.Error(w, "the recorded result cannot be read", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	})
}

func desc(name, help string) *prometheus.Desc { return prometheus.NewDesc(name, help, nil, nil) }

var (
	descLastRun     = desc("worklode_restore_check_last_run_timestamp_seconds", "When the last restore check finished; 0 when none has run.")
	descLastSuccess = desc("worklode_restore_check_last_success_timestamp_seconds", "When a restored backup last matched the live database; 0 when none has.")
	descLastOK      = desc("worklode_restore_check_last_run_ok", "1 when the last restore check passed, 0 when it failed.")
	descRecoverable = desc("worklode_restore_check_recoverable_timestamp_seconds", "The newest moment proven recoverable by the last successful restore check.")
	descBackup      = desc("worklode_restore_check_backup_timestamp_seconds", "When the backup restored by the last successful check was finished.")
	descDuration    = desc("worklode_restore_check_restore_duration_seconds", "Time from asking for the copy until it answered queries, in the last successful check.")
	descDelay       = desc("worklode_restore_check_archive_delay_seconds", "Time the target's WAL took to reach the backup store, in the last successful check.")
	descTables      = desc("worklode_restore_check_tables_compared", "Tables compared in the last restore check.")
	descRows        = desc("worklode_restore_check_rows_compared", "Rows compared in the last restore check.")
	descIndexes     = desc("worklode_restore_check_indexes_checked", "Indexes of the copy checked for damage in the last restore check.")
	descSoundness   = desc("worklode_restore_check_soundness_duration_seconds", "Time taken to check the copy's tables and indexes for damage, in the last restore check.")
	descMismatches  = desc("worklode_restore_check_mismatches", "Objects that differed or were damaged in the last restore check.")
)

// collector reads the recorded restore checks at scrape time: the CronJob's
// pod is gone long before anything could scrape it.
type collector struct{ dir string }

// RegisterMetrics exposes the results mounted at dir; an empty dir, an
// instance without backups, registers nothing.
func RegisterMetrics(reg prometheus.Registerer, dir string) {
	if reg == nil || dir == "" {
		return
	}
	reg.MustRegister(&collector{dir: dir})
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descLastRun, descLastSuccess, descLastOK, descRecoverable, descBackup,
		descDuration, descDelay, descTables, descRows, descIndexes, descSoundness, descMismatches} {
		ch <- d
	}
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v)
	}
	stamp := func(d *prometheus.Desc, t time.Time) {
		if t.IsZero() {
			gauge(d, 0)
			return
		}
		gauge(d, float64(t.UnixMilli())/1000)
	}

	st, err := Status(c.dir)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(descLastRun, err)
		return
	}
	var last, ok model.RestoreCheck
	if st.Last != nil {
		last = *st.Last
	}
	if st.LastSuccess != nil {
		ok = *st.LastSuccess
	}
	stamp(descLastRun, last.FinishedAt)
	stamp(descLastSuccess, ok.FinishedAt)
	passed := 0.0
	if last.OK {
		passed = 1
	}
	gauge(descLastOK, passed)
	stamp(descRecoverable, ok.RecoverableTime)
	stamp(descBackup, ok.BackupFinished)
	gauge(descDuration, ok.RestoreSeconds)
	gauge(descDelay, ok.ArchiveDelaySeconds)
	gauge(descTables, float64(last.Tables))
	gauge(descRows, float64(last.Rows))
	gauge(descIndexes, float64(last.Indexes))
	gauge(descSoundness, last.SoundnessSeconds)
	gauge(descMismatches, float64(last.MismatchCount))
}
