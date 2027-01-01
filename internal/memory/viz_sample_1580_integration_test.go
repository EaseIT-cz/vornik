//go:build integration

package memory_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1580, found on the reference installation: to pick 500 chunks for the
// vector map the query sorted all 72,004 with their vectors, 943 MB on disk,
// and the page gave up. Here a session that may write no file sorts 4,000.
func TestIntegration_TheVectorMapSortsNoVectors_1580(t *testing.T) {
	db := openIngestRecallDB(t)
	ctx := context.Background()
	project := persistence.GenerateID("itest-map")
	t.Cleanup(func() { cleanupProjects(t, db, project) })
	if _, err := db.ExecContext(ctx, `
		INSERT INTO project_memory_chunks (id, project_id, source_name, chunk_index, content, content_hash, embedding, lifecycle_state, validation_status)
		SELECT $1 || '-' || n, $1, 'notes.md', n, repeat('A note about bicycle bells. ', 20) || n, md5($1 || n),
		       (SELECT array_agg(random()) FROM generate_series(1, 1024) WHERE n > 0)::vector, 'published', 'verified'
		FROM generate_series(1, 4000) n`, project); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1) // the two settings are the session's
	t.Cleanup(func() { db.SetMaxOpenConns(0) })
	for _, set := range []string{"SET work_mem = '1MB'", "SET temp_file_limit = '1MB'"} {
		if _, err := db.ExecContext(ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	got, err := memory.NewRepository(db).SampleChunksForViz(ctx, project, nil, true, 500)
	if err != nil || len(got) != 500 {
		t.Fatalf("%d chunks, want 500: %v", len(got), err)
	}
	for _, c := range got {
		if len(c.Embedding) != 1024 || c.ContentSize == 0 || c.SourceName == "" {
			t.Fatalf("a chunk without its vector or text: %d numbers, %d bytes", len(c.Embedding), c.ContentSize)
		}
	}
	if _, err := db.ExecContext(ctx, "RESET ALL"); err != nil {
		t.Fatal(err)
	}
}
