package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

// GitHub #1088 (design 13, "The change (2026-12-12)"): the project page's
// counts must be bounded by an index on the project, on this driver as on
// Postgres (migration 276 there).
func TestSchema_ProjectPageCountIndexes_1088(t *testing.T) {
	ctx := context.Background()
	cfg := DefaultConfig()
	cfg.Path = filepath.Join(t.TempDir(), "indexes.db")
	db, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, tc := range []struct{ table, index, columns string }{
		{"project_memory_chunks", "idx_chunks_project_time", "project_id,created_at"},
		{"tasks", "idx_tasks_project_status", "project_id,status"},
	} {
		rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, tc.index)
		if err != nil {
			t.Fatalf("%s: %v", tc.index, err)
		}
		var cols []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c)
		}
		_ = rows.Close()
		got := ""
		for i, c := range cols {
			if i > 0 {
				got += ","
			}
			got += c
		}
		if got != tc.columns {
			t.Errorf("%s on %s covers %q, want %q", tc.index, tc.table, got, tc.columns)
		}
	}
}
