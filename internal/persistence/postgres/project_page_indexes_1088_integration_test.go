//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"
)

// Migration 276 (GitHub #1088, design 13 "The change (2026-12-12)"): the
// project page's counts must be bounded by an index on the project. The
// retention preview's chunk count needs (project_id, created_at); the task
// status counts need (project_id, status).
func TestIntegrationMigration276_ProjectPageCountIndexes_1088(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, tc := range []struct{ table, index, columns string }{
		{"project_memory_chunks", "idx_memory_chunks_project_created", "(project_id, created_at)"},
		{"tasks", "idx_tasks_project_status", "(project_id, status)"},
	} {
		var indexdef string
		if err := db.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
			WHERE tablename = $1 AND indexname = $2`, tc.table, tc.index).Scan(&indexdef); err != nil {
			t.Fatalf("%s: %v", tc.index, err)
		}
		if !strings.Contains(indexdef, tc.columns) {
			t.Errorf("%s does not cover %s: %s", tc.index, tc.columns, indexdef)
		}
	}
}
