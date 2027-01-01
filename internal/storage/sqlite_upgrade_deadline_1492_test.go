package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// endingContext is a caller's context that ends when the test says so.
type endingContext struct {
	context.Context
	done chan struct{}
	err  error
}

func (c *endingContext) Done() <-chan struct{} { return c.done }
func (c *endingContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// GitHub #1492: vornikctl's 30 s limit ended an upgrade of a 1.37 GB file, so
// the command failed each time until the daemon had upgraded it. The limit no
// longer applies to the upgrade; the command says that it has to run again.
// Ctrl-C still ends it.
func TestOpenSQLite_ALimitDoesNotEndTheUpgrade_1492(t *testing.T) {
	for name, tc := range map[string]struct {
		end      error
		upgraded bool
		says     string
	}{
		"the command's time is over": {context.DeadlineExceeded, true, "run it again"},
		"the user stops it":          {context.Canceled, false, "context canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.DatabaseConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "old.db")}
			db := sqlitetest.Open(t, cfg.Path)
			if _, err := db.Exec(`ALTER TABLE missions DROP COLUMN summary`); err != nil {
				t.Fatal(err)
			}

			caller := &endingContext{Context: sqlitetest.Context(t), done: make(chan struct{}), err: tc.end}
			ctx := persistence.WithUpgradeObserver(caller, persistence.UpgradeObserver{Notify: func(e persistence.UpgradeEvent) {
				if e.Message == "started" {
					close(caller.done)
					time.Sleep(50 * time.Millisecond) // let the end reach the upgrade
				}
			}})
			_, err := openSQLite(ctx, cfg)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("Open = %v, want an error with %q", err, tc.says)
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('missions') WHERE name = 'summary'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if (n == 1) != tc.upgraded {
				t.Errorf("upgraded = %v, want %v", n == 1, tc.upgraded)
			}
		})
	}
}
