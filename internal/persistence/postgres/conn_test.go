package postgres

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/pgoutage"
)

// server speaks as much of PostgreSQL's protocol as the driver needs to sign in and
// send statements. The real one is asked in test/e2e/journeys
// (TestServicesTheDatabaseLosesAnAnswer).
type server struct {
	cfg      Config
	accepted atomic.Int32 // connections in all

	mu    sync.Mutex
	conns map[net.Conn]bool
}

// fakeServer starts one. answer gets each message after the sign-in, in order, and
// returns the reply; with false the connection is closed after it, in the orderly way.
func fakeServer(t *testing.T, answer func(kind byte, body string) (string, bool)) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{cfg: DefaultConfig(), conns: map[net.Conn]bool{}}
	s.cfg.Host = "127.0.0.1"
	s.cfg.Port = l.Addr().(*net.TCPAddr).Port
	t.Cleanup(func() { _ = l.Close(); s.leave("") })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			s.mu.Lock()
			s.conns[c] = true
			s.mu.Unlock()
			go s.serve(c, answer)
		}
	}()
	return s
}

func (s *server) serve(c net.Conn, answer func(kind byte, body string) (string, bool)) {
	defer func() {
		_ = c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	if _, err := readMessage(c); err != nil { // the startup packet has no kind
		return
	}
	if _, err := io.WriteString(c, message('R', "\x00\x00\x00\x00")+ready); err != nil {
		return
	}
	for {
		kind := make([]byte, 1)
		if _, err := io.ReadFull(c, kind); err != nil {
			return
		}
		body, err := readMessage(c)
		if err != nil {
			return
		}
		reply, ok := answer(kind[0], body)
		if _, err := io.WriteString(c, reply); err != nil || !ok {
			return
		}
	}
}

// leave says goodbye on every connection and closes it. It returns how many.
func (s *server) leave(goodbye string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_, _ = io.WriteString(c, goodbye)
		_ = c.Close()
	}
	return len(s.conns)
}

func readMessage(r io.Reader) (string, error) {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return "", err
	}
	body := make([]byte, size-4)
	_, err := io.ReadFull(r, body)
	return string(body), err
}

func message(kind byte, body string) string {
	return string(kind) + string(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))) + body
}

func refusal(severity, code, text string) string {
	return message('E', "S"+severity+"\x00C"+code+"\x00M"+text+"\x00\x00")
}

var (
	ready = message('Z', "I")
	done  = message('C', "INSERT 0 1\x00") + ready
)

// plain answers what every test needs: pings, and the parts of a prepared
// statement. ok is false for a statement that runs.
func plain(kind byte, body string) (reply string, ok bool) {
	switch {
	case kind == 'Q' && strings.HasPrefix(body, ";"):
		return message('I', "") + ready, true
	case kind == 'P':
		return message('1', ""), true
	case kind == 'D':
		return message('t', "\x00\x00") + message('n', ""), true
	case kind == 'S':
		return ready, true
	}
	return "", false
}

