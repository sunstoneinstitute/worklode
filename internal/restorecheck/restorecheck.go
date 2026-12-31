// Package restorecheck proves the database backups by restoring them: it
// recovers the newest backup and the archived WAL into a temporary database
// cluster, compares every table with the live database at the same WAL
// position, records the result, and removes the copy. docs/backups.md is the
// operator's guide.
package restorecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const (
	lastKey        = "last.json"
	lastSuccessKey = "last-success.json"
	maxMismatches  = 50 // recorded; the count is always complete
)

// Config is one run. Zero durations take the defaults in withDefaults.
type Config struct {
	Cluster string // the live cluster
	DSN     string // the live database, as a read-only role

	// ResultConfigMap is where the outcome is written; lode-server mounts it.
	ResultConfigMap string

	QuietTimeout   time.Duration // finding a moment without a write in flight
	ArchiveTimeout time.Duration // the target's WAL reaching the backup store
	RestoreTimeout time.Duration // the copy coming up and being read
	// SoundnessTimeout covers reading every page of the copy.
	SoundnessTimeout time.Duration
	CleanupTimeout   time.Duration
	MaxBackupAge     time.Duration
	Poll             time.Duration

	// archived is waitArchived; tests replace it, since archive_mode cannot be
	// turned on for one database.
	archived func(ctx context.Context, dsn, segment string, timeout time.Duration) (time.Time, error)
}

func (c Config) withDefaults() Config {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&c.QuietTimeout, 10*time.Minute)
	def(&c.ArchiveTimeout, 15*time.Minute)
	def(&c.RestoreTimeout, 45*time.Minute)
	def(&c.SoundnessTimeout, 30*time.Minute)
	def(&c.CleanupTimeout, 4*time.Minute)
	def(&c.MaxBackupAge, 26*time.Hour)
	def(&c.Poll, 2*time.Second)
	if c.ResultConfigMap == "" {
		c.ResultConfigMap = "worklode-restore-check"
	}
	if c.archived == nil {
		c.archived = waitArchived
	}
	return c
}

// Run performs one restore check. It returns an error when the check failed
// for any reason, a mismatch included, after recording the outcome.
func Run(ctx context.Context, cfg Config, out io.Writer) error {
	k, err := inCluster()
	if err != nil {
		return err
	}
	var owner *jobRef
	if name, uid := os.Getenv("JOB_NAME"), os.Getenv("JOB_UID"); name != "" && uid != "" {
		owner = &jobRef{name: name, uid: uid}
	}
	return run(ctx, k, cfg.withDefaults(), owner, out)
}

// Cleanup removes a copy that a killed run left behind.
func Cleanup(ctx context.Context, cfg Config, out io.Writer) error {
	k, err := inCluster()
	if err != nil {
		return err
	}
	cfg = cfg.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, cfg.CleanupTimeout)
	defer cancel()
	if err := k.deleteCopy(ctx, cfg.Cluster+copySuffix, cfg.Poll); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "no copy of %s is left\n", cfg.Cluster)
	return err
}

