//go:build integration

package integration_test

import (
	"slices"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1492: a daemon that dies while a migration runs leaves nothing of
// that migration; the ones before it stay, and the next start goes on from
// there. The server ends the session here, as it does when the client is gone.
func TestIntegration_InterruptedMigrationIsCompleted_1492(t *testing.T) {
	db := connectDB(t)
	const first, second = 2_000_001_492, 2_000_001_493
	clean := func() {
		_, _ = db.Exec(`DROP TABLE IF EXISTS upgrade_1492`)
		_, _ = db.Exec(`DELETE FROM migrations WHERE version IN ($1, $2)`, first, second)
	}
	clean()
	t.Cleanup(func() { clean(); _ = db.Close() })
	list := func(end string) []persistence.Migration {
		return []persistence.Migration{
			{Version: 1, Name: "initial", Up: "SELECT 1"},
			{Version: first, Name: "one", Up: "CREATE TABLE upgrade_1492 (n INT); INSERT INTO upgrade_1492 VALUES (1)"},
			{Version: second, Name: "two", Up: "UPDATE upgrade_1492 SET n = n + 1; ALTER TABLE upgrade_1492 ADD COLUMN more INT; " + end},
		}
	}
	if err := runMigrations(persistence.NewMigrationRunnerFor(db, list("SELECT pg_terminate_backend(pg_backend_pid())")), time.Minute); err == nil {
		t.Fatal("the session was ended in the middle of a migration, yet the run succeeded")
	}
	var n, columns int
	if err := db.QueryRow(`SELECT (SELECT n FROM upgrade_1492), (SELECT count(*) FROM information_schema.columns WHERE table_name = 'upgrade_1492')`).Scan(&n, &columns); err != nil {
		t.Fatal(err)
	}
	if n != 1 || columns != 1 {
		t.Errorf("the cut-off migration left something: n = %d, %d columns", n, columns)
	}
	if err := runMigrations(persistence.NewMigrationRunnerFor(db, list("SELECT 1")), time.Minute); err != nil {
		t.Fatalf("the next start: %v", err)
	}
	var versions []int
	rows, err := db.Query(`SELECT version FROM migrations WHERE version >= $1 ORDER BY version`, first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	if err := db.QueryRow(`SELECT n FROM upgrade_1492`).Scan(&n); err != nil || n != 2 || !slices.Equal(versions, []int{first, second}) {
		t.Errorf("after the next start: n = %d (%v), versions %v", n, err, versions)
	}
}
