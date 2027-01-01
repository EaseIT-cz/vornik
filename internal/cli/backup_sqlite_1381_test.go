package cli

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1381, journey 4. Found at: e2e-lane (TestBackupOfSQLite): on SQLite, backup and restore went
// to the PostgreSQL of the default settings, localhost:5432.
func TestRefuseSQLite1381(t *testing.T) {
	if err := refuseSQLite(&config.DatabaseConfig{Driver: "sqlite", Path: "/srv/v.db"}); err == nil || !strings.Contains(err.Error(), "/srv/v.db") {
		t.Errorf("SQLite: %v", err)
	}
	for _, driver := range []string{"", "postgres"} {
		if err := refuseSQLite(&config.DatabaseConfig{Driver: driver}); err != nil {
			t.Errorf("driver %q: %v", driver, err)
		}
	}
}
