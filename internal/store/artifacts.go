package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Artifact is one built, versioned unit deployed elsewhere: a Docker image,
// a PyPI package, a git tag, or a binary release.
type Artifact struct {
	ID        int64
	Kind      string
	Name      string
	Version   string
	Digest    *string
	Repo      string
	SourceSHA string
	BuiltAt   time.Time
}

// CreateArtifact inserts a new artifact, or on redelivery (same kind, name,
// version) updates digest and source_sha in place. Returns the artifact's
// id either way. The update is guarded on built_at so a stale delivery
// cannot regress the row — see UpsertPR (changes.go) for the guard's
// rationale.
func CreateArtifact(tx *sql.Tx, a Artifact) (int64, error) {
	var digest sql.NullString
	if a.Digest != nil {
		digest = sql.NullString{String: *a.Digest, Valid: true}
	}
	var builtAt sql.NullTime
	if !a.BuiltAt.IsZero() {
		builtAt = sql.NullTime{Time: a.BuiltAt.UTC(), Valid: true}
	}

	// A guarded DO UPDATE produces no row when the guard rejects the write,
	// so RETURNING yields ErrNoRows and the id has to be looked up — same
	// shape as AppendMainCommit's DO NOTHING path (delivery.go).
	var id int64
	err := tx.QueryRow(
		`INSERT INTO artifacts (kind, name, version, digest, repo, source_sha, built_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (kind, name, version) DO UPDATE SET
		   digest = excluded.digest,
		   repo = excluded.repo,
		   source_sha = excluded.source_sha,
		   built_at = excluded.built_at
		 WHERE coalesce(excluded.built_at, '-infinity') >= coalesce(artifacts.built_at, '-infinity')
		 RETURNING id`,
		a.Kind, a.Name, a.Version, digest, a.Repo, a.SourceSHA, builtAt,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(
			`SELECT id FROM artifacts WHERE kind = $1 AND name = $2 AND version = $3`,
			a.Kind, a.Name, a.Version).Scan(&id)
	}
	if err != nil {
		return 0, fmt.Errorf("upsert artifact %s/%s@%s: %w", a.Kind, a.Name, a.Version, err)
	}
	return id, nil
}

// artifactColumns is the SELECT list scanArtifact expects, in order.
const artifactColumns = `id, kind, name, version, digest, repo, source_sha, built_at`

func scanArtifact(row rowScanner) (*Artifact, error) {
	var a Artifact
	var digest, repo, sourceSHA sql.NullString
	var builtAt sql.NullTime
	if err := row.Scan(&a.ID, &a.Kind, &a.Name, &a.Version, &digest, &repo, &sourceSHA, &builtAt); err != nil {
		return nil, err
	}
	if digest.Valid {
		a.Digest = &digest.String
	}
	a.Repo = repo.String
	a.SourceSHA = sourceSHA.String
	if builtAt.Valid {
		a.BuiltAt = builtAt.Time.UTC()
	}
	return &a, nil
}

// AllArtifactsByID returns every artifacts row keyed by id, for the deploy
// deriver.
func (s *Store) AllArtifactsByID(ctx context.Context) (map[int64]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+artifactColumns+` FROM artifacts`)
	if err != nil {
		return nil, fmt.Errorf("all artifacts by id: %w", err)
	}
	defer rows.Close()
	out := map[int64]Artifact{}
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, fmt.Errorf("scan artifact: %w", err)
		}
		out[a.ID] = *a
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("all artifacts by id: %w", err)
	}
	return out, nil
}

// ArtifactsBySourceSHA returns every artifact built from sourceSHA, ordered
// by id.
func (s *Store) ArtifactsBySourceSHA(ctx context.Context, sha string) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+artifactColumns+` FROM artifacts WHERE source_sha = $1 ORDER BY id`, sha)
	if err != nil {
		return nil, fmt.Errorf("artifacts by source sha %s: %w", sha, err)
	}
	return collectRows(rows, fmt.Sprintf("artifacts by source sha %s", sha), byValue(scanArtifact))
}

// ArtifactsBySourceSHAs is the bulk form of ArtifactsBySourceSHA: the
// artifacts built from every sha in one query, keyed by source_sha. SHAs with
// no artifacts are absent from the map; shas is empty-safe. Order within each
// slice matches ArtifactsBySourceSHA.
func (s *Store) ArtifactsBySourceSHAs(ctx context.Context, shas []string) (map[string][]Artifact, error) {
	if len(shas) == 0 {
		return map[string][]Artifact{}, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+artifactColumns+` FROM artifacts WHERE source_sha = ANY($1) ORDER BY source_sha, id`, shas)
	if err != nil {
		return nil, fmt.Errorf("artifacts by %d source shas: %w", len(shas), err)
	}
	return groupRows(rows, fmt.Sprintf("artifacts by %d source shas", len(shas)),
		func(r rowScanner) (string, Artifact, error) {
			a, err := scanArtifact(r)
			if err != nil {
				return "", Artifact{}, err
			}
			return a.SourceSHA, *a, nil
		})
}

// ArtifactByDigest looks up an artifact by its OCI digest inside the given
// transaction, for callers (the Flux webhook) that must resolve it
// atomically with the rest of their apply. Returns nil if no artifact
// matches. Several artifacts can share a digest (the same image published
// under two tags); the newest one (highest id) wins.
func ArtifactByDigest(tx *sql.Tx, digest string) (*Artifact, error) {
	row := tx.QueryRow(
		`SELECT `+artifactColumns+` FROM artifacts WHERE digest = $1 ORDER BY id DESC LIMIT 1`,
		digest)
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("artifact by digest %s: %w", digest, err)
	}
	return a, nil
}

// splitImage splits an image reference "registry/name:tag" into
// (name-without-tag, tag). ok is false if there is no ":" tag separator
// after the last "/" (so a registry port, e.g. "host:5000/name", is not
// mistaken for a tag).
func splitImage(image string) (name, tag string, ok bool) {
	slash := strings.LastIndex(image, "/")
	tail := image
	prefix := ""
	if slash >= 0 {
		tail = image[slash+1:]
		prefix = image[:slash+1]
	}
	colon := strings.LastIndex(tail, ":")
	if colon < 0 {
		return "", "", false
	}
	return prefix + tail[:colon], tail[colon+1:], true
}

// FindArtifactByImage looks up a docker_image artifact by an image
// reference "registry/name:tag" (matching name to name and tag to
// version). Returns ErrNotFound if image has no tag or no matching
// artifact exists.
func (s *Store) FindArtifactByImage(ctx context.Context, image string) (*Artifact, error) {
	name, tag, ok := splitImage(image)
	if !ok {
		return nil, fmt.Errorf("image %q has no tag: %w", image, ErrNotFound)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+artifactColumns+` FROM artifacts WHERE kind = 'docker_image' AND name = $1 AND version = $2`,
		name, tag)
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("image %s: %w", image, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("find artifact by image %s: %w", image, err)
	}
	return a, nil
}
