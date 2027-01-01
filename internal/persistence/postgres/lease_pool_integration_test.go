//go:build integration

package postgres

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Production, 2026-12-26 09:51:54-09:52:07: the disk stalled, 24 lease
// renewals waited for it on 24 of the pool's 25 connections, and reads failed
// with "context deadline exceeded". A row lock stands in for the stalled disk.
func TestIntegrationLeaseRenewalsLeaveConnectionsForReads(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	blocker := newIntegrationDB(t)
	const pool, leases = leaseConns + 2, 3 * leaseConns
	db.SetMaxOpenConns(pool)
	repo := NewLeaderLockRepository(db.DB)
	prefix := fmt.Sprintf("pooltest-%d-", time.Now().UnixNano())
	for i := range leases {
		if ok, _, err := repo.Acquire(ctx, fmt.Sprint(prefix, i), "me", time.Now(), time.Minute); err != nil || !ok {
			t.Fatalf("acquire: %v %v", ok, err)
		}
	}
	t.Cleanup(func() {
		_, _ = blocker.ExecContext(ctx, `DELETE FROM daemon_leader_locks WHERE worker_id LIKE $1`, prefix+"%")
	})
	stall, err := blocker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stall.Rollback() }()
	if _, err := stall.ExecContext(ctx, `SELECT 1 FROM daemon_leader_locks WHERE worker_id LIKE $1 FOR UPDATE`, prefix+"%"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, leases)
	for i := range leases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.Renew(ctx, fmt.Sprint(prefix, i), "me", time.Now(), time.Minute)
			if err != nil || !ok {
				errs <- fmt.Errorf("renew %d: %v %w", i, ok, err)
			}
		}()
	}
	for deadline := time.Now().Add(10 * time.Second); db.Stats().InUse < leaseConns; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the renewals never started")
		}
	}
	time.Sleep(300 * time.Millisecond)

	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var n int
	readErr := db.QueryRowContext(readCtx, `SELECT 1`).Scan(&n)
	_ = stall.Rollback()
	wg.Wait()
	close(errs)
	if readErr != nil {
		t.Errorf("a read while the renewals wait: %v", readErr)
	}
	for err := range errs {
		t.Error(err)
	}
}
