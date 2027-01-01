package persistence

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func statusRunner(t *testing.T, db *sql.DB) *MigrationRunner {
	t.Helper()
	runner := NewMigrationRunner(db)
	runner.migrations = []Migration{
		{Version: 1, Name: "one", Up: "SELECT 1", Down: "SELECT 1"},
		{Version: 2, Name: "two", Up: "SELECT 2", Down: "SELECT 2"},
	}
	return runner
}

func expectStatusPreamble(mock sqlmock.Sqlmock) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS(SELECT 1 FROM migrations WHERE version = $1)")).
		WithArgs(1).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
}

// GitHub #1638 (found at review): Status must return any QueryContext error
// outright, including sql.ErrNoRows (which the old code admitted and then
// dereferenced as a nil rows).
func TestMigrationRunnerStatus_QueryContextErrorSurfaces_1638(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	expectStatusPreamble(mock)
	boom := errors.New("read failure")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT version, name FROM migrations ORDER BY version")).
		WillReturnError(boom)
	if _, err := statusRunner(t, db).Status(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("Status err = %v, want %v", err, boom)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

// GitHub #1638 (found at review): an sql.ErrNoRows from QueryContext must
// be returned outright, not fall through to a nil *sql.Rows. On the unfixed
// code this panics; the generic-error case above already passed there.
func TestMigrationRunnerStatus_QueryContextErrNoRowsSurfaces_1638(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	expectStatusPreamble(mock)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT version, name FROM migrations ORDER BY version")).
		WillReturnError(sql.ErrNoRows)
	if _, err := statusRunner(t, db).Status(context.Background()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Status err = %v, want sql.ErrNoRows", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}

// GitHub #1638: Status must surface rows.Err() after the applied-versions
// loop instead of showing applied migrations as missing. RowError(0) fails
// the first Next() with a non-nil rows.Err().
func TestMigrationRunnerStatus_RowsErrSurfaces_1638(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	expectStatusPreamble(mock)
	boom := errors.New("mid-iteration read failure")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT version, name FROM migrations ORDER BY version")).
		WillReturnRows(sqlmock.NewRows([]string{"version", "name"}).AddRow(1, "one").RowError(0, boom))
	if _, err := statusRunner(t, db).Status(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("Status err = %v, want the rows.Err() %v", err, boom)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}
