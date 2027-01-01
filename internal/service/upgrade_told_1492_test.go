package service

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1492: a start that upgrades the database was silent for as long as
// that took, and systemd killed it after TimeoutStartSec.
func TestInitDatabase_TellsTheUpgrade_1492(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "notify")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	t.Setenv("NOTIFY_SOCKET", socket)

	var log bytes.Buffer
	db := sqlitetest.Memory(t)
	c := &Container{
		Config: &config.Config{Database: config.DatabaseConfig{Driver: "postgres"}},
		Logger: zerolog.New(&log),
		databaseOpener: func(context.Context, config.DatabaseConfig) (*storage.Backend, error) {
			be := storage.NewSQLiteBackend(db)
			be.MigratedAtOpen = false // as a Postgres backend: boot runs the migration
			be.Migrate = func(ctx context.Context) error {
				p := persistence.StartUpgradeProgress(ctx)
				p.Step("1 of 1: migration 301 (example)", true)
				p.End(nil)
				return nil
			}
			return be, nil
		},
	}
	if err := c.initDatabase(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"database upgrade started", "database upgrade finished", "migration 301 (example)"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, log.String())
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	b := make([]byte, 100)
	n, err := conn.Read(b)
	if got := string(b[:n]); err != nil || got != "EXTEND_TIMEOUT_USEC=300000000" {
		t.Errorf("systemd was told %q (%v)", got, err)
	}
}
