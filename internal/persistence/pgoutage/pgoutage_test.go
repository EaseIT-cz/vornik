package pgoutage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1395 (permanent-failure design, amendment 2026-12-25).

var errReset1395 = fmt.Errorf("write: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET})

func TestConnectionLost_1395(t *testing.T) {
	for _, err := range []error{errReset1395, io.EOF,
		&net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "db"}},
		&pq.Error{Code: "57P01"}, &pq.Error{Code: "57P02"}, &pq.Error{Code: "57P03"}, &pq.Error{Code: "08006"}} {
		if !ConnectionLost(err) {
			t.Errorf("ConnectionLost(%v) = false", err)
		}
	}
	for _, err := range []error{nil, sqlitetest.BusyError(t), context.Canceled, context.DeadlineExceeded,
		persistence.ErrNotFound, persistence.ErrDuplicateKey, &pq.Error{Code: "40001"}, &pq.Error{Code: "57014"}, &pq.Error{Code: "53300"}} {
		if ConnectionLost(err) {
			t.Errorf("ConnectionLost(%v) = true", err)
		}
	}
}

// fastOutage1395 shortens the waits.
func fastOutage1395(t *testing.T, wait time.Duration) {
	w, p := maxWait, pause
	maxWait, pause = wait, time.Millisecond
	t.Cleanup(func() { maxWait, pause = w, p })
}

func TestRepeat_1395(t *testing.T) {
	fastOutage1395(t, 50*time.Millisecond)
	calls := 0
	failing := func(n int, err error) func() error {
		calls = 0
		return func() error {
			if calls++; calls <= n {
				return err
			}
			return nil
		}
	}
	ctx := context.Background()
	if err := Repeat(ctx, nil, failing(3, errReset1395)); err != nil || calls != 4 {
		t.Errorf("back after 3 tries: %v after %d calls", err, calls)
	}
	if err := Repeat(ctx, nil, failing(3, persistence.ErrNotFound)); !errors.Is(err, persistence.ErrNotFound) || calls != 1 {
		t.Errorf("another error: %v after %d calls, want it at once", err, calls)
	}
	begin := time.Now()
	if err := Repeat(ctx, nil, failing(1<<30, errReset1395)); !ConnectionLost(err) || calls < 2 || time.Since(begin) < maxWait {
		t.Errorf("never back: %v after %d calls and %s", err, calls, time.Since(begin))
	}
	if err := Repeat(ctx, func() bool { return true }, failing(3, errReset1395)); !ConnectionLost(err) || calls != 1 {
		t.Errorf("shutdown: %v after %d calls", err, calls)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	pause = time.Hour
	if err := Repeat(ended, nil, failing(3, errReset1395)); !ConnectionLost(err) || calls != 1 {
		t.Errorf("ended context: %v after %d calls", err, calls)
	}
}

// The first insert was committed and its answer lost.
func TestInsert_1395(t *testing.T) {
	fastOutage1395(t, time.Second)
	answers := []error{errReset1395, persistence.ErrDuplicateKey}
	if err := Insert(context.Background(), nil, func() error {
		err := answers[0]
		answers = answers[1:]
		return err
	}); err != nil {
		t.Errorf("the row is there, but: %v", err)
	}
	if err := Insert(context.Background(), nil, func() error { return persistence.ErrDuplicateKey }); !errors.Is(err, persistence.ErrDuplicateKey) {
		t.Errorf("another row has the id, but: %v", err)
	}
}
