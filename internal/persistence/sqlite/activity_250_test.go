package sqlite_test

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

func TestActivity_250_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunActivitySuite(t, repotest.ActivityHarness{DB: db.DB, At: func(t time.Time) any { return persistence.SQLiteTime(t) },
		Activity: sqlite.NewActivityRepository(db.DB), Tasks: sqlite.NewTaskRepository(db.DB), Execs: sqlite.NewExecutionRepository(db.DB),
		Missions: sqlite.NewMissionRepository(db.DB)})
}
