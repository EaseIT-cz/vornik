//go:build integration

package postgres

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/repotest"
)

func TestActivity_250_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunActivitySuite(t, repotest.ActivityHarness{DB: db.DB, At: func(t time.Time) any { return t.UTC() }, WebWrites: true,
		Activity: NewActivityRepository(db.DB), Tasks: NewTaskRepository(db.DB), Execs: NewExecutionRepository(db.DB),
		Missions: NewMissionRepository(db.DB)})
}
