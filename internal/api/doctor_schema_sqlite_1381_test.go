package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1381: the doctor of a healthy SQLite installation said "26 missing
// tables/indexes (run migrations)", because it asked Postgres' catalogs.
// Found by the upgrade journey (test/e2e/journeys TestUpgrade), which fails on
// any error of the doctor that its own stand-ins do not cause.
func TestCheckDatabaseSchema_SQLite_1381(t *testing.T) {
	db := sqlitetest.Memory(t)
	h := &DoctorHandlers{db: db.DB}
	cfg := &config.Config{}
	cfg.Database.Driver = "sqlite"
	h.SetServerConfig(cfg)
	got := h.checkDatabaseSchema(t.Context())
	require.Equal(t, "OK", got.Status, "%s: %v", got.Message, got.Items)

	_, err := db.Exec(`DROP TABLE webhook_events`)
	require.NoError(t, err)
	got = h.checkDatabaseSchema(t.Context())
	require.Equal(t, []string{"table: webhook_events"}, got.Items)
}
