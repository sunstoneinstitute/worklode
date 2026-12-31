package githubauth_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
)

func TestBlobSHA(t *testing.T) {
	rc, rec := newRepoFileClient(t, map[string]func(http.ResponseWriter, *http.Request){
		"/repos/acme/app/contents/internal/a b.go": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"type":"file","sha":"b10b","encoding":"none","content":""}`)
		},
		"/repos/acme/app/contents/internal": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"type":"dir","sha":"7ree","entries":[]}`)
		},
		"/repos/acme/app/contents/broken": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
	})
	sha, err := rc.BlobSHA(t.Context(), "c0ffee", "internal/a b.go")
	if err != nil || sha != "b10b" {
		t.Fatalf("BlobSHA = %q, %v, want b10b", sha, err)
	}
	if ref := rec.last().query.Get("ref"); ref != "c0ffee" {
		t.Errorf("ref = %q, want the commit", ref)
	}
	for _, path := range []string{"internal", "gone.go"} {
		if _, err := rc.BlobSHA(t.Context(), "c0ffee", path); !errors.Is(err, githubauth.ErrContentNotFound) {
			t.Errorf("BlobSHA(%q) = %v, want ErrContentNotFound", path, err)
		}
	}
	if _, err := rc.BlobSHA(t.Context(), "c0ffee", "broken"); err == nil || errors.Is(err, githubauth.ErrContentNotFound) {
		t.Errorf("BlobSHA on a 500 = %v, want an error other than ErrContentNotFound", err)
	}

	// A path that leaves the contents endpoint never reaches GitHub.
	before := len(rec.all())
	for _, path := range []string{"", ".", "/etc", "../../other/contents/x", "a/../../b"} {
		if _, err := rc.BlobSHA(t.Context(), "c0ffee", path); !errors.Is(err, githubauth.ErrContentNotFound) {
			t.Errorf("BlobSHA(%q) = %v, want ErrContentNotFound", path, err)
		}
	}
	if got := len(rec.all()); got != before {
		t.Errorf("invalid paths made %d requests", got-before)
	}
}

func TestDiffFromDefault(t *testing.T) {
	const diff = "diff --git a/f b/f\n"
	rc, _ := newRepoFileClient(t, map[string]func(http.ResponseWriter, *http.Request){
		"/repos/acme/app": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"default_branch":"trunk"}`)
		},
		"/repos/acme/app/compare/trunk...c0ffee": func(w http.ResponseWriter, r *http.Request) {
			if a := r.Header.Get("Accept"); a != "application/vnd.github.diff" {
				t.Errorf("Accept = %q, want the diff media type", a)
			}
			io.WriteString(w, diff)
		},
		"/repos/acme/app/compare/trunk...b16": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, strings.Repeat("x", 10<<20+1))
		},
		"/repos/acme/app/compare/release...c0ffee": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotAcceptable) // GitHub's answer to a diff it does not make
		},
	})
	if got, err := rc.DiffFromDefault(t.Context(), "c0ffee"); err != nil || got != diff {
		t.Errorf("DiffFromDefault = %q, %v, want %q", got, err, diff)
	}
	if _, err := rc.DiffFromDefault(t.Context(), "dead"); !errors.Is(err, githubauth.ErrContentNotFound) {
		t.Errorf("unknown commit = %v, want ErrContentNotFound", err)
	}
	if _, err := rc.Diff(t.Context(), "release", "c0ffee"); !errors.Is(err, githubauth.ErrDiffTooLarge) {
		t.Errorf("a diff GitHub refuses = %v, want ErrDiffTooLarge", err)
	}
	if got, err := rc.DiffFromDefault(t.Context(), "b16"); !errors.Is(err, githubauth.ErrDiffTooLarge) || got != "" {
		t.Errorf("diff over the cap = %d bytes, %v, want an error and no partial diff", len(got), err)
	}
}
