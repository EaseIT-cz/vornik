package sqlitetest

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/testutil/testwait"
)

// SQLite fixture flake (storage-abstraction design, "SQLite test fixtures",
// 2026-10-03): brokergrants TestCover_UncomputableKeyIsACountedMiss and
// approverdevice TestPages_OAuthSlotConnects failed under parallel `make test`
// load with `ping ".../g.db" (bound: 5s from ConnectTimeout): context deadline
// exceeded`. The fixture's bound must be the 60 s test bound, and it must be the
// bound that reaches the ping. An already-cancelled context makes the ping fail
// at once, and the error names the bound it was given — deterministic, with no
// reliance on load. Against the old fixtures this reads "bound: 5s".
func TestFixtureOpen_TheTestBoundReachesThePing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	db, err := connect(ctx, filepath.Join(t.TempDir(), "bound.db"))
	if err == nil {
		_ = db.Close()
		t.Fatal("connect on a cancelled context succeeded")
	}
	if want := "bound: 1m0s from ConnectTimeout"; !strings.Contains(err.Error(), want) {
		t.Fatalf("ping error %q does not name the fixture bound %q", err, want)
	}
}

func TestOpen_MigratesAndClosesAtCleanup(t *testing.T) {
	var db *sqlite.DB
	t.Run("open", func(t *testing.T) {
		db = Open(t, filepath.Join(t.TempDir(), "open.db"))
		if err := db.IsReady(context.Background()); err != nil {
			t.Fatalf("Open did not migrate: %v", err)
		}
	})
	if err := db.PingContext(context.Background()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("after the test ended the database is still open (ping err %v)", err)
	}
}

func TestConnect_DoesNotMigrate(t *testing.T) {
	db := Connect(t, ":memory:")
	if err := db.IsReady(context.Background()); err == nil {
		t.Fatal("Connect migrated; migration tests need the empty database")
	}
}

func TestMemory_IsMigratedAndInMemory(t *testing.T) {
	db := Memory(t)
	if err := db.IsReady(context.Background()); err != nil {
		t.Fatalf("Memory did not migrate: %v", err)
	}
	// An in-memory database is one connection: a second would be a different,
	// empty database (sqlite.Config.Path).
	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("in-memory pool = %d, want 1", got)
	}
}

func TestFile_IsAMigratedFileInTheTestsTempDir(t *testing.T) {
	db := File(t, "f.db")
	if err := db.IsReady(context.Background()); err != nil {
		t.Fatalf("File did not migrate: %v", err)
	}
	var file string
	if err := db.QueryRowContext(context.Background(), `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(file) != "f.db" {
		t.Fatalf("database file = %q, want …/f.db", file)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("database file missing: %v", err)
	}
	// File-backed keeps Connect's file default pool of 5, as the hand-rolled
	// fixtures had.
	if got := db.Stats().MaxOpenConnections; got != 5 {
		t.Fatalf("file pool = %d, want 5", got)
	}
}

// recordingTB keeps what a helper logs; everything else goes to the real test.
type recordingTB struct {
	testing.TB
	logs []string
}

func (r *recordingTB) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// A slow open or migrate leaves a breadcrumb naming the step; a fast one logs
// nothing (review 20261003-982d finding 4).
func TestOpen_LogsASlowOpenAndMigrate(t *testing.T) {
	quiet := &recordingTB{TB: t}
	Open(quiet, ":memory:")
	if len(quiet.logs) != 0 {
		t.Fatalf("a fast open logged %q", quiet.logs)
	}

	// An existing file is the path that still connects and migrates in place
	// (":memory:" and a new file copy a migrated image since 2026-10-13/14).
	// It is an already-migrated copy, so the re-migrate is cheap: a migrate
	// from empty of a synchronous(FULL) file took 8.6 s under load and made
	// the quiet half of this test flaky when it used one (2026-10-14).
	existing := File(t, "existing.db")
	var path string
	if err := existing.QueryRowContext(context.Background(), `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	defer func(old time.Duration) { slowOpen = old }(slowOpen)
	slowOpen = 0
	slow := &recordingTB{TB: t}
	Open(slow, path)
	if len(slow.logs) != 2 || !strings.Contains(slow.logs[0], "slow open") || !strings.Contains(slow.logs[1], "slow migrate") {
		t.Fatalf("slow open/migrate logged %q, want one line for each", slow.logs)
	}
}

// audit 2026-10-12: storage.Open in tests took the daemon's 5 s bound because
// its caller passed context.Background() (#126). Context carries the fixture
// bound, and it is that bound — not the 5 s default — that a storage open's
// connect sees (connectContext prefers the caller's deadline).
func TestContext_CarriesTheFixtureBoundAndEndsWithTheTest(t *testing.T) {
	var ctx context.Context
	t.Run("inner", func(t *testing.T) {
		ctx = Context(t)
		d, ok := ctx.Deadline()
		if !ok {
			t.Fatal("no deadline: a storage open would fall back to the daemon's 5 s")
		}
		// #469: at least the fixture bound, and no later than the binary's
		// own outcome budget allows.
		if left := time.Until(d); left < sqlite.FixtureConnectTimeout-5*time.Second || left > max(testwait.ForOutcome(t), sqlite.FixtureConnectTimeout)+time.Second {
			t.Fatalf("deadline %s away, want between %s and the binary's outcome budget", left, sqlite.FixtureConnectTimeout)
		}
		if ctx.Err() != nil {
			t.Fatalf("live context already done: %v", ctx.Err())
		}
	})
	if ctx.Err() == nil {
		t.Fatal("the context outlived its test")
	}
}

type deadline469 struct {
	at time.Time
	ok bool
}

func (d deadline469) Deadline() (time.Time, bool) { return d.at, d.ok }

// GitHub #469 (storage-abstraction design, "storage.Open in tests", amendment
// 2026-11-12): two storage tests failed at the fixed 60 s bound under host
// load (lane W15-AC, 2026-10-17 and 2026-10-21). The bound now follows the
// test binary's deadline and never drops below 60 s.
// Found at: unit (make test lane). Regression test at: unit.
func TestContext469_FollowsTheBinaryDeadline(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		d        any
		min, max time.Duration
	}{
		"ten minutes left: beyond 60 s":   {deadline469{now.Add(10 * time.Minute), true}, 8 * time.Minute, 10 * time.Minute},
		"30 s left: still the 60 s floor": {deadline469{now.Add(30 * time.Second), true}, sqlite.FixtureConnectTimeout, sqlite.FixtureConnectTimeout},
		"no deadline (-timeout 0): 60 s":  {deadline469{}, sqlite.FixtureConnectTimeout, sqlite.FixtureConnectTimeout},
		"no Deadline method: 60 s":        {struct{}{}, sqlite.FixtureConnectTimeout, sqlite.FixtureConnectTimeout},
	} {
		got := contextBound(tc.d)
		if got < tc.min || got > tc.max {
			t.Errorf("%s: bound %s, want between %s and %s", name, got, tc.min, tc.max)
		}
	}
}

