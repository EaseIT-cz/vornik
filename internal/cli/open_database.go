package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/storage"
)

// openDatabase is storage.Open for a command. On SQLite the first program of a
// new version upgrades the database; a person who waits for that is told so on
// stderr (GitHub #1492).
func openDatabase(ctx context.Context, cfg config.DatabaseConfig) (*storage.Backend, error) {
	return storage.Open(persistence.WithUpgradeObserver(ctx, persistence.UpgradeObserver{
		Every: 5 * time.Second,
		Notify: func(e persistence.UpgradeEvent) {
			if e.Err == nil { // the command prints its error itself
				_, _ = fmt.Fprintf(os.Stderr, "database upgrade %s after %s: %s\n", e.Message, e.Elapsed.Round(time.Second), e.Step)
			}
		},
	}), cfg)
}
