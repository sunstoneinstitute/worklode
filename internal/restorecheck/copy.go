package restorecheck

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"
)

const (
	cnpgAPI      = "postgresql.cnpg.io/v1"
	barmanPlugin = "barman-cloud.cloudnative-pg.io"

	// copySuffix is appended to the live cluster's name. The Role that ships
	// with the CronJob names the resulting cluster, so it can delete no other.
	copySuffix = "-restore-check"
	copyLabel  = "worklode.sunstone.institute/restore-check"

	phaseHealthy       = "Cluster in healthy state"
	phaseUnrecoverable = "Cluster is unrecoverable and needs manual intervention"
)

type metadata struct {
	Name              string            `json:"name"`
	UID               string            `json:"uid"`
	Labels            map[string]string `json:"labels"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
}

type databaseOwner struct {
	Database string `json:"database"`
	Owner    string `json:"owner"`
}

type pluginRef struct {
	Name          string            `json:"name"`
	Enabled       *bool             `json:"enabled,omitempty"`
	IsWALArchiver *bool             `json:"isWALArchiver,omitempty"`
	Parameters    map[string]string `json:"parameters,omitempty"`
}

type cluster struct {
	Metadata metadata `json:"metadata"`
	Spec     struct {
		ImageName        string            `json:"imageName"`
		ImagePullSecrets []json.RawMessage `json:"imagePullSecrets"`
		Storage          struct {
			Size string `json:"size"`
		} `json:"storage"`
		WALStorage *struct {
			Size string `json:"size"`
		} `json:"walStorage"`
		PostgreSQL struct {
			Parameters map[string]string `json:"parameters"`
		} `json:"postgresql"`
		Bootstrap struct {
			InitDB   *databaseOwner `json:"initdb"`
			Recovery *databaseOwner `json:"recovery"`
		} `json:"bootstrap"`
		Plugins []pluginRef `json:"plugins"`
	} `json:"spec"`
	Status struct {
		Phase          string `json:"phase"`
		ReadyInstances int    `json:"readyInstances"`
	} `json:"status"`
}

type backup struct {
	Metadata metadata `json:"metadata"`
	Spec     struct {
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster"`
	} `json:"spec"`
	Status struct {
		Phase     string    `json:"phase"`
		BackupID  string    `json:"backupId"`
		StoppedAt time.Time `json:"stoppedAt"`
	} `json:"status"`
}

// archiveOf returns the plugin parameters the live cluster archives through,
// so the check always reads the archive the live cluster writes.
func archiveOf(live *cluster) (map[string]string, error) {
	for _, p := range live.Spec.Plugins {
		if p.Name != barmanPlugin || (p.Enabled != nil && !*p.Enabled) {
			continue
		}
		if p.IsWALArchiver == nil || !*p.IsWALArchiver || p.Parameters["barmanObjectName"] == "" {
			break
		}
		server := p.Parameters["serverName"]
		if server == "" {
			server = live.Metadata.Name
		}
		return map[string]string{"barmanObjectName": p.Parameters["barmanObjectName"], "serverName": server}, nil
	}
	return nil, failf(nil, "cluster %s does not archive its WAL through %s: backups are off", live.Metadata.Name, barmanPlugin)
}

// newestBackup returns the most recently finished completed backup of the live
// cluster. A cluster rebuilt from its archive keeps its name and writes a new
// archive, so backups older than the cluster are in one it does not use.
func newestBackup(items []backup, live *metadata) (*backup, error) {
	var newest *backup
	for i := range items {
		b := &items[i]
		if b.Spec.Cluster.Name != live.Name || b.Status.Phase != "completed" || b.Status.BackupID == "" ||
			b.Status.StoppedAt.Before(live.CreationTimestamp) {
			continue
		}
		if newest == nil || b.Status.StoppedAt.After(newest.Status.StoppedAt) {
			newest = b
		}
	}
	if newest == nil {
		return nil, failf(nil, "cluster %s has no completed backup", live.Name)
	}
	return newest, nil
}

