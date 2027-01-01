// Package pgoutage repeats a write while PostgreSQL is away for some seconds
// (GitHub #1395, permanent-failure design, amendment 2026-12-25). The server
// drops its connections when it restarts, and refuses new ones until it is
// back.
//
// It is not in package postgres, whose tests import its users.
package pgoutage

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/persistence"
)

// maxWait is how long: longer than a restart, shorter than the default lease.
var maxWait = 60 * time.Second

// pause is the time between two tries.
var pause = time.Second

// ErrAnswerLost is what the pool returns for a statement that was sent and whose
// connection the server closed before it answered: it may have been committed
// (GitHub #1805). ConnectionLost is true for it, so Repeat and Insert handle it.
var ErrAnswerLost = fmt.Errorf("the database closed the connection before it answered; the statement may have run: %w", io.ErrUnexpectedEOF)

// ConnectionLost reports whether err says that the connection to the server
// broke or could not be made. The statement may have been committed all the
// same. Always false for an error of SQLite.
func ConnectionLost(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "57P01", "57P02", "57P03": // stops, has crashed, is starting
			return true
		}
		return pqErr.Code.Class() == "08"
	}
	// Any network error, also an unknown host: the server was there before, so
	// its container is starting again.
	var netErr *net.OpError
	return errors.As(err, &netErr) || errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// Repeat calls write, and again while the connection is lost, for at
// most maxWait. It ends early with ctx and when stop, which may be nil,
// says so. An earlier try may have been committed, so write must be one that
// can be repeated.
func Repeat(ctx context.Context, stop func() bool, write func() error) error {
	return repeatFor(ctx, maxWait, stop, write)
}

func repeatFor(ctx context.Context, limit time.Duration, stop func() bool, write func() error) error {
	err := write()
	for end := time.Now().Add(limit); ConnectionLost(err) && time.Now().Before(end); err = write() {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
		if stop != nil && stop() {
			return err
		}
	}
	return err
}

// Insert is Repeat for an insert whose row has its id before
// the first try: a repeat that finds the id taken finds its own row.
func Insert(ctx context.Context, stop func() bool, insert func() error) error {
	return InsertFor(ctx, maxWait, stop, insert)
}

// InsertFor is Insert for at most limit, for a write that holds up no work.
func InsertFor(ctx context.Context, limit time.Duration, stop func() bool, insert func() error) error {
	lost := false
	return repeatFor(ctx, limit, stop, func() error {
		err := insert()
		if lost && errors.Is(err, persistence.ErrDuplicateKey) {
			return nil
		}
		lost = lost || ConnectionLost(err)
		return err
	})
}
