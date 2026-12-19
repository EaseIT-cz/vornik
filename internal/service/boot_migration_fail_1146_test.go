package service

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1146 (found 2026-12-16 at integration, while fixing #1115's gate;
// observed at the daemon's boot): on Postgres a failed migration was logged
// at warn and the daemon served on the old schema, including the runner's
// refusal of a database newer than the binary (#581 D1). Boot now returns
// the error, as SQLite's eager migrate already did. Design:
// 07-state-and-persistence.md, amendment 2026-12-17.
func TestInitDatabase_FailedMigrationStopsBoot_1146(t *testing.T) {
	for name, migrateErr := range map[string]error{
		"a migration that fails":           errors.New("pq: relation \"companion_events\" does not exist"),
		"a database newer than the binary": persistence.ErrSchemaNewerThanBinary,
	} {
		t.Run(name, func(t *testing.T) {
			db := sqlitetest.Memory(t)
			c := &Container{
				Config: &config.Config{Database: config.DatabaseConfig{Driver: "postgres"}},
				Logger: zerolog.Nop(),
				databaseOpener: func(context.Context, config.DatabaseConfig) (*storage.Backend, error) {
					be := storage.NewSQLiteBackend(db)
					be.MigratedAtOpen = false // as a Postgres backend: boot runs the migration
					be.Migrate = func(context.Context) error { return migrateErr }
					return be, nil
				},
			}
			err := c.initDatabase()
			if err == nil {
				t.Fatal("a failed migration must stop boot, not be logged and served past")
			}
			if !errors.Is(err, migrateErr) {
				t.Fatalf("boot must return the migration's own error so the journal names it: %v", err)
			}
			if c.repos != nil || c.backend != nil {
				t.Fatal("no repositories may be built on a schema the migration did not reach")
			}
		})
	}
}

// The whole construction the daemon's Run uses: NewContainer returns the
// migration error and no container, so Run returns it before any listener
// starts and main exits non-zero (service.ExitCode), which the unit restarts.
func TestNewContainer_FailedMigrationReturnsNoContainer_1146(t *testing.T) {
	cfgPath := isolatedConfigPath(t)
	cfg := newComposerWiringTestConfig(t)
	db := sqlitetest.Memory(t)
	c, err := newUnitTestContainer(t, cfg, cfgPath, WithDatabaseOpener(func(context.Context, config.DatabaseConfig) (*storage.Backend, error) {
		be := storage.NewSQLiteBackend(db)
		be.MigratedAtOpen = false
		be.Migrate = func(context.Context) error { return persistence.ErrSchemaNewerThanBinary }
		return be, nil
	}))
	if err == nil || c != nil {
		t.Fatalf("a database newer than the binary must stop construction: container=%v err=%v", c != nil, err)
	}
	if !errors.Is(err, persistence.ErrSchemaNewerThanBinary) {
		t.Fatalf("the refusal must reach Run's caller unwrapped enough to name it: %v", err)
	}
	if code := ExitCode(err); code == 0 {
		t.Fatalf("the daemon must exit non-zero on it, got exit code %d", code)
	}
}
