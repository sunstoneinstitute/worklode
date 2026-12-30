package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// WithWALArchiveMetrics reports whether WAL still leaves the live volume, from
// pg_stat_archiver. Pass it only on an instance whose backups are on: with
// backups off, CNPG's archive command reports success for segments it never
// stores, and the timestamps would claim an archive that does not exist.
func WithWALArchiveMetrics(reg prometheus.Registerer) Option {
	return func(s *Store) { reg.MustRegister(&walArchiveCollector{db: s.db.DB}) }
}

var (
	walArchivedDesc = prometheus.NewDesc("worklode_wal_last_archived_timestamp_seconds",
		"When Postgres last archived a WAL segment; 0 when never.", nil, nil)
	walArchiveFailedDesc = prometheus.NewDesc("worklode_wal_last_archive_failure_timestamp_seconds",
		"When archiving a WAL segment last failed; 0 when never.", nil, nil)
)

// walArchiveCollector reads the archiver's state at scrape time. On query
// failure it emits an invalid metric rather than a stale value.
type walArchiveCollector struct{ db *sql.DB }

func (c *walArchiveCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- walArchivedDesc
	ch <- walArchiveFailedDesc
}

func (c *walArchiveCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var archived, failed float64
	if err := c.db.QueryRowContext(ctx, `SELECT
		COALESCE(EXTRACT(EPOCH FROM last_archived_time), 0)::float8,
		COALESCE(EXTRACT(EPOCH FROM last_failed_time), 0)::float8
		FROM pg_stat_archiver`).Scan(&archived, &failed); err != nil {
		ch <- prometheus.NewInvalidMetric(walArchivedDesc, err)
		return
	}
	ch <- prometheus.MustNewConstMetric(walArchivedDesc, prometheus.GaugeValue, archived)
	ch <- prometheus.MustNewConstMetric(walArchiveFailedDesc, prometheus.GaugeValue, failed)
}