func connectTo(t *testing.T, cfg Config) *DB {
	t.Helper()
	db, err := Connect(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// GitHub #1805: the server got the statement and closed the connection. Before,
// database/sql sent it again, here three times in all.
func TestASentStatementIsNotRepeated(t *testing.T) {
	for name, last := range map[string]string{
		"closed":           "",
		"closed by a stop": refusal("FATAL", "57P01", "terminating connection due to administrator command"),
	} {
		t.Run(name, func(t *testing.T) {
			var ran atomic.Int32
			server := fakeServer(t, func(kind byte, body string) (string, bool) {
				if reply, ok := plain(kind, body); ok {
					return reply, true
				}
				ran.Add(1)
				return last, false
			})
			db := connectTo(t, server.cfg)
			_, err := db.ExecContext(context.Background(), "INSERT INTO tally (n) VALUES (1)")
			if n := ran.Load(); n != 1 {
				t.Errorf("the server got the statement %d times", n)
			}
			if !errors.Is(err, pgoutage.ErrAnswerLost) || errors.Is(err, driver.ErrBadConn) {
				t.Errorf("the caller got %v", err)
			}
			if !pgoutage.ConnectionLost(err) {
				t.Error("pgoutage does not take it for a lost connection")
			}
		})
	}
}

// A server that restarted while the pool was idle is not the caller's business:
// nothing was sent on the dead connections. It was so before #1805 as well, by the
// repeat that #1805 takes away; without the check in ResetSession this fails.
func TestADeadIdleConnectionIsReplacedUnseen(t *testing.T) {
	for name, goodbye := range map[string]string{
		"closed":           "",
		"closed by a stop": refusal("FATAL", "57P01", "terminating connection due to administrator command"),
	} {
		t.Run(name, func(t *testing.T) {
			var ran atomic.Int32
			server := fakeServer(t, func(kind byte, body string) (string, bool) {
				if reply, ok := plain(kind, body); ok {
					return reply, true
				}
				ran.Add(1)
				return done, true
			})
			db := connectTo(t, server.cfg)
			if n := server.leave(goodbye); n != 1 {
				t.Fatalf("%d connections were idle, want 1", n)
			}
			time.Sleep(100 * time.Millisecond) // loopback delivers at once; the margin is for a loaded host
			if _, err := db.ExecContext(context.Background(), "INSERT INTO tally (n) VALUES (1)"); err != nil {
				t.Errorf("the restart reached the caller: %v", err)
			}
			if n := ran.Load(); n != 1 {
				t.Errorf("the statement ran %d times", n)
			}
		})
	}
}

// An insert whose first answer was lost finds its own row: not a failure
// (GitHub #1805). Before, database/sql repeated it unseen, and the
// duplicate reached the caller.
func TestInsertAfterALostAnswerFindsItsOwnRow(t *testing.T) {
	var ran atomic.Int32
	server := fakeServer(t, func(kind byte, body string) (string, bool) {
		if reply, ok := plain(kind, body); ok {
			return reply, true
		}
		if ran.Add(1) == 1 {
			return "", false
		}
		return refusal("ERROR", "23505", "duplicate key value") + ready, true
	})
	db := connectTo(t, server.cfg)
	err := pgoutage.Insert(context.Background(), nil, func() error {
		_, err := db.ExecContext(context.Background(), "INSERT INTO tally (id) VALUES ('a')")
		return mapDBError(err)
	})
	if err != nil || ran.Load() != 2 {
		t.Errorf("after %d tries: %v", ran.Load(), err)
	}
}

// What database/sql does with a connection depends on the interfaces it finds. One
// that the driver has and the wrapper lacks would be lost without a word.
func TestConnKeepsTheDriversInterfaces(t *testing.T) {
	server := fakeServer(t, plain)
	c, err := newConnector(server.cfg.DSN())
	if err != nil {
		t.Fatal(err)
	}
	opened, err := c.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	// Not listed: driver.Execer and driver.Queryer, the deprecated forms. database/sql
	// does not use them where the forms with a context exist.
	ofConn := []reflect.Type{
		reflect.TypeFor[driver.ExecerContext](), reflect.TypeFor[driver.QueryerContext](),
		reflect.TypeFor[driver.ConnPrepareContext](), reflect.TypeFor[driver.ConnBeginTx](),
		reflect.TypeFor[driver.Pinger](), reflect.TypeFor[driver.SessionResetter](),
		reflect.TypeFor[driver.Validator](), reflect.TypeFor[driver.NamedValueChecker](),
	}
	ofStmt := []reflect.Type{
		reflect.TypeFor[driver.StmtExecContext](), reflect.TypeFor[driver.StmtQueryContext](),
		reflect.TypeFor[driver.NamedValueChecker](), reflect.TypeFor[driver.ColumnConverter](), //nolint:staticcheck // deprecated, and still asked for
	}
	kept := func(what string, ours, drivers any, interfaces []reflect.Type) {
		t.Helper()
		has := 0
		for _, i := range interfaces {
			if reflect.TypeOf(drivers).Implements(i) {
				has++
				if !reflect.TypeOf(ours).Implements(i) {
					t.Errorf("%s: %T has %s, %T has not", what, drivers, i, ours)
				}
			}
		}
		t.Logf("%s: the driver has %d of %d", what, has, len(interfaces))
	}
	kept("connection", opened, opened.(*conn).pqConn, ofConn)

	prepared, err := opened.(*conn).PrepareContext(context.Background(), "INSERT INTO tally (n) VALUES (1)")
	if err != nil {
		t.Fatal(err)
	}
	kept("statement", prepared, prepared.(*stmt).pqStmt, ofStmt)
}

// The check of an idle connection must not take a healthy one for a dead one: the
// pool would sign in anew for each statement, and nothing else would show it.
func TestAHealthyConnectionIsUsedAgain(t *testing.T) {
	server := fakeServer(t, func(kind byte, body string) (string, bool) {
		if reply, ok := plain(kind, body); ok {
			return reply, true
		}
		return done, true
	})
	db := connectTo(t, server.cfg)
	for range 10 {
		if _, err := db.ExecContext(context.Background(), "INSERT INTO tally (n) VALUES (1)"); err != nil {
			t.Fatal(err)
		}
	}
	if n := server.accepted.Load(); n != 1 {
		t.Errorf("11 statements took %d connections, want 1", n)
	}
}
