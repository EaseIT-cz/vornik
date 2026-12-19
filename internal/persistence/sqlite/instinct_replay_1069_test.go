package sqlite_test

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

func TestInstinctReplayRepository_Contract_1069(t *testing.T) {
	db := newTestDB(t)
	repotest.RunInstinctReplaySuite(t, sqlite.NewInstinctReplayRepository(db.DB), sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB))
}
