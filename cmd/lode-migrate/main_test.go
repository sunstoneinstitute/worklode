package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunRequiresMigrationsPath(t *testing.T) {
	t.Setenv("LODE_DSN", "")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), nil, &stdout, &stderr); code != 1 {
		t.Fatalf("run without --migrations-path = %d, want 1", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `required flag(s) "migrations-path" not set`) || strings.Contains(stderr.String(), "DSN") {
		t.Fatalf("stdout=%q stderr=%q, want only the required-path diagnostic on stderr", stdout.String(), stderr.String())
	}
}

func TestRunValidatesDSNAfterMigrationsPath(t *testing.T) {
	t.Setenv("LODE_DSN", "")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--migrations-path", "migrations"}, &stdout, &stderr); code == 0 {
		t.Fatal("run without a DSN succeeded")
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "no DSN") {
		t.Fatalf("stdout=%q stderr=%q, want DSN diagnostic on stderr", stdout.String(), stderr.String())
	}
}

// The restore check runs instead of a migration, and only inside the cluster
// whose backups it restores.
func TestRestoreCheckNeedsACluster(t *testing.T) {
	t.Setenv("LODE_DSN", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, flag := range []string{"--restore-check", "--restore-check-cleanup"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{flag, "worklode-postgres"}, &stdout, &stderr); code != 1 {
			t.Errorf("%s outside a cluster = %d, want 1", flag, code)
		}
		if !strings.Contains(stderr.String(), "only inside a Kubernetes pod") {
			t.Errorf("%s stderr = %q", flag, stderr.String())
		}
	}
}
