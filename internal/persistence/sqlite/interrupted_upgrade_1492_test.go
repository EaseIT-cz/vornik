package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var errKilled = errors.New("the process was killed here")

// killer opens connections whose process "dies" at the n-th write: that write
// and everything after it fail, and what was not committed is lost.
type killer struct {
	driver driver.Driver
	dsn    string
	left   int
}

func (k *killer) Connect(context.Context) (driver.Conn, error) {
	c, err := k.driver.Open(k.dsn)
	return &killedConn{Conn: c, k: k}, err
}
func (k *killer) Driver() driver.Driver { return k.driver }

func (k *killer) write() error {
	k.left--
	if k.left < 0 {
		return errKilled
	}
	return nil
}

type killedConn struct {
	driver.Conn
	k *killer
}

func (c *killedConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.k.write(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c *killedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.k.left < 0 {
		return nil, errKilled
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c *killedConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
	return killedTx{tx, c.k}, err
}

type killedTx struct {
	driver.Tx
	k *killer
}

func (t killedTx) Commit() error {
	if err := t.k.write(); err != nil {
		_ = t.Rollback()
		return err
	}
	return t.Tx.Commit()
}

// olderDatabase writes a file with rows whose tasks table and three others are
// as an older version left them.
func olderDatabase(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	db, err := Connect(ctx, FixtureConfig(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO tasks (id, project_id, status, creation_source, created_at, updated_at) VALUES ('t1','p','COMPLETED','USER','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`)
	exec(`INSERT INTO a2a_push_configs (task_id, url, created_at) VALUES ('t1','https://example.com','2026-12-01T00:00:00Z')`)
	exec(`INSERT INTO missions (id, project_id, charter, status, daily_token_limit, report_mode, created_at, updated_at) VALUES ('m1','p','{}','ACTIVE',1000,'daily','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`)
	exec(`INSERT INTO admin_audit (id, ts, principal, source, action) VALUES ('a1','2026-12-01T00:00:00Z','api_key:an-example-key','api','a')`)
	// The tables with a backfill. More columns only cost time. report_mode stays: its row holds what the backfill changes.
	for _, c := range sqliteAdditiveColumns {
		if c.table != "a2a_push_configs" && c.table != "broker_actions" && c.table != "missions" || c.column == "report_mode" {
			continue
		}
		exec(`ALTER TABLE ` + c.table + ` DROP COLUMN ` + c.column)
	}
	for key := range sqliteAdditiveBackfills {
		table, column, _ := strings.Cut(key, ".")
		if has, err := db.columnExists(ctx, table, column); err != nil || has {
			t.Fatalf("%s is still there (%v): its backfill would not be tested", key, err)
		}
	}
	// The tasks table of 2026.12.7: its CHECK does not know PREVIEW.
	cols, err := db.tableColumns(ctx, "tasks")
	if err != nil {
		t.Fatal(err)
	}
	list := strings.Join(cols, ", ")
	exec(strings.Replace(strings.Replace(tasksTableSQL, "TABLE IF NOT EXISTS tasks (", "TABLE tasks_old (", 1), "'PREVIEW'", "'OLD'", 1))
	exec(`INSERT INTO tasks_old (` + list + `) SELECT ` + list + ` FROM tasks`)
	exec(`DROP TABLE tasks`)
	exec(`ALTER TABLE tasks_old RENAME TO tasks`)
	exec(`DELETE FROM vornik_data_migrations WHERE name <> '` + timestampDataMigration + `'`) // that one has its own test
}

// contents is every table, column and index, and every row.
func contents(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var out, tables []string
	rows, err := db.Query(`SELECT type, name FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			t.Fatal(err)
		}
		out = append(out, kind+" "+name)
		if kind == "table" && name != "vornik_data_migrations" { // holds the time of the run
			tables = append(tables, name)
		}
	}
	_ = rows.Close()
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM ` + quoteIdent(table))
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		out = append(out, table+": "+strings.Join(cols, ","))
		for rows.Next() {
			values, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(table, values))
		}
		_ = rows.Close()
	}
	return out
}

// GitHub #1492: an upgrade that is killed at any write is completed by the
// next start, with the same result as one that was not killed. Before, a kill
// between a new column and its backfill skipped the backfill for good: every
// finished task's notice went out again, and missions kept a report mode that
// the upgrade switches off.
func TestInterruptedUpgradeIsCompleted_1492(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old := filepath.Join(dir, "old.db")
	olderDatabase(t, old)

	upgrade := func(killAt int) (killed bool, after []string) {
		path := filepath.Join(dir, fmt.Sprintf("%d.db", killAt))
		copyFile(t, old, path)
		plain, err := Connect(ctx, FixtureConfig(path))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = plain.Close() }()
		k := &killer{driver: plain.Driver(), left: killAt,
			dsn: path + "?_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)&_txlock=immediate"}
		dying := &DB{DB: sql.OpenDB(k)}
		err = dying.Migrate(ctx)
		_ = dying.Close()
		if err != nil {
			if !errors.Is(err, errKilled) {
				t.Fatalf("killed at write %d: %v", killAt, err)
			}
			if err := plain.Migrate(ctx); err != nil {
				t.Fatalf("killed at write %d, the next start fails: %v", killAt, err)
			}
		}
		after = contents(t, plain.DB)
		_ = os.Remove(path)
		return err != nil, after
	}

	_, want := upgrade(1 << 30)
	n := 0
	for ; ; n++ {
		killed, got := upgrade(n)
		if !slices.Equal(got, want) {
			for i := range got {
				if i >= len(want) || got[i] != want[i] {
					t.Errorf("killed at write %d and started again: %s\nwithout the kill: %s", n, got[i], want[min(i, len(want)-1)])
					break
				}
			}
		}
		if !killed {
			break
		}
	}
	if n < 20 {
		t.Fatalf("only %d writes: the upgrade did not run", n)
	}
	t.Logf("killed at each of %d writes", n)
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
