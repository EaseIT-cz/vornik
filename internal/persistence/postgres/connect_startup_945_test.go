package postgres

// #945: on a first install the daemon starts while PostgreSQL in its rootless
// podman container is still initialising. The port forwarder accepts the TCP
// connection and resets it, the single ping fails, and the quickstart reports
// "installation failed" on an install that comes up 15 s later (measured on a
// clean Fedora 45 VM, 2026-11-27). Connect now retries a starting server's
// errors for Config.StartupWait.
// Design: quickstart-host-daemon-install-design.md, Change (2026-11-27): #945.

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"
)

// resettingListener accepts connections and resets each one at once (SO_LINGER
// 0), as rootlessport does while the container's server is not listening.
func resettingListener(t *testing.T) (port int, accepted *atomic.Int32, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted = &atomic.Int32{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetLinger(0)
			}
			_ = c.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, accepted, func() { _ = ln.Close() }
}

func fakeConfig(port int) Config {
	c := DefaultConfig()
	c.Host = "127.0.0.1"
	c.Port = port
	c.Password = "x"
	c.ConnectTimeout = 2 * time.Second
	return c
}

func TestConnect_RetriesAResettingServerUntilStartupWait_945(t *testing.T) {
	port, accepted, stop := resettingListener(t)
	defer stop()
	cfg := fakeConfig(port)
	cfg.StartupWait = 3 * time.Second

	start := time.Now()
	_, err := Connect(context.Background(), cfg)
	took := time.Since(start)
	if err == nil {
		t.Fatal("Connect succeeded against a server that only resets")
	}
	if took < 3*time.Second || took > 9*time.Second {
		t.Errorf("Connect returned after %v, want about StartupWait (3s) plus at most one try", took)
	}
	if n := accepted.Load(); n < 2 {
		t.Errorf("the server saw %d connection(s); Connect did not retry", n)
	}
}

func TestConnect_ZeroStartupWaitTriesOnce_945(t *testing.T) {
	port, accepted, stop := resettingListener(t)
	defer stop()
	cfg := fakeConfig(port) // StartupWait zero: today's behaviour

	start := time.Now()
	if _, err := Connect(context.Background(), cfg); err == nil {
		t.Fatal("Connect succeeded against a server that only resets")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("a zero StartupWait waited %v", took)
	}
	time.Sleep(200 * time.Millisecond) // let a late accept land
	if n := accepted.Load(); n > 2 {
		// lib/pq may dial twice in one try (sslmode negotiation); more is a retry.
		t.Errorf("a zero StartupWait made %d connections", n)
	}
}

func TestConnect_ACancelledContextEndsTheWait_945(t *testing.T) {
	port, _, stop := resettingListener(t)
	defer stop()
	cfg := fakeConfig(port)
	cfg.StartupWait = 60 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(1500*time.Millisecond, cancel)
	start := time.Now()
	_, err := Connect(ctx, cfg)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("Connect returned %v after the context ended at 1.5s", took)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Connect = %v, want an error wrapping context.Canceled", err)
	}
}

func TestIsStartingServerError_945(t *testing.T) {
	opErr := func(errno syscall.Errno) error {
		return &net.OpError{Op: "read", Net: "tcp", Err: &net.OpError{Op: "read", Err: errno}}
	}
	transient := []error{
		opErr(syscall.ECONNREFUSED),
		opErr(syscall.ECONNRESET),
		opErr(syscall.EPIPE),
		io.EOF,
		io.ErrUnexpectedEOF,
		fmt.Errorf("ping: %w", context.DeadlineExceeded),
		driver.ErrBadConn,
		&pq.Error{Code: "57P03", Message: "the database system is starting up"},
		&pq.Error{Code: "57P01", Message: "terminating connection due to administrator command"},
		fmt.Errorf("wrapped: %w", &pq.Error{Code: "57P03"}),
	}
	for _, err := range transient {
		if !isStartingServerError(err) {
			t.Errorf("isStartingServerError(%v) = false, want true", err)
		}
	}
	final := []error{
		&pq.Error{Code: "28P01", Message: "password authentication failed"},
		&pq.Error{Code: "3D000", Message: "database does not exist"},
		&pq.Error{Code: "53300", Message: "too many connections"},
		&net.DNSError{Err: "no such host", Name: "db.invalid", IsNotFound: true},
		errors.New("pq: SSL is not enabled on the server"),
		context.Canceled,
	}
	for _, err := range final {
		if isStartingServerError(err) {
			t.Errorf("isStartingServerError(%v) = true, want false", err)
		}
	}
}
