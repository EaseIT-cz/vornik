package ui

import (
	"errors"

	"vornik.io/vornik/internal/persistence/sqlite"
)

// postgresOnlyUnsupported reports whether err is a typed sentinel from a
// Postgres-only SQLite stub (GitHub #1783). Such a feature does not exist
// on this deployment; the page degrades by leaving the part out, and that
// is not a fault to warn about. The decision is by typed error, never by
// matching message text. Any other error is logged as before.
func postgresOnlyUnsupported(err error) bool {
	return errors.Is(err, sqlite.ErrSQLiteRemindersUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteWebWritesUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteHealingTriggersUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteHealingCandidatesUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteHealingTrialsUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteHealingOverridesUnsupported) ||
		errors.Is(err, sqlite.ErrSQLiteNotSupported) ||
		errors.Is(err, sqlite.ErrProjectSpawnSQLiteNotSupported)
}
