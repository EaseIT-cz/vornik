package service

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

// TestPostgresDSNFromConfig_ShapesDSN pins the DSN string the
// listener feeds lib/pq. Drift here would silently break
// cross-replica fanout on the next deploy.
func TestPostgresDSNFromConfig_ShapesDSN(t *testing.T) {
	got := postgresDSNFromConfig("localhost", 5432, "vornik", "secret", "vornik_test", "disable")
	want := "host=localhost port=5432 user=vornik password=secret dbname=vornik_test sslmode=disable"
	if got != want {
		t.Errorf("DSN = %q, want %q", got, want)
	}
}

// TestPostgresDSNFromConfig_DefaultsSSLMode confirms an empty
// sslmode coerces to "disable". The daemon's no-surprise-SSL
// stance.
func TestPostgresDSNFromConfig_DefaultsSSLMode(t *testing.T) {
	got := postgresDSNFromConfig("h", 5432, "u", "p", "d", "")
	if got != "host=h port=5432 user=u password=p dbname=d sslmode=disable" {
		t.Errorf("DSN = %q", got)
	}
}

// A database without a password: the address said "password= dbname=vornik",
// and the driver skips spaces after "=", so it took "dbname=vornik" as the
// password and asked for the database named as the user. The listeners for
// live updates and for configuration changes then heard nothing (#1615). The
// test reads the database the driver asks the server for.
func TestPostgresDSNFromConfig_NoPasswordKeepsTheDatabase_1615(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	startup := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			startup <- err.Error()
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		var size uint32
		if err := binary.Read(conn, binary.BigEndian, &size); err != nil || size < 4 || size > 4096 {
			startup <- "no startup message"
			return
		}
		body := make([]byte, size-4)
		_, _ = io.ReadFull(conn, body)
		startup <- string(body)
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	if conn, err := pq.Open(postgresDSNFromConfig("127.0.0.1", port, "someone", "", "vornik_db", "")); err == nil {
		_ = conn.Close()
	}
	if got := <-startup; !strings.Contains(got, "database\x00vornik_db\x00") {
		t.Errorf("the driver asked for another database: %q", got)
	}
}
