package sqlitetest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// 2026-12-24: a write still running when a test ended failed the removal of its
// folder ("directory not empty"). The folder goes after the last user let go.
func TestFile_CleanupWaitsForAConnectionInUse(t *testing.T) {
	var released atomic.Bool
	t.Run("ends while its database is in use", func(t *testing.T) {
		conn, err := File(t, "busy.db").Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(200 * time.Millisecond)
			released.Store(true)
			_ = conn.Close()
		}()
	})
	if !released.Load() {
		t.Fatal("the test's folder was removed while its database was in use")
	}
}
