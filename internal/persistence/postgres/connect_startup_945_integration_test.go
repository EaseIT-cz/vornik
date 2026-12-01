//go:build integration

package postgres

// #945 at the level it was found: a real PostgreSQL behind a forwarder that,
// like rootlessport while the container initialises, accepts and resets
// every connection for the first 3 s, then proxies to the database.

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestConnect_WaitsOutAStartingDatabase_945(t *testing.T) {
	real := integrationConfig()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ready := time.Now().Add(3 * time.Second)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if time.Now().Before(ready) {
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = c.Close()
				continue
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				up, err := net.Dial("tcp", net.JoinHostPort(real.Host, strconv.Itoa(real.Port)))
				if err != nil {
					return
				}
				defer func() { _ = up.Close() }()
				go func() { _, _ = io.Copy(up, c) }()
				_, _ = io.Copy(c, up)
			}(c)
		}
	}()

	cfg := real
	cfg.Host = "127.0.0.1"
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	cfg.StartupWait = 30 * time.Second
	db, err := Connect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Connect did not wait out a database that was starting: %v", err)
	}
	_ = db.Close()
}
