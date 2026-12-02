package store

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

var artifactsTestNow = time.Date(2026, 7, 19, 14, 0, 0, 0, time.UTC)

func openArtifactsStore(t *testing.T) *Store {
	t.Helper()
	return openTaskStore(t)
}

// createArtifact drives CreateArtifact through RecordEvent, source "github".
func createArtifact(t *testing.T, s *Store, a Artifact) (int64, error) {
	t.Helper()
	var id int64
	_, _, err := s.RecordEvent(t.Context(), "github", nextExt(t), "release.published", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			id, err = CreateArtifact(tx, a)
			return err
		})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func defaultArtifact() Artifact {
	return Artifact{
		Kind:      "docker_image",
		Name:      "sunstoneinstitute/demo",
		Version:   "v1.2.3",
		Repo:      "sunstoneinstitute/demo",
		SourceSHA: "abc123",
		BuiltAt:   artifactsTestNow,
	}
}

func TestCreateArtifactUpsertReturnsSameID(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	a := defaultArtifact()

	id1, err := createArtifact(t, s, a)
	if err != nil {
		t.Fatalf("first CreateArtifact: %v", err)
	}

	// Redelivery with a different digest/source_sha updates in place and
	// returns the same id.
	a2 := a
	digest := "sha256:deadbeef"
	a2.Digest = &digest
	a2.SourceSHA = "def456"
	id2, err := createArtifact(t, s, a2)
	if err != nil {
		t.Fatalf("second CreateArtifact: %v", err)
	}
	if id2 != id1 {
		t.Fatalf("CreateArtifact redelivery id: got %d, want %d", id2, id1)
	}

	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM artifacts`).Scan(&count); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if count != 1 {
		t.Fatalf("artifacts count: got %d, want 1", count)
	}

	var gotDigest, gotSourceSHA string
	if err := s.db.QueryRow(`SELECT digest, source_sha FROM artifacts WHERE id = $1`, id1).
		Scan(&gotDigest, &gotSourceSHA); err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if gotDigest != digest || gotSourceSHA != "def456" {
		t.Fatalf("artifact after redelivery: digest=%q source_sha=%q, want %q and def456", gotDigest, gotSourceSHA, digest)
	}
}

// TestCreateArtifactNonRegressing covers the guard on artifacts.built_at: a
// stale delivery must not overwrite a newer build, and must still report the
// existing row's id — the guarded DO UPDATE returns no row, so that id comes
// from the fallback SELECT (WL-198).
func TestCreateArtifactNonRegressing(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)

	newDigest := "sha256:newer"
	a := defaultArtifact()
	a.BuiltAt = artifactsTestNow.Add(time.Hour)
	a.Digest = &newDigest
	a.SourceSHA = "newer-sha"
	id, err := createArtifact(t, s, a)
	if err != nil {
		t.Fatalf("seed artifact: %v", err)
	}

	staleDigest := "sha256:older"
	stale := defaultArtifact()
	stale.BuiltAt = artifactsTestNow
	stale.Digest = &staleDigest
	stale.SourceSHA = "older-sha"
	staleID, err := createArtifact(t, s, stale)
	if err != nil {
		t.Fatalf("stale CreateArtifact: %v", err)
	}
	if staleID != id {
		t.Fatalf("stale CreateArtifact id: got %d, want the existing %d", staleID, id)
	}

	var gotDigest, gotSourceSHA string
	if err := s.db.QueryRow(`SELECT digest, source_sha FROM artifacts WHERE id = $1`, id).
		Scan(&gotDigest, &gotSourceSHA); err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if gotDigest != newDigest || gotSourceSHA != "newer-sha" {
		t.Fatalf("artifact after stale upsert: digest=%q source_sha=%q, want %q and newer-sha", gotDigest, gotSourceSHA, newDigest)
	}

	// A newer build applies.
	newestDigest := "sha256:newest"
	newest := defaultArtifact()
	newest.BuiltAt = artifactsTestNow.Add(2 * time.Hour)
	newest.Digest = &newestDigest
	newest.SourceSHA = "newest-sha"
	newestID, err := createArtifact(t, s, newest)
	if err != nil {
		t.Fatalf("newer CreateArtifact: %v", err)
	}
	if newestID != id {
		t.Fatalf("newer CreateArtifact id: got %d, want %d", newestID, id)
	}
	if err := s.db.QueryRow(`SELECT digest, source_sha FROM artifacts WHERE id = $1`, id).
		Scan(&gotDigest, &gotSourceSHA); err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if gotDigest != newestDigest || gotSourceSHA != "newest-sha" {
		t.Fatalf("artifact after newer upsert: digest=%q source_sha=%q, want %q and newest-sha", gotDigest, gotSourceSHA, newestDigest)
	}
}

func TestArtifactsBySourceSHA(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	a1 := defaultArtifact()
	a2 := defaultArtifact()
	a2.Kind = "git_tag"
	a2.Name = "release"
	a2.Version = "v1.2.3"
	a3 := defaultArtifact()
	a3.Version = "v2.0.0"
	a3.SourceSHA = "other-sha"

	for _, a := range []Artifact{a1, a2, a3} {
		if _, err := createArtifact(t, s, a); err != nil {
			t.Fatalf("createArtifact: %v", err)
		}
	}

	got, err := s.ArtifactsBySourceSHA(t.Context(), "abc123")
	if err != nil {
		t.Fatalf("ArtifactsBySourceSHA: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ArtifactsBySourceSHA: got %d artifacts, want 2", len(got))
	}

	none, err := s.ArtifactsBySourceSHA(t.Context(), "nonexistent")
	if err != nil {
		t.Fatalf("ArtifactsBySourceSHA nonexistent: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("ArtifactsBySourceSHA nonexistent: got %d, want 0", len(none))
	}
}

func TestFindArtifactByImage(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	a := defaultArtifact()
	a.Name = "registry.example.com/sunstone/demo"
	a.Version = "v1.2.3"
	if _, err := createArtifact(t, s, a); err != nil {
		t.Fatalf("createArtifact: %v", err)
	}

	got, err := s.FindArtifactByImage(t.Context(), "registry.example.com/sunstone/demo:v1.2.3")
	if err != nil {
		t.Fatalf("FindArtifactByImage: %v", err)
	}
	if got.Name != a.Name || got.Version != a.Version || got.Kind != "docker_image" {
		t.Fatalf("FindArtifactByImage: got %+v", got)
	}

	if _, err := s.FindArtifactByImage(t.Context(), "registry.example.com/sunstone/demo:v9.9.9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FindArtifactByImage wrong tag: want ErrNotFound, got %v", err)
	}
	if _, err := s.FindArtifactByImage(t.Context(), "registry.example.com/other/image:v1.2.3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FindArtifactByImage wrong name: want ErrNotFound, got %v", err)
	}
	if _, err := s.FindArtifactByImage(t.Context(), "no-tag-here"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FindArtifactByImage no tag: want ErrNotFound, got %v", err)
	}
}

// artifactByDigest drives ArtifactByDigest inside its own RecordEvent
// transaction, since it is tx-scoped.
func artifactByDigest(t *testing.T, s *Store, digest string) *Artifact {
	t.Helper()
	var got *Artifact
	_, _, err := s.RecordEvent(t.Context(), "flux", nextExt(t), "lookup", nil,
		func(tx *sql.Tx, _ int64) error {
			var err error
			got, err = ArtifactByDigest(tx, digest)
			return err
		})
	if err != nil {
		t.Fatalf("ArtifactByDigest: %v", err)
	}
	return got
}

func TestArtifactByDigest(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	digest := "sha256:feed00"
	a := defaultArtifact()
	a.Digest = &digest
	if _, err := createArtifact(t, s, a); err != nil {
		t.Fatalf("createArtifact: %v", err)
	}

	got := artifactByDigest(t, s, digest)
	if got == nil || got.SourceSHA != a.SourceSHA {
		t.Fatalf("ArtifactByDigest = %+v, want the seeded artifact", got)
	}
}

func TestArtifactByDigestNoneFound(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	got := artifactByDigest(t, s, "sha256:absent")
	if got != nil {
		t.Fatalf("ArtifactByDigest = %+v, want nil", got)
	}
}

func TestArtifactsBySourceSHAKindOrder(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)
	a := defaultArtifact()
	id, err := createArtifact(t, s, a)
	if err != nil {
		t.Fatalf("createArtifact: %v", err)
	}
	got, err := s.ArtifactsBySourceSHA(t.Context(), a.SourceSHA)
	if err != nil {
		t.Fatalf("ArtifactsBySourceSHA: %v", err)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("ArtifactsBySourceSHA: got %+v, want id %d", got, id)
	}
	if !reflect.DeepEqual(got[0].Kind, a.Kind) {
		t.Fatalf("ArtifactsBySourceSHA kind: got %q, want %q", got[0].Kind, a.Kind)
	}
}

// TestArtifactsBySourceSHAs covers the bulk reader: one query answers every
// sha, and each group matches what ArtifactsBySourceSHA returns.
func TestArtifactsBySourceSHAs(t *testing.T) {
	t.Parallel()
	s := openArtifactsStore(t)

	a1 := defaultArtifact()
	a2 := defaultArtifact()
	a2.Kind = "git_tag"
	a2.Name = "release"
	a3 := defaultArtifact()
	a3.Version = "v2.0.0"
	a3.SourceSHA = "other-sha"
	for _, a := range []Artifact{a1, a2, a3} {
		if _, err := createArtifact(t, s, a); err != nil {
			t.Fatalf("createArtifact: %v", err)
		}
	}

	shas := []string{"abc123", "other-sha", "absent-sha"}
	got, err := s.ArtifactsBySourceSHAs(t.Context(), shas)
	if err != nil {
		t.Fatalf("ArtifactsBySourceSHAs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ArtifactsBySourceSHAs: got %d keys, want 2 (absent-sha must be absent)", len(got))
	}
	for _, sha := range shas {
		want, err := s.ArtifactsBySourceSHA(t.Context(), sha)
		if err != nil {
			t.Fatalf("ArtifactsBySourceSHA %s: %v", sha, err)
		}
		if !reflect.DeepEqual(got[sha], want) {
			t.Fatalf("ArtifactsBySourceSHAs[%s] = %v, want %v", sha, got[sha], want)
		}
	}

	empty, err := s.ArtifactsBySourceSHAs(t.Context(), nil)
	if err != nil {
		t.Fatalf("ArtifactsBySourceSHAs(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("ArtifactsBySourceSHAs(nil): got %v, want empty non-nil map", empty)
	}
}
