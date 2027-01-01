//go:build e2e_journeys

package journeys

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/persistence/pgoutage"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/test/e2e/testbed"
)

// The pool of the daemon against a real server that leaves at a bad moment
// (GitHub #1805). Part of journey 5.

// pool is the daemon's own pool, on port.
func pool(t *testing.T, server *testbed.PostgresServer, port string) *postgres.DB {
	t.Helper()
	cfg := server.Pool()
	cfg.Port, _ = strconv.Atoi(port)
	db, err := postgres.Connect(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// How a proxy ends the connection of a lost answer.
const (
	passOn int32 = iota
	closeIt
	resetIt
)

// losesAnswers passes everything on, until how is set: then the next statement
// reaches the server, and when the server has answered, which is after its commit,
// the answer is dropped and the client's connection is closed or reset.
func losesAnswers(t *testing.T, serverPort string, how *atomic.Int32) (port string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go loseAnswers(client.(*net.TCPConn), serverPort, how)
		}
	}()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

func loseAnswers(client *net.TCPConn, serverPort string, how *atomic.Int32) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", "127.0.0.1:"+serverPort)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	var drop atomic.Int32
	go func() {
		defer func() { _ = server.Close() }()
		b := make([]byte, 64<<10)
		for {
			n, err := client.Read(b)
			if err != nil {
				return
			}
			// Q is a statement without values. B brings the values of a prepared one,
			// and the driver sends "execute" with it.
			if b[0] == 'Q' || b[0] == 'B' {
				drop.Store(how.Swap(passOn))
			}
			if _, err = server.Write(b[:n]); err != nil {
				return
			}
		}
	}()
	b := make([]byte, 64<<10)
	for {
		n, err := server.Read(b)
		if err != nil {
			return
		}
		switch drop.Load() {
		case resetIt:
			_ = client.SetLinger(0)
			return
		case closeIt:
			return
		}
		if _, err = client.Write(b[:n]); err != nil {
			return
		}
	}
}

// A write whose answer is lost was done once, and the caller learns that nobody
// knows (GitHub #1805). Before, the driver's ErrBadConn made database/sql send it
// again after an orderly close: two rows, and no error.
func TestServicesTheDatabaseLosesAnAnswer(t *testing.T) {
	t.Parallel()
	server := testbed.Postgres(t)
	var how atomic.Int32
	db := pool(t, server, losesAnswers(t, server.Port(), &how))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := db.ExecContext(ctx, "CREATE TABLE tally (id serial PRIMARY KEY, n int NOT NULL)")
	must(err)
	prepared, err := db.PrepareContext(ctx, "INSERT INTO tally (n) VALUES ($1)")
	must(err)
	defer func() { _ = prepared.Close() }()
	transaction := func(beforeBegin, beforeCommit int32) error {
		how.Store(beforeBegin)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO tally (n) VALUES (1)"); err != nil {
			return errors.Join(err, tx.Rollback())
		}
		how.Store(beforeCommit)
		return tx.Commit()
	}
	for _, c := range []struct {
		name  string
		write func(end int32) error
		fine  bool // the caller sees no error
	}{
		{"exec", func(end int32) error {
			how.Store(end)
			_, err := db.ExecContext(ctx, "INSERT INTO tally (n) VALUES (1)")
			return err
		}, false},
		{"exec with a value", func(end int32) error {
			how.Store(end)
			_, err := db.ExecContext(ctx, "INSERT INTO tally (n) VALUES ($1)", 1)
			return err
		}, false},
		{"query with a value", func(end int32) error {
			how.Store(end)
			var id int
			return db.QueryRowContext(ctx, "INSERT INTO tally (n) VALUES ($1) RETURNING id", 1).Scan(&id)
		}, false},
		{"prepared statement", func(end int32) error {
			_, err := prepared.ExecContext(ctx, 1) // prepares it on this connection, if need be
			must(err)
			_, err = db.ExecContext(ctx, "TRUNCATE tally")
			must(err)
			how.Store(end)
			_, err = prepared.ExecContext(ctx, 1)
			return err
		}, false},
		{"commit", func(end int32) error { return transaction(passOn, end) }, false},
		// A BEGIN wrote nothing: it may be repeated, and after an orderly close it is.
		{"begin", func(end int32) error { return transaction(end, passOn) }, true},
	} {
		for end, ending := range map[int32]string{closeIt: "closed", resetIt: "reset"} {
			name := c.name + ", " + ending
			_, err := db.ExecContext(ctx, "TRUNCATE tally")
			must(err)
			err = c.write(end)
			if how.Load() != passOn {
				t.Fatalf("%s: no answer was lost", name)
			}
			var rows int
			must(db.QueryRowContext(ctx, "SELECT count(*) FROM tally").Scan(&rows))
			t.Logf("%s: %d rows, error %v", name, rows, err)
			if c.name == "begin" && end == resetIt {
				if err == nil || rows != 0 {
					t.Errorf("%s: %d rows, error %v; want none and an error", name, rows, err)
				}
				continue
			}
			if rows != 1 {
				t.Errorf("%s: written %d times", name, rows)
			}
			if (err == nil) != c.fine || (err != nil && !pgoutage.ConnectionLost(err)) {
				t.Errorf("%s: the caller got %v", name, err)
			}
			if !c.fine && end == closeIt && !errors.Is(err, pgoutage.ErrAnswerLost) {
				t.Errorf("%s: %v is not ErrAnswerLost", name, err)
			}
		}
	}
}

