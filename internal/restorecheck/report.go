package restorecheck

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"regexp"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
)

// Whoever reads the log, the metrics or GET /restore-check need not be allowed
// to read the database. So a run reports object names, counts and places, and
// nothing that was stored: no value, no message from Postgres (it may quote
// one), no digest (a guess at a small table could be confirmed with it), and no
// number read from a damaged page (it may be a piece of text).
//
// Errors keep to this by construction. failf makes the only errors whose words
// are passed on; publicText reduces any other to its code or its type.

// failure is an error in this package's own words. Arguments of failf must
// themselves be names, counts or places.
type failure struct {
	what  string
	cause error
}

func failf(cause error, format string, args ...any) error {
	return &failure{fmt.Sprintf(format, args...), cause}
}

func (f *failure) Error() string {
	if f.cause == nil {
		return f.what
	}
	if f.what == "" {
		return publicText(f.cause)
	}
	return f.what + ": " + publicText(f.cause)
}

func (f *failure) Unwrap() error { return f.cause }

// publicError makes err safe to print.
func publicError(err error) error {
	if err == nil {
		return nil
	}
	return &failure{cause: err}
}

var (
	sqlState = regexp.MustCompile(`^[0-9A-Z]{5}$`)
	routine  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	badBlock = regexp.MustCompile(`^invalid page in block ([0-9]{1,10}) of relation `)
)

func publicText(err error) string {
	switch err {
	case context.DeadlineExceeded:
		return "timed out"
	case context.Canceled:
		return "the run was stopped"
	case io.EOF, io.ErrUnexpectedEOF:
		return "the connection was closed"
	}
	switch e := err.(type) {
	case *failure:
		return e.Error()
	case *pgconn.PgError:
		return serverText(e)
	case *statusError: // the API server speaks of the manifest, which holds no data
		return e.Error()
	case *url.Error:
		return e.Op + " " + e.URL + ": " + publicText(e.Err)
	case *net.OpError, *net.DNSError, *fs.PathError, *tls.CertificateVerificationError, syscall.Errno:
		return e.Error()
	case *pgconn.ParseConfigError:
		return "the database address cannot be read"
	case *pgconn.ConnectError:
		return "no connection: " + publicText(e.Unwrap())
	case interface{ Unwrap() []error }:
		var parts []string
		for _, part := range e.Unwrap() {
			parts = append(parts, publicText(part))
		}
		return strings.Join(parts, "; ")
	}
	if t, ok := err.(net.Error); ok && t.Timeout() {
		return "timed out"
	}
	if inner := errors.Unwrap(err); inner != nil {
		return publicText(inner)
	}
	return fmt.Sprintf("unexpected error %T", err)
}

// serverText gives the code of a Postgres error, the server function that
// raised it, and the page when one is unreadable.
func serverText(e *pgconn.PgError) string {
	what := "Postgres error"
	switch e.Code {
	case "XX001":
		what = "corrupt data"
	case "XX002":
		what = "corrupt index"
	}
	if m := badBlock.FindStringSubmatch(e.Message); m != nil && e.Code == "XX001" {
		what = "unreadable page, block " + m[1]
	}
	var from []string
	if sqlState.MatchString(e.Code) {
		from = append(from, e.Code)
	}
	if routine.MatchString(e.Routine) {
		from = append(from, e.Routine)
	}
	if len(from) == 0 {
		return what
	}
	return what + " (" + strings.Join(from, ", ") + ")"
}

// unknownObjects stands for objects of the copy that the live database does
// not have. Their names come from the copy's catalogs alone, which may be
// damaged, so they are counted and not named.
const unknownObjects = "objects the live database does not have"

func publicName(known map[string]bool, kind, name string) string {
	if known[name] {
		return kind + " " + name
	}
	return unknownObjects
}