func run(ctx context.Context, k *kube, cfg Config, owner *jobRef, out io.Writer) error {
	res := &model.RestoreCheck{StartedAt: time.Now().UTC(), Cluster: cfg.Cluster}
	logf := func(format string, args ...any) {
		fmt.Fprintf(out, time.Now().UTC().Format(time.RFC3339)+" "+format+"\n", args...)
	}
	err := check(ctx, k, cfg, owner, res, logf)
	res.FinishedAt = time.Now().UTC()
	res.OK = err == nil
	if err != nil {
		res.Error = err.Error()
	}
	// Record and report even when the run was cancelled.
	recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if recErr := k.record(recCtx, cfg.ResultConfigMap, res); recErr != nil {
		err = errors.Join(err, fmt.Errorf("record the result: %w", recErr))
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(res)
	return err
}

func check(ctx context.Context, k *kube, cfg Config, owner *jobRef, res *model.RestoreCheck, logf func(string, ...any)) (err error) {
	var live cluster
	if err := k.do(ctx, http.MethodGet, k.path(cnpgAPI, "clusters", cfg.Cluster), nil, &live); err != nil {
		return fmt.Errorf("read the live cluster: %w", err)
	}
	archive, err := archiveOf(&live)
	if err != nil {
		return err
	}
	var backups struct {
		Items []backup `json:"items"`
	}
	if err := k.do(ctx, http.MethodGet, k.path(cnpgAPI, "backups", ""), nil, &backups); err != nil {
		return fmt.Errorf("list backups: %w", err)
	}
	newest, err := newestBackup(backups.Items, &live.Metadata)
	if err != nil {
		return err
	}
	res.Backup, res.BackupFinished = newest.Metadata.Name, newest.Status.StoppedAt
	logf("newest backup: %s, finished %s", res.Backup, res.BackupFinished.Format(time.RFC3339))

	m, err := readLive(ctx, cfg.DSN, cfg.QuietTimeout, logf)
	if err != nil {
		return fmt.Errorf("read the live database: %w", err)
	}
	res.TargetLSN, res.RecoverableTime = m.lsn, m.at
	res.DatabaseBytes, res.Tables, res.Rows = m.contents.bytes, m.contents.tables, m.contents.rows
	res.Sequences, res.SchemaObjects = m.contents.sequences, m.contents.schema
	if res.Tables == 0 {
		return errors.New("the live database has no tables to compare")
	}
	logf("live database read: %d tables, %d rows, %d bytes", res.Tables, res.Rows, res.DatabaseBytes)

	archived, err := cfg.archived(ctx, cfg.DSN, m.segment, cfg.ArchiveTimeout)
	if err != nil {
		return err
	}
	res.ArchiveDelaySeconds = archived.Sub(m.at).Seconds()
	logf("WAL %s archived %.0fs after the target", m.segment, res.ArchiveDelaySeconds)

	name := cfg.Cluster + copySuffix
	cleanup := func() error {
		// Runs after a failure, a timeout and a SIGTERM alike.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.CleanupTimeout)
		defer cancel()
		return k.deleteCopy(c, name, cfg.Poll)
	}
	if err := cleanup(); err != nil {
		return fmt.Errorf("remove a leftover copy: %w", err)
	}
	manifest, err := copyManifest(&live, archive, newest.Status.BackupID, m.lsn, owner)
	if err != nil {
		return err
	}
	defer func() {
		if cErr := cleanup(); cErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the copy: %w", cErr))
			return
		}
		logf("copy removed")
	}()
	started := time.Now()
	if err := k.do(ctx, http.MethodPost, k.path(cnpgAPI, "clusters", ""), manifest, nil); err != nil {
		return fmt.Errorf("create the copy: %w", err)
	}
	logf("restoring into %s", name)
	restoreCtx, cancel := context.WithTimeout(ctx, cfg.RestoreTimeout)
	defer cancel()
	conn, err := k.copyConn(restoreCtx, name, cfg.Poll, false)
	if err != nil {
		return err
	}
	_ = conn.Close(ctx)
	res.RestoreSeconds = time.Since(started).Seconds()
	logf("copy answers queries after %.0fs", res.RestoreSeconds)
	restored, err := readContents(restoreCtx, func(ctx context.Context) (*pgx.Conn, error) {
		return k.copyConn(ctx, name, cfg.Poll, false)
	})
	if err != nil {
		return fmt.Errorf("read the restored copy: %w", err)
	}
	logf("copy read: %d tables, %d rows", restored.tables, restored.rows)
	diff := compare(m.contents, restored)

	// Last, because it installs extensions, which are part of the definitions.
	started = time.Now()
	soundCtx, cancel := context.WithTimeout(ctx, cfg.SoundnessTimeout)
	defer cancel()
	damaged, indexes, err := checkSoundness(soundCtx, func(ctx context.Context) (*pgx.Conn, error) {
		return k.copyConn(ctx, name, cfg.Poll, true)
	})
	res.SoundnessSeconds, res.Indexes = time.Since(started).Seconds(), indexes
	logf("copy's storage checked in %.0fs: %d indexes, %d damaged object(s)", res.SoundnessSeconds, indexes, len(damaged))

	diff = withDamage(diff, damaged)
	res.MismatchCount = len(diff)
	res.Mismatches = diff[:min(len(diff), maxMismatches)]
	if len(diff) > 0 {
		return errors.Join(fmt.Errorf("%d object(s) differ or are damaged in the restored copy, first %s", len(diff), diff[0].Object), err)
	}
	if err != nil {
		return fmt.Errorf("check the copy's storage: %w", err)
	}
	if age := m.at.Sub(res.BackupFinished); age > cfg.MaxBackupAge {
		return fmt.Errorf("contents match, but the newest backup is %s old (limit %s)", age.Round(time.Minute), cfg.MaxBackupAge)
	}
	return nil
}

// copyConn waits for the copy and connects to it: as the application's role,
// or as the superuser whose password the operator made for the copy alone. The
// operator restarts the pod once after recovery to drop the restore sidecar, so
// a refused connection is tried again until the deadline.
func (k *kube) copyConn(ctx context.Context, name string, poll time.Duration, superuser bool) (*pgx.Conn, error) {
	for {
		if err := k.waitHealthy(ctx, name, poll); err != nil {
			return nil, err
		}
		var app, super struct {
			Data struct {
				URI      []byte `json:"uri"`
				Username []byte `json:"username"`
				Password []byte `json:"password"`
			} `json:"data"`
		}
		if err := k.do(ctx, http.MethodGet, k.path("v1", "secrets", name+"-app"), nil, &app); err != nil {
			return nil, fmt.Errorf("read the copy's credentials: %w", err)
		}
		params := map[string]string{}
		if superuser {
			params = soundnessParams
			if err := k.do(ctx, http.MethodGet, k.path("v1", "secrets", name+"-superuser"), nil, &super); err != nil {
				return nil, fmt.Errorf("read the copy's superuser credentials: %w", err)
			}
		}
		cfg, err := parseDSN(string(app.Data.URI), params)
		if err != nil {
			return nil, err
		}
		if superuser {
			cfg.User, cfg.Password = string(super.Data.Username), string(super.Data.Password)
		}
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil {
			var recovering bool
			if err = conn.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&recovering); err == nil && !recovering {
				return conn, nil
			}
			_ = conn.Close(ctx)
			if recovering {
				err = errors.New("the restored copy is still recovering")
			}
		}
		if serr := sleep(ctx, poll); serr != nil {
			return nil, fmt.Errorf("connect to the restored copy: %w", errors.Join(serr, err))
		}
	}
}

func (k *kube) record(ctx context.Context, configMap string, res *model.RestoreCheck) error {
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	data := map[string]string{lastKey: string(b)}
	if res.OK {
		data[lastSuccessKey] = string(b)
	}
	return k.do(ctx, http.MethodPatch, k.path("v1", "configmaps", configMap), map[string]any{"data": data}, nil)
}
