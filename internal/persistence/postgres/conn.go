package postgres

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/persistence/pgoutage"
)

// The pool's connections are the driver's, with two rules of our own
// (permanent-failure design, amendment 2027-01-01, GitHub #1805). On
// driver.ErrBadConn database/sql sends a statement again, and the driver returns
// it also when the server closed the connection after it got the statement, and
// may have committed it.
//
//   - Once a statement was sent, that error becomes pgoutage.ErrAnswerLost, which
//     is not repeated.
//   - Before a connection is used again it is checked for the server's goodbye, so
//     a restart while it was idle stays unseen: nothing was sent yet, and the pool
//     takes another connection.

// connector makes the pool's connections.
type connector struct{ *pq.Connector }

func newConnector(dsn string) (*connector, error) {
	inner, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	inner.Dialer(socketDialer{})
	return &connector{inner}, nil
}

// Connect implements driver.Connector.
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	s := &socket{}
	inner, err := c.Connector.Connect(context.WithValue(ctx, socketKey{}, s))
	if err != nil {
		return nil, err
	}
	full, ok := inner.(pqConn)
	if !ok {
		_ = inner.Close()
		return nil, fmt.Errorf("postgres: the driver's connection %T lacks a method the pool needs", inner)
	}
	if s.Conn == nil { // without it a repeated write would go unseen
		_ = inner.Close()
		return nil, errors.New("postgres: the driver did not dial through the pool's dialer")
	}
	return &conn{pqConn: full, socket: s}, nil
}

// pqConn is what the driver's connection implements. The test
// TestConnKeepsTheDriversInterfaces finds what a new driver adds.
type pqConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// conn is one connection. Prepare, BEGIN and ping pass unchanged: they change no
// data, so they may be repeated.
type conn struct {
	pqConn
	socket *socket
}

// ExecContext implements driver.ExecerContext.
func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.socket.sent.Store(false)
	res, err := c.pqConn.ExecContext(ctx, query, args)
	return res, c.socket.judge(err)
}

// QueryContext implements driver.QueryerContext. A query can write, too.
func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.socket.sent.Store(false)
	rows, err := c.pqConn.QueryContext(ctx, query, args)
	return rows, c.socket.judge(err)
}

// PrepareContext implements driver.ConnPrepareContext.
func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	inner, err := c.pqConn.PrepareContext(ctx, query)
	if full, ok := inner.(pqStmt); ok && err == nil {
		return &stmt{pqStmt: full, socket: c.socket}, nil
	}
	return inner, err // COPY: no context methods, and the driver takes it only in a transaction, where nothing is repeated
}

// BeginTx implements driver.ConnBeginTx.
func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	inner, err := c.pqConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &tx{Tx: inner, socket: c.socket}, nil
}

// ResetSession implements driver.SessionResetter: the pool asks before it uses
// a connection again.
func (c *conn) ResetSession(ctx context.Context) error {
	if c.socket.ended() {
		return driver.ErrBadConn
	}
	return c.pqConn.ResetSession(ctx)
}

// pqStmt is what the driver's prepared statement implements.
type pqStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type stmt struct {
	pqStmt
	socket *socket
}

// ExecContext implements driver.StmtExecContext.
func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.socket.sent.Store(false)
	res, err := s.pqStmt.ExecContext(ctx, args)
	return res, s.socket.judge(err)
}

// QueryContext implements driver.StmtQueryContext.
func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.socket.sent.Store(false)
	rows, err := s.pqStmt.QueryContext(ctx, args)
	return rows, s.socket.judge(err)
}

// tx gives a COMMIT without an answer the same error. database/sql never
// repeats one.
type tx struct {
	driver.Tx
	socket *socket
}

// Commit implements driver.Tx.
func (t *tx) Commit() error {
	t.socket.sent.Store(false)
	return t.socket.judge(t.Tx.Commit())
}

// socket is a connection's network side. It sees what the driver really sent.
type socket struct {
	net.Conn
	sent atomic.Bool // something was written since it was last set to false
}

func (s *socket) Write(b []byte) (int, error) {
	n, err := s.Conn.Write(b)
	if n > 0 {
		s.sent.Store(true)
	}
	return n, err
}

// judge turns "use another connection" into "the answer is lost" when the
// statement had been sent.
func (s *socket) judge(err error) error {
	if errors.Is(err, driver.ErrBadConn) && s.sent.Load() {
		return pgoutage.ErrAnswerLost
	}
	return err
}

// ended reports whether an idle connection has something to read: the server's
// goodbye, or its end. PostgreSQL may also tell an idle session of a changed
// setting; then the pool makes a new connection for nothing.
func (s *socket) ended() bool {
	sys, ok := s.Conn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sys.SyscallConn()
	return err == nil && readable(raw)
}

// socketDialer puts the pool's connections into the socket that the context
// carries. The driver's own request to cancel a statement carries none.
type socketDialer struct{}

type socketKey struct{}

func (socketDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	s, ok := ctx.Value(socketKey{}).(*socket)
	if err != nil || !ok {
		return c, err
	}
	s.Conn = c
	return s, nil
}

// Dial and DialTimeout complete pq.Dialer. The driver prefers DialContext;
// connector.Connect fails if that changes.
func (d socketDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d socketDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}
