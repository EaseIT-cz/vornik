package sqlite_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1431: Migrate removes the API keys, and parts of them, that older
// versions stored as the name of who acted. The Postgres half is
// TestIntegrationMigration301_RemovesKeysFromRecords.
func TestMigrate1431_RemovesKeysFromRecords(t *testing.T) {
	db := sqlitetest.Memory(t)
	repotest.RunRawKeyActors1431(t, db.DB, func(int) string { return "?" },
		sqlite.NewCompanionOIDCTrustRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB),
		func() error { return db.Migrate(context.Background()) })
}
