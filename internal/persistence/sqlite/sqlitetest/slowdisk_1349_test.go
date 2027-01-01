package sqlitetest

import (
	"path/filepath"
	"testing"
	"time"
)

// TestSlowWALSync1349: the pause is real, so a test that passes under it did
// not pass for want of one. A commit under synchronous(FULL) syncs the log and
// must take at least the pause; under the fixture's OFF it must not.
func TestSlowWALSync1349(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slow.db")
	SlowWALSync(t, path, 0)
	db := Connect(t, path)
	db.SetMaxOpenConns(1)
	const pause = 300 * time.Millisecond
	commit := func(level string) time.Duration {
		t.Helper()
		if _, err := db.Exec(`PRAGMA synchronous = ` + level + `; CREATE TABLE IF NOT EXISTS probe (v INTEGER)`); err != nil {
			t.Fatal(err)
		}
		SlowWALSync(t, path, pause)
		defer SlowWALSync(t, path, 0)
		start := time.Now()
		if _, err := db.Exec(`INSERT INTO probe (v) VALUES (1)`); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	if d := commit("FULL"); d < pause {
		t.Errorf("a FULL commit took %v, want at least %v", d, pause)
	}
	if d := commit("OFF"); d >= pause {
		t.Errorf("an OFF commit took %v: it synced", d)
	}
}
