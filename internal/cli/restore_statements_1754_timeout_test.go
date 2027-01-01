package cli

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
)

// GitHub #1806: the checks that restore makes before it changes anything had no
// time limit, so an address that accepts and never answers held
// `vornikctl restore` for ever.
func TestRestoreChecksTimeOutOnASilentDatabase_1806(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	// Accept and hold connections open without reading or writing. They
	// are left open until the test process exits; the listener close
	// stops accepting.
	go func() {
		for {
			if _, err := ln.Accept(); err != nil {
				return
			}
		}
	}()

	old := restoreProbeTimeout
	restoreProbeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { restoreProbeTimeout = old })

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	const password = "do-not-leak-this-password"
	db := &config.DatabaseConfig{
		Driver: "postgres", Host: host, Port: port, Name: "vornik",
		User: "vornik", Password: password, SSLMode: "disable",
	}

	for name, check := range map[string]func(*config.DatabaseConfig) error{
		"schema":    checkTargetSchemaAbsent, // the first one an ordinary restore makes
		"non-empty": checkTargetEmpty,
		"role":      func(db *config.DatabaseConfig) error { _, _, err := restoreRole(db); return err },
	} {
		t.Run(name, func(t *testing.T) {
			answered := make(chan error, 1)
			go func() { answered <- check(db) }()
			select {
			case err := <-answered:
				if err == nil {
					t.Fatal("no error from a silent database")
				}
				for _, want := range []string{net.JoinHostPort(host, portStr), "did not answer", "nothing was changed"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%q not in error: %v", want, err)
					}
				}
				if strings.Contains(err.Error(), password) {
					t.Errorf("the error holds the password: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("still waiting for a silent database")
			}
		})
	}
}
