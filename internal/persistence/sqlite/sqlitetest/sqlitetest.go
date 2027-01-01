// Package sqlitetest is the one way a test opens a SQLite database: with the
// fixture connect bound (sqlite.FixtureConnectTimeout, 60 s) rather than the
// daemon's 5 s, migrated unless asked otherwise, and closed when the test
// ends. Hand-rolled opens with a 5 s bound timed out under parallel `make
// test` load (storage-abstraction design, "SQLite test fixtures", 2026-10-03);
// internal/architecture's SQLite fixture law keeps tests from going back.
package sqlitetest

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/testutil/testwait"
)

// Open opens path (a file path, or ":memory:") with the fixture bound,
// migrates it, and closes it when the test ends. A file path that does not
// exist yet is created as a copy of the process's migrated template (see
// template.go) instead of being migrated from empty; ":memory:" is a copy of
// the process's migrated in-memory image (2026-10-14, #367); an existing file
// is migrated in place, as before.
func Open(t testing.TB, path string) *sqlite.DB {
	t.Helper()
	if path == ":memory:" {
		return fromMemoryTemplate(t, memoryMigrated)
	}
	if usesTemplate(path) {
		return fromTemplate(t, migrated, path)
	}
	db := Connect(t, path)
	start := time.Now()
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("sqlitetest: migrate %q: %v", path, err)
	}
	logIfSlow(t, "migrate", path, time.Since(start))
	return db
}

// Connect is Open without the migration, for tests that need the database as
// it was before the schema (migration and upgrade tests, raw probes).
func Connect(t testing.TB, path string) *sqlite.DB {
	t.Helper()
	start := time.Now()
	db, err := connect(context.Background(), path)
	if err != nil {
		t.Fatalf("sqlitetest: %v (after %s)", err, time.Since(start).Round(time.Millisecond))
	}
	t.Cleanup(func() { closeAndWait(db) })
	logIfSlow(t, "open", path, time.Since(start))
	return db
}

// closeAndWait closes db and waits for what still uses it. Close does not wait
// for a connection in use, such as that of a request's late "last used" write,
// which then puts files into a folder the test is about to remove (2026-12-24,
// TestBareOrigin_ServesTheCompanionEndpointToOAuthClients_1181).
func closeAndWait(db *sqlite.DB) {
	_ = db.Close()
	for end := time.Now().Add(10 * time.Second); db.Stats().OpenConnections > 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
}

// Memory is a migrated in-memory database (one connection): a copy of the
// process's migrated in-memory image, checked to be at the latest schema
// (2026-10-14, #367; a migrate per test under -race was most of
// internal/service's and internal/persistence/sqlite's time).
func Memory(t testing.TB) *sqlite.DB {
	t.Helper()
	return Open(t, ":memory:")
}

// File is a migrated database file named name in the test's temp directory: a
// copy of the process's migrated template, checked to be at the latest schema
// (2026-10-13; a fresh migrate per test made approverdevice take 842 s).
func File(t testing.TB, name string) *sqlite.DB {
	t.Helper()
	return Open(t, filepath.Join(t.TempDir(), name))
}

// Context is the context a test passes to storage.Open / storage.OpenReadOnly.
// Those build their sqlite.Config with no ConnectTimeout on purpose (the
// caller's deadline owns the budget), so on context.Background() a test got
// the daemon's 5 s default and timed out under parallel load (#126,
// 2026-10-04/07). Its deadline is sqlite.FixtureConnectTimeout from now, and it
// is cancelled when the test ends. It also bounds whatever else the test does
// on it. Storage-abstraction design, "storage.Open in tests" (2026-10-12).
// Since #469 (amendment 2026-11-12) the deadline is contextBound(t): the test
// binary's outcome budget, never less than the fixture bound.
func Context(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), contextBound(t))
	t.Cleanup(cancel)
	return ctx
}

// contextBound is how long Context's deadline lies ahead: testwait.ForOutcome
// for a test with a deadline, at least sqlite.FixtureConnectTimeout; the
// fixture bound alone when t has no deadline (-timeout 0) or no Deadline
// method (a testing.B, a testing.TB fake). A fixed 60 s failed two storage
// tests under host load (GitHub #469).
func contextBound(t any) time.Duration {
	d, ok := t.(testwait.Deadliner)
	if !ok {
		return sqlite.FixtureConnectTimeout
	}
	if _, has := d.Deadline(); !has {
		return sqlite.FixtureConnectTimeout
	}
	return max(testwait.ForOutcome(d), sqlite.FixtureConnectTimeout)
}

// connect is the single open every helper goes through; ctx is a parameter
// only so a test can prove which bound reaches the ping.
func connect(ctx context.Context, path string) (*sqlite.DB, error) {
	return sqlite.Connect(ctx, sqlite.FixtureConfig(path))
}

// slowOpen: an open or migrate slower than it would have failed the old fixtures,
// and the daemon until 2026-12-26 (GitHub #1441), so it leaves a breadcrumb in the test
// log. The 2026-10-03 failures had no per-open timing; the next slow-open
// class will (review 20261003-982d finding 4). A variable only so the test
// can lower it.
var slowOpen = 5 * time.Second

func logIfSlow(t testing.TB, step, path string, took time.Duration) {
	t.Helper()
	if took >= slowOpen {
		t.Logf("sqlitetest: slow %s of %q: %s (slow is %s and more)", step, path, took.Round(time.Millisecond), slowOpen)
	}
}
