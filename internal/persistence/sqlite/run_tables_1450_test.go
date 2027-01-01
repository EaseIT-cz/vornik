package sqlite_test

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

func TestRunTables_1450(t *testing.T) {
	repotest.RunRunTables1450Suite(t, newTestDB(t).DB, func(at time.Time) any { return persistence.SQLiteTime(at) }, false)
}

func TestRunKeyedTablesDecided_1450(t *testing.T) {
	repotest.CheckRunKeyedTables(t, newTestDB(t).DB, false)
}