// A server that restarted while the pool was idle is not the user's business: the
// next statement takes a new connection, and runs once (GitHub #1805).
func TestServicesTheDatabaseRestartsWhileIdle(t *testing.T) {
	t.Parallel()
	server := testbed.Postgres(t)
	db := pool(t, server, server.Port())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := db.ExecContext(ctx, "CREATE TABLE tally (n int NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	other := pool(t, server, server.Port())
	var ended int
	if err := other.QueryRowContext(ctx, `SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity
		WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()`).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("ended %d idle connections, want 1: %v", ended, err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO tally (n) VALUES (1)"); err != nil {
		t.Errorf("the restart reached the caller: %v", err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM tally").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows, want 1: %v", rows, err)
	}
}

// COPY uses methods that only the driver's own statement has (GitHub #1805: the
// pool wraps the driver's connections).
func TestServicesTheDatabaseTakesACopy(t *testing.T) {
	t.Parallel()
	server := testbed.Postgres(t)
	db := pool(t, server, server.Port())
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE tally (n int NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.PrepareContext(ctx, pq.CopyIn("tally", "n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, values := range [][]any{{1}, {2}, nil} { // none: the end of the data
		if _, err := rows.ExecContext(ctx, values...); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(rows.Close(), tx.Commit()); err != nil {
		t.Fatal(err)
	}
	var sum int
	if err := db.QueryRowContext(ctx, "SELECT sum(n) FROM tally").Scan(&sum); err != nil || sum != 3 {
		t.Errorf("the copied rows add up to %d, want 3: %v", sum, err)
	}
}

// An idle connection over TLS is used again (GitHub #1805). A pool that took TLS
// traffic for the server's goodbye would sign in for each statement, and nothing
// else would show it. The goodbye must still be seen.
//
// This server sends no session tickets: PostgreSQL stopped that in 2024 (16.4).
// From an older one they come before its first answer, so the sign-in reads them.
func TestServicesTheDatabaseKeepsATLSConnection(t *testing.T) {
	t.Parallel()
	server := testbed.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin := pool(t, server, server.Port())
	takeTLS(ctx, t, admin)

	cfg := server.Pool()
	cfg.SSLMode = "require"
	var db *postgres.DB
	testbed.Until(t, "TLS", time.Minute, func() string { // the server reads its configuration in its own time
		var err error
		if db, err = postgres.Connect(ctx, cfg); err != nil {
			return err.Error()
		}
		return ""
	})
	t.Cleanup(func() { _ = db.Close() })
	session := func() (pid int) {
		t.Helper()
		var version string
		if err := db.QueryRowContext(ctx, `SELECT pid, coalesce(version, 'no TLS') FROM pg_stat_ssl
			WHERE pid = pg_backend_pid()`).Scan(&pid, &version); err != nil {
			t.Fatal(err)
		}
		if version != "TLSv1.3" {
			t.Fatalf("the connection uses %s, want TLSv1.3", version)
		}
		return pid
	}
	first := session()
	for i, pause := range []time.Duration{0, 10 * time.Millisecond, 100 * time.Millisecond, time.Second, 3 * time.Second} {
		time.Sleep(pause)
		if pid := session(); pid != first {
			t.Fatalf("statement %d, after a pause of %s, has server process %d, the first had %d: the pool connected again", i+2, pause, pid, first)
		}
	}
	if _, err := admin.ExecContext(ctx, "SELECT pg_terminate_backend($1, 5000)", first); err != nil {
		t.Fatal(err)
	}
	if pid := session(); pid == first {
		t.Errorf("process %d answered after its end", pid)
	}
}

// takeTLS gives the server a certificate of its own, made for this test, and
// turns TLS on. The files go through SQL into the server's data folder.
func takeTLS(ctx context.Context, t *testing.T, admin *postgres.DB) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	about := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	cert, err := x509.CreateCertificate(rand.Reader, about, about, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		keep("server.crt", "CERTIFICATE", cert),
		keep("server.key", "PRIVATE KEY", secret),
		"ALTER SYSTEM SET ssl = on",
		"SELECT pg_reload_conf()",
	} {
		if _, err := admin.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
}

// keep is the statement that writes a PEM file, readable by the server only.
func keep(file, kind string, der []byte) string {
	text := pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
	return fmt.Sprintf("COPY (SELECT '%s') TO PROGRAM 'umask 077; base64 -d > %s'", base64.StdEncoding.EncodeToString(text), file)
}