// GitHub #1098. Found at executor-e2e: TestHeldRetries492_RejectedAttemptsKeepTheirBudget
// failed under -race on a loaded host with "begin lease tx: database is
// locked (SQLITE_BUSY)" and "failed to mark execution as RUNNING: database is
// locked". Instrumented (2026-12-16, load average 33 on 16 cores), both
// writers had waited the full busy_timeout (5.007 s and 5.026 s): one commit
// held the write lock for longer than that. Under synchronous(FULL) a commit
// fsyncs the WAL while it holds the lock, and on this btrfs volume one fsync
// can stall for seconds (as in the 2026-10-03 slow opens). A fixture needs
// no power-loss durability, so every file fixture (File, Connect, Open of an
// existing file) commits without fsync. The template build opens through the
// same connect (FixtureConfig, template.go), so the template is written
// without fsync too. Memory is not checked: sqlite3_deserialize reopens its
// main schema at the default level (it reads 2 = FULL, measured 2026-12-16),
// but an in-memory database has no file, so its commits never fsync. The test
// pins the setting that removes the fsync from the lock.
//
// The daemon opens with NORMAL since GitHub #1349 (it was FULL). Its guards are
// storage.TestSQLiteOpensWithSynchronousNormal and, with a stalled fsync
// (SlowWALSync), storage.TestSQLiteParallelWriters1349; the last block here
// pins only that Connect defaults to NORMAL without NoSync.
func TestFixtures_CommitWithoutFsync1098(t *testing.T) {
	ctx := context.Background()
	syncLevel := func(t *testing.T, q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) int {
		t.Helper()
		var v int
		if err := q.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// The first Open copies the template; the second takes Open's
	// existing-file branch (Connect, then Migrate in place, a no-op here).
	existing := filepath.Join(t.TempDir(), "existing.db")
	Open(t, existing)
	for _, f := range []struct {
		name string
		db   *sqlite.DB
		pool int // Connect's default pool for a file
	}{
		{"File", File(t, "file.db"), 5},
		{"Connect", Connect(t, filepath.Join(t.TempDir(), "connect.db")), 5},
		{"Open of an existing file", Open(t, existing), 5},
	} {
		// Each pooled connection applies the DSN, so hold every connection
		// the pool allows and read each one.
		if n := f.db.Stats().MaxOpenConnections; n != f.pool {
			t.Fatalf("%s: pool of %d connections, want %d", f.name, n, f.pool)
		}
		conns := make([]*sql.Conn, f.pool)
		for i := range conns {
			c, err := f.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			conns[i] = c
			if v := syncLevel(t, c); v != 0 {
				t.Errorf("%s: connection %d has synchronous=%d, want 0 (OFF): a commit would fsync under the write lock", f.name, i, v)
			}
		}
		for _, c := range conns {
			_ = c.Close()
		}
	}
	// Connect without NoSync opens as the daemon does.
	normal, err := sqlite.Connect(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "normal.db"), ConnectTimeout: sqlite.FixtureConnectTimeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = normal.Close() })
	if v := syncLevel(t, normal); v != 1 {
		t.Fatalf("Config without NoSync: synchronous=%d, want 1 (NORMAL)", v)
	}
}