// copyManifest describes the temporary cluster. It has no spec.plugins and no
// spec.backup, so it archives nowhere and can write nothing to the live
// cluster's backup path; the archive appears only as a recovery source.
func copyManifest(live *cluster, archive map[string]string, backupID, lsn string, owner *jobRef) (map[string]any, error) {
	db := live.Spec.Bootstrap.InitDB
	if db == nil || db.Database == "" {
		db = live.Spec.Bootstrap.Recovery
	}
	if db == nil || db.Database == "" || db.Owner == "" {
		return nil, failf(nil, "cluster %s does not name its database and owner", live.Metadata.Name)
	}
	meta := map[string]any{
		"name":   live.Metadata.Name + copySuffix,
		"labels": map[string]string{copyLabel: "true"},
		// The annotation tells the clusters' monitoring, which looks for
		// databases without a scheduled backup, that this one needs none.
		"annotations": map[string]string{"backup.sunstone.institute/exempt": "temporary copy made by the nightly restore check"},
	}
	if owner != nil {
		// Deleting the Job deletes the copy, even when the pod was killed.
		meta["ownerReferences"] = []map[string]any{{"apiVersion": "batch/v1", "kind": "Job", "name": owner.name, "uid": owner.uid}}
	}
	spec := map[string]any{
		"instances": 1,
		"imageName": live.Spec.ImageName,
		// Checking the storage needs a superuser. The operator makes a password
		// for the copy alone; the live cluster's setting stays as it is.
		"enableSuperuserAccess": true,
		"storage":               map[string]any{"size": live.Spec.Storage.Size},
		"resources": map[string]any{
			"requests": map[string]string{"memory": "256Mi", "cpu": "100m"},
			"limits":   map[string]string{"memory": "1Gi", "cpu": "1"},
		},
		"bootstrap": map[string]any{"recovery": map[string]any{
			"source":   "live",
			"database": db.Database,
			"owner":    db.Owner,
			// exclusive: stop before the record that starts at the target. That
			// record was written after the live database was read.
			"recoveryTarget": map[string]any{"backupID": backupID, "targetLSN": lsn, "exclusive": true},
		}},
		"externalClusters": []map[string]any{{
			"name":   "live",
			"plugin": map[string]any{"name": barmanPlugin, "parameters": archive},
		}},
	}
	if live.Spec.WALStorage != nil {
		spec["walStorage"] = map[string]any{"size": live.Spec.WALStorage.Size}
	}
	if len(live.Spec.ImagePullSecrets) > 0 {
		spec["imagePullSecrets"] = live.Spec.ImagePullSecrets
	}
	// Reading a damaged table can raise errors that quote it, so the copy's own
	// log leaves errors out. LOG and FATAL stay, which tell how recovery went.
	parameters := map[string]string{}
	maps.Copy(parameters, live.Spec.PostgreSQL.Parameters)
	maps.Copy(parameters, map[string]string{
		"log_min_messages": "log", "log_min_error_statement": "panic", "log_error_verbosity": "terse",
	})
	spec["postgresql"] = map[string]any{"parameters": parameters}
	return map[string]any{"apiVersion": cnpgAPI, "kind": "Cluster", "metadata": meta, "spec": spec}, nil
}

type jobRef struct{ name, uid string }

// deleteCopy removes the temporary cluster with its volume and waits until it
// is gone. It refuses any cluster that this check did not make.
func (k *kube) deleteCopy(ctx context.Context, name string, poll time.Duration) error {
	if !strings.HasSuffix(name, copySuffix) || name == copySuffix {
		return failf(nil, "refusing to delete cluster %q: not a restore-check copy", name)
	}
	path := k.path(cnpgAPI, "clusters", name)
	for {
		var c cluster
		err := k.do(ctx, http.MethodGet, path, nil, &c)
		if isStatus(err, http.StatusNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if c.Metadata.Labels[copyLabel] != "true" {
			return failf(nil, "refusing to delete cluster %q: it lacks the label %s", name, copyLabel)
		}
		if c.Metadata.DeletionTimestamp == nil {
			err := k.do(ctx, http.MethodDelete, path, map[string]any{
				"apiVersion": "v1", "kind": "DeleteOptions",
				// Foreground: the cluster object goes last, so a 404 means the
				// pod and the volume claim are gone too.
				"propagationPolicy": "Foreground",
				"preconditions":     map[string]string{"uid": c.Metadata.UID},
			}, nil)
			if err != nil && !isStatus(err, http.StatusNotFound) {
				return err
			}
		}
		if err := sleep(ctx, poll); err != nil {
			return failf(err, "cluster %s is still being deleted", name)
		}
	}
}

func (k *kube) waitHealthy(ctx context.Context, name string, poll time.Duration) error {
	var last string // the operator's reason is left out: it may quote Postgres
	for {
		var c cluster
		if err := k.do(ctx, http.MethodGet, k.path(cnpgAPI, "clusters", name), nil, &c); err != nil {
			if ctx.Err() == nil {
				return err
			}
		} else {
			last = c.Status.Phase
			if c.Status.Phase == phaseHealthy && c.Status.ReadyInstances > 0 {
				return nil
			}
			if c.Status.Phase == phaseUnrecoverable {
				return failf(nil, "the copy could not be recovered")
			}
		}
		if err := sleep(ctx, poll); err != nil {
			return failf(err, "the copy did not come up (last phase: %q)", last)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return failf(nil, "timed out")
		}
		return failf(nil, "the run was stopped")
	case <-time.After(d):
		return nil
	}
}
