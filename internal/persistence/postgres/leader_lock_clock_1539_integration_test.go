//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// GitHub #1539: the lock's expiry was compared with the asking node's clock,
// so a node ten minutes ahead took it from a leader that had just renewed.
func TestIntegrationLeaderLock1539_ANodesClockDoesNotExpireALock(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repo := NewLeaderLockRepository(db.DB)
	worker := fmt.Sprintf("clocktest-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, `DELETE FROM daemon_leader_locks WHERE worker_id = $1`, worker) })
	slow, fast := time.Now().Add(-10*time.Minute), time.Now().Add(10*time.Minute)
	if ok, _, err := repo.Acquire(ctx, worker, "a", slow, time.Minute); err != nil || !ok {
		t.Fatalf("a: %v %v", ok, err)
	}
	if ok, err := repo.Renew(ctx, worker, "a", slow, time.Minute); err != nil || !ok {
		t.Fatalf("a renews: %v %v", ok, err)
	}
	if gone, err := repo.DeleteExpired(ctx, worker, fast); err != nil || gone != nil {
		t.Errorf("DeleteExpired took a live lock: %+v, %v", gone, err)
	}
	if ok, _, err := repo.Acquire(ctx, worker, "b", fast, time.Minute); err != nil || ok {
		t.Errorf("b took a live lock: %v %v", ok, err)
	}
	if err := repo.Release(ctx, worker, "a"); err != nil {
		t.Fatal(err)
	}
	if ok, epoch, err := repo.Acquire(ctx, worker, "b", slow, time.Minute); err != nil || !ok || epoch != 2 {
		t.Errorf("b after the release: %v, epoch %d, %v; want true, 2", ok, epoch, err)
	}
}
