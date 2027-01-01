package service

import (
	"context"
	"path/filepath"
	"testing"
)

// TestDaemonFlushLoop1349: a daemon on a SQLite file starts the loop that
// bounds what a power loss drops, and stops it, which syncs once more, while
// the database is still open.
func TestDaemonFlushLoop1349(t *testing.T) {
	cfg := newComposerWiringTestConfig(t)
	cfg.Database.Path = filepath.Join(t.TempDir(), "daemon.db")
	c, err := newUnitTestContainer(t, cfg, isolatedConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	stop := c.stopFlushLoop
	if stop == nil {
		t.Fatal("the daemon opened SQLite without the flush loop")
	}
	stopped := 0
	c.stopFlushLoop = func() {
		stopped++
		if err := c.DB.PingContext(context.Background()); err != nil {
			t.Errorf("the database was closed before the last flush: %v", err)
		}
		stop()
	}
	if err := c.shutdown(); err != nil {
		t.Fatal(err)
	}
	if stopped != 1 {
		t.Errorf("shutdown stopped the loop %d times, want once", stopped)
	}
}
