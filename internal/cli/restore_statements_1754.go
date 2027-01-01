package cli

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/config"
)

// sqlGap is what may stand between two words of a statement.
const sqlGap = `(?:\s|/\*.*?\*/|--[^\n]*\n)`

var (
	// PROGRAM takes a text in quotes, which prose about a program has not.
	copyProgramRE = regexp.MustCompile(`(?is)\bCOPY\b.*?\b(?:TO|FROM)` + sqlGap + `+PROGRAM` + sqlGap + `*(?:E|U&)?['$]`)
	extensionRE   = regexp.MustCompile(`(?is)\bCREATE` + sqlGap + `+EXTENSION` + sqlGap + `+(?:IF` + sqlGap + `+NOT` + sqlGap + `+EXISTS` + sqlGap + `+)?("[^"]+"|[\w$]+)`)
)

// productExtensions are the ones the migrations create, and PostgreSQL's own.
var productExtensions = []string{"vector", "pg_trgm", "plpgsql"}

// checkDumpStatements refuses a dump with a statement that Vornik's own dump
// never holds and that reaches beyond the database when the role is a
// superuser: COPY to or from a program, and an extension that is neither
// Vornik's nor in the target database already (GitHub #1754). An installation
// may hold an extension its administrator added; there the statement does
// nothing, so a restore over it still works.
//
// Rows between "COPY ... FROM stdin;" and "\." are data and are not looked at.
//
// It finds these statements as they are written. It is no boundary against the
// author of an archive: SQL that builds a statement while it runs passes. Only
// a role without superuser rights is one, see warnSuperuser.
func checkDumpStatements(path string, inTarget []string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open the dump: %w", err)
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 1<<20)
	var statement strings.Builder
	inData, first := false, 1 // first is the line on which statement begins
	for lineNo := 1; ; lineNo++ {
		line, readErr := r.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read the dump: %w", readErr)
		}
		body := strings.TrimRight(line, "\r\n")
		if inData {
			inData = body != `\.`
			first = lineNo + 1
		} else {
			statement.WriteString(line)
			inData = strings.HasPrefix(body, "COPY ") && strings.HasSuffix(body, " FROM stdin;")
			if strings.HasSuffix(body, ";") || readErr != nil {
				if err := checkStatement(statement.String(), first, inTarget); err != nil {
					return err
				}
				statement.Reset()
				first = lineNo + 1
			}
		}
		if readErr != nil {
			return nil
		}
	}
}

func checkStatement(text string, first int, inTarget []string) error {
	line := func(at int) int { return first + strings.Count(text[:at], "\n") }
	if at := copyProgramRE.FindStringIndex(text); at != nil {
		return fmt.Errorf("the archive's dump runs a program on the database server (COPY ... PROGRAM, line %d of db.sql), which a Vornik backup never does. "+
			"Nothing was changed; do not trust this archive before you know where it comes from", line(at[0]))
	}
	for _, m := range extensionRE.FindAllStringSubmatchIndex(text, -1) {
		name := text[m[2]:m[3]]
		if quoted := strings.Trim(name, `"`); quoted != name {
			name = quoted
		} else {
			name = strings.ToLower(name)
		}
		if !slices.Contains(productExtensions, name) && !slices.Contains(inTarget, name) {
			return fmt.Errorf("the archive's dump adds the PostgreSQL extension %q (line %d of db.sql), which Vornik does not use and this database does not have. "+
				"Nothing was changed. If your old database had it on purpose, run CREATE EXTENSION for it in this database as a superuser, then restore again; "+
				"otherwise do not trust this archive", name, line(m[0]))
		}
	}
	return nil
}

// restoreProbeTimeout is how long each check that restore makes before it
// changes anything may wait for the database. A test shortens it (#1806).
var restoreProbeTimeout = 15 * time.Second

// restoreProbe opens the target database for one of those checks. fail words
// its errors: a database that did not answer in time is named by host and port.
func restoreProbe(db *config.DatabaseConfig) (ctx context.Context, conn *sql.DB, fail func(op string, err error) error, done func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), restoreProbeTimeout)
	fail = func(op string, err error) error {
		if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("%s: the database at %s did not answer within %s; nothing was changed",
				op, net.JoinHostPort(db.Host, strconv.Itoa(db.Port)), restoreProbeTimeout)
		}
		return fmt.Errorf("%s: %w", op, err)
	}
	connector, err := pq.NewConnector(restoreDSN(db))
	if err != nil {
		cancel()
		return nil, nil, nil, nil, fmt.Errorf("open the target database: %w", err)
	}
	connector.Dialer(restoreProbeDialer{})
	conn = sql.OpenDB(connector)
	return ctx, conn, fail, func() { _ = conn.Close(); cancel() }, nil
}

// restoreRole reads what decides how much an archive's SQL can do here: whether
// the daemon's role is a superuser, and the extensions the database has.
func restoreRole(db *config.DatabaseConfig) (superuser bool, extensions []string, err error) {
	ctx, conn, fail, done, err := restoreProbe(db)
	if err != nil {
		return false, nil, err
	}
	defer done()
	if err := conn.QueryRowContext(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&superuser); err != nil {
		return false, nil, fail("read the database role", err)
	}
	rows, err := conn.QueryContext(ctx, `SELECT extname FROM pg_extension`)
	if err != nil {
		return false, nil, fail("list the database's extensions", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, nil, fail("list the database's extensions", err)
		}
		extensions = append(extensions, name)
	}
	if err := rows.Err(); err != nil {
		return false, nil, fail("list the database's extensions", err)
	}
	return superuser, extensions, nil
}

// restoreProbeDialer gives the connection the context's deadline: lib/pq does
// not watch the context while it waits for the server's first answer.
type restoreProbeDialer struct{ dialer net.Dialer }

// Dial and DialTimeout are part of pq.Dialer; the connector calls DialContext.
func (d restoreProbeDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d restoreProbeDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d restoreProbeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := d.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(deadline); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, nil
}

// warnSuperuser says what a superuser role means for the archive about to be
// replayed; nothing for any other role.
func warnSuperuser(w io.Writer, superuser bool, role string) {
	if superuser {
		_, _ = fmt.Fprintf(w, "⚠ the database role %q is a PostgreSQL superuser, so the SQL in an archive can run programs on the database server. "+
			"Restore only an archive you made yourself or whose maker you trust.\n", role)
	}
}
