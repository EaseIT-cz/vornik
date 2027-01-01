package storage

import (
	"context"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// The daemon opens SQLite with synchronous=NORMAL: a commit does not fsync
// under the write lock (GitHub #1349), and a checkpoint still does, so a power
// loss cannot damage the file. It was FULL from 2026-09-13 (review R6 / plan
// §7g) for the apply journal, which now syncs its own commits
// (sqlite.TestFlushedWrites1349).
func TestSQLiteOpensWithSynchronousNormal(t *testing.T) {
	ctx := sqlitetest.Context(t)
	b, err := Open(ctx, config.DatabaseConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "d.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	rep := b.ProbeDurability(ctx)
	if !rep.OK {
		t.Fatalf("sqlite backend must report a durable commit contract, got %+v", rep)
	}
	if rep.Driver != "sqlite" || rep.Detail != "sqlite synchronous=NORMAL" {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := b.DB.ExecContext(ctx, `PRAGMA synchronous = OFF`); err != nil {
		t.Fatal(err)
	}
	b.DB.SetMaxOpenConns(1) // the connection just changed
	if rep := b.ProbeDurability(ctx); rep.OK {
		t.Fatalf("synchronous=OFF must be refused, got %+v", rep)
	}
}

func TestProbeDurability_NilAndUnknown(t *testing.T) {
	if rep := ProbeDurability(context.Background(), "sqlite", nil); rep.OK {
		t.Fatal("nil db must not be durable")
	}
	if rep := (*Backend)(nil).ProbeDurability(context.Background()); rep.OK {
		t.Fatal("nil backend must not be durable")
	}
	if rep := ProbeDurability(context.Background(), "oracle", nil); rep.OK {
		t.Fatal("unknown driver must not be durable")
	}
}
