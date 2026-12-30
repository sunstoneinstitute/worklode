package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsTransient(t *testing.T) {
	t.Parallel()
	pg := func(code string) error { return fmt.Errorf("move: %w", &pgconn.PgError{Code: code}) }
	for _, err := range []error{
		pg("40P01"), pg("40001"), pg("53300"), pg("55P03"), pg("57P01"), pg("08006"),
		&net.OpError{Op: "dial", Err: errors.New("refused")}, driver.ErrBadConn, fmt.Errorf("x: %w", sql.ErrConnDone),
	} {
		if !IsTransient(err) {
			t.Errorf("%v (%T) is not transient, want it retried", err, err)
		}
	}
	for _, err := range []error{
		nil, pg("42P01"), pg("22P02"), pg("23505"), pg("57014"), ErrTaskMoved, ErrBadTransition, ErrNotFound,
		context.Canceled, errors.New("bad payload"),
	} {
		if IsTransient(err) {
			t.Errorf("%v is transient, want it to be final", err)
		}
	}
}
