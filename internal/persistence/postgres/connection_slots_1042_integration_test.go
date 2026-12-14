//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// GitHub #1042 (found 2026-12-06 on the operator's bench host: five daemons
// at 25 connections each exhausted a server's max_connections 100). The
// doctor's db_pool_headroom reads the server's limits and the slots in use;
// review 1bfc found that a role without pg_read_all_stats sees only its own
// sessions, so the query must say whether it saw everyone.
func TestReadConnectionSlots_CountsOtherPoolsAndVisibility_1042(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)

	before, err := ReadConnectionSlots(ctx, db.DB)
	if err != nil {
		t.Fatal(err)
	}
	if before.MaxConnections <= 0 || before.SuperuserReserved < 0 || before.Reserved < 0 {
		t.Fatalf("server limits not read: %+v", before)
	}
	if !before.SeesAll {
		t.Fatalf("the lane's role is a superuser or pg_read_all_stats member and must see every session: %+v", before)
	}

	// A second pool holding three connections is "others" to the first.
	other, err := Connect(ctx, integrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	for i := 0; i < 3; i++ {
		c, err := other.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if err := c.PingContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after, err := ReadConnectionSlots(ctx, db.DB)
	if err != nil {
		t.Fatal(err)
	}
	if after.Held < before.Held+3 {
		t.Fatalf("three held connections in another pool: Held went %d -> %d, want at least +3", before.Held, after.Held)
	}

	// A role without pg_read_all_stats is told it does not see everyone.
	role := fmt.Sprintf("slots_1042_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'slots-1042-test'", role)); err != nil {
		t.Fatalf("create a restricted role (the lane's role must be able to): %v", err)
	}
	t.Cleanup(func() {
		// Runs after restricted.Close (cleanups are LIFO). A role left behind
		// on the shared lane server is a failure, not a quiet leak.
		if _, err := db.ExecContext(context.Background(), "DROP ROLE IF EXISTS "+role); err != nil {
			t.Errorf("drop the restricted role %s: %v", role, err)
		}
	})
	cfg := integrationConfig()
	cfg.User, cfg.Password = role, "slots-1042-test"
	restricted, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatalf("connect as the restricted role: %v", err)
	}
	t.Cleanup(func() { _ = restricted.Close() })
	limited, err := ReadConnectionSlots(ctx, restricted.DB)
	if err != nil {
		t.Fatal(err)
	}
	if limited.SeesAll {
		t.Fatalf("a role without pg_read_all_stats reported that it sees every session: %+v", limited)
	}
}
