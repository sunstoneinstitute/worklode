package model

import "time"

// RestoreCheck is the record of one nightly restore: the newest backup plus
// the archived WAL recovered into a temporary database, every table
// compared with the live one, and the copy's storage checked for damage.
type RestoreCheck struct {
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	// OK is true only when the restore finished, every table, sequence and
	// schema object matched, no table or index of the copy is damaged, and the
	// backup it used was recent enough.
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`

	Cluster         string    `json:"cluster"`
	Backup          string    `json:"backup,omitempty"`
	BackupFinished  time.Time `json:"backupFinished,omitzero"`
	TargetLSN       string    `json:"targetLSN,omitempty"`
	RecoverableTime time.Time `json:"recoverableTime,omitzero"` // the live moment the copy was restored to

	// ArchiveDelaySeconds is how long the WAL of that moment took to reach the
	// backup store: the work that would have been lost with the live volume.
	ArchiveDelaySeconds float64 `json:"archiveDelaySeconds,omitempty"`
	// RestoreSeconds runs from asking for the copy until it answers queries.
	RestoreSeconds float64 `json:"restoreSeconds,omitempty"`

	DatabaseBytes int64 `json:"databaseBytes,omitempty"`
	Tables        int   `json:"tables,omitempty"`
	Rows          int64 `json:"rows,omitempty"`
	Sequences     int   `json:"sequences,omitempty"`
	SchemaObjects int   `json:"schemaObjects,omitempty"`

	// Indexes and SoundnessSeconds describe the check of the copy's storage:
	// every page of every table and index, the system catalogs included.
	Indexes          int     `json:"indexes,omitempty"`
	SoundnessSeconds float64 `json:"soundnessSeconds,omitempty"`

	MismatchCount int               `json:"mismatchCount"`
	Mismatches    []RestoreMismatch `json:"mismatches,omitempty"` // the first 50
}

// RestoreMismatch names one object that differs between the live database and
// the restored copy, or that is damaged in the copy. An empty side means the
// object is missing there. It holds names, counts and places, never stored data.
type RestoreMismatch struct {
	Object   string `json:"object"`
	Live     string `json:"live,omitempty"`
	Restored string `json:"restored,omitempty"`
}

// RestoreCheckStatus is what the admin listener's GET /restore-check answers.
type RestoreCheckStatus struct {
	Last        *RestoreCheck `json:"last,omitempty"`
	LastSuccess *RestoreCheck `json:"lastSuccess,omitempty"`
}
