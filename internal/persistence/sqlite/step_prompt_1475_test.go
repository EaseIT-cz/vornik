package sqlite_test

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

func sqliteSeedTime(at time.Time) any { return persistence.SQLiteTime(at) }

func TestStepPromptGrace_1475(t *testing.T) {
	db := newTestDB(t).DB
	repotest.RunStepPromptGrace1475Suite(t, db, sqliteSeedTime, sqlite.NewStepPromptRepository(db), sqlite.NewExecutionStepOutcomeRepository(db))
}

func TestProjectTexts_1475(t *testing.T) {
	db := newTestDB(t).DB
	repotest.RunProjectTexts1475Suite(t, db, sqliteSeedTime, sqlite.NewProjectDataCleanupRepository(db), false)
}

func TestChatPromptGrace_1475(t *testing.T) {
	db := newTestDB(t).DB
	repotest.RunChatPromptGrace1475Suite(t, db, sqliteSeedTime, sqlite.NewChatAuditRepository(db))
}
