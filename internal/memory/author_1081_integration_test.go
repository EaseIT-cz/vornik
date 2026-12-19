//go:build integration

package memory_test

// GitHub #1081 (the #1080 review of Community PR 25's author attribution;
// memory design amendment 2026-12-17). Found at: review, observed at
// integration. A chunk records the depositing key's id, never a copy of its
// name; readers resolve the name from api_keys on id AND the chunk's
// project, so a deleted or foreign key reads as unknown and a rename shows
// everywhere. Behavioural, on the pgvector lane.

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
)

func seedAuthorKey(t *testing.T, db *sql.DB, id, project, name string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix) VALUES ($1, $2, $3, $4, 'sk-vornik-x')`,
		id, project, name, "hash-"+id); err != nil {
		t.Fatalf("seed key %s: %v", id, err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM api_keys WHERE id = $1`, id) })
}

func seedAuthorChunk(t *testing.T, db *sql.DB, id, project, artifactID, taskID string) {
	t.Helper()
	var task any
	if taskID != "" {
		task = taskID
	}
	if _, err := db.Exec(`INSERT INTO artifacts (id, project_id, name, artifact_class, storage_path) VALUES ($1, $2, $1, 'INPUT', '/dev/null') ON CONFLICT (id) DO NOTHING`,
		artifactID, project); err != nil {
		t.Fatalf("seed artifact %s: %v", artifactID, err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM artifacts WHERE id = $1`, artifactID) })
	if _, err := db.Exec(`INSERT INTO project_memory_chunks (id, project_id, artifact_id, task_id, source_name, content, content_hash, created_at)
		VALUES ($1, $2, $3, $4, 'companion:claude-code:note', $5, $6, $7)`,
		id, project, artifactID, task, "note "+id, memory.ContentHash("note "+id), time.Now().UTC()); err != nil {
		t.Fatalf("seed chunk %s: %v", id, err)
	}
}

func authorOf(t *testing.T, repo *memory.Repository, project, chunkID string) memory.ChunkAuthor {
	t.Helper()
	got, err := repo.ChunkAuthors(context.Background(), project, []string{chunkID})
	if err != nil {
		t.Fatal(err)
	}
	return got[chunkID]
}

func TestIntegration_Author1081_KeyIdOnlyResolvedOnReadInItsProject(t *testing.T) {
	db := openIngestRecallDB(t)
	repo := memory.NewRepository(db)
	ctx := context.Background()
	p1 := persistence.GenerateID("itest-1081-p1")
	p2 := persistence.GenerateID("itest-1081-p2")
	t.Cleanup(func() { cleanupProjects(t, db, p1, p2) })
	alice := persistence.GenerateID("akey")
	bob := persistence.GenerateID("akey") // another project's key
	seedAuthorKey(t, db, alice, p1, "alice")
	seedAuthorKey(t, db, bob, p2, "bob")
	seedAuthorChunk(t, db, "c-alice-"+p1, p1, "art-a-"+p1, "")
	seedAuthorChunk(t, db, "c-bob-"+p1, p1, "art-b-"+p1, "")
	seedAuthorChunk(t, db, "c-gone-"+p1, p1, "art-g-"+p1, "")

	if err := repo.PatchAuthorByArtifact(ctx, p1, "art-a-"+p1, alice); err != nil {
		t.Fatal(err)
	}
	// A key from another project, and a key that does not exist, stamp nothing.
	if err := repo.PatchAuthorByArtifact(ctx, p1, "art-b-"+p1, bob); err != nil {
		t.Fatal(err)
	}
	if err := repo.PatchAuthorByArtifact(ctx, p1, "art-g-"+p1, persistence.GenerateID("akey")); err != nil {
		t.Fatal(err)
	}

	if a := authorOf(t, repo, p1, "c-alice-"+p1); a.KeyID != alice || a.Name != "alice" || a.Requested {
		t.Fatalf("alice's deposit: %+v", a)
	}
	if a := authorOf(t, repo, p1, "c-bob-"+p1); a.KeyID != "" {
		t.Fatalf("a foreign project's key must not stamp: %+v", a)
	}
	if a := authorOf(t, repo, p1, "c-gone-"+p1); a.KeyID != "" {
		t.Fatalf("an unknown key must not stamp: %+v", a)
	}

	// No copy of the name: a rename shows on the old chunk.
	if _, err := db.Exec(`UPDATE api_keys SET name = 'alice-renamed' WHERE id = $1`, alice); err != nil {
		t.Fatal(err)
	}
	if a := authorOf(t, repo, p1, "c-alice-"+p1); a.Name != "alice-renamed" {
		t.Fatalf("a renamed key must show its new name on old chunks: %+v", a)
	}
	var cols int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.columns WHERE table_name = 'project_memory_chunks' AND column_name = 'author_label'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 0 {
		t.Fatal("project_memory_chunks must not store a copy of the key's name (author_label)")
	}

	// A key moved to another project reads as unknown here.
	if _, err := db.Exec(`UPDATE api_keys SET project_id = $2 WHERE id = $1`, alice, p2); err != nil {
		t.Fatal(err)
	}
	if a := authorOf(t, repo, p1, "c-alice-"+p1); a.Name != "" {
		t.Fatalf("a key of another project must read as unknown: %+v", a)
	}
	if _, err := db.Exec(`UPDATE api_keys SET project_id = $2 WHERE id = $1`, alice, p1); err != nil {
		t.Fatal(err)
	}

	// A deleted key reads as unknown, though its id stays on the chunk.
	if _, err := db.Exec(`DELETE FROM api_keys WHERE id = $1`, alice); err != nil {
		t.Fatal(err)
	}
	if a := authorOf(t, repo, p1, "c-alice-"+p1); a.KeyID != alice || a.Name != "" {
		t.Fatalf("a deleted key reads as unknown with its id kept: %+v", a)
	}
}

func TestIntegration_Author1081_FilterByKeyIdAndRequestedBy(t *testing.T) {
	db := openIngestRecallDB(t)
	repo := memory.NewRepository(db)
	ctx := context.Background()
	p1 := persistence.GenerateID("itest-1081-f")
	t.Cleanup(func() { cleanupProjects(t, db, p1) })
	alice := persistence.GenerateID("akey")
	impostor := persistence.GenerateID("akey")
	seedAuthorKey(t, db, alice, p1, "alice")
	seedAuthorKey(t, db, impostor, p1, "alice") // same name, another key
	seedAuthorChunk(t, db, "c1-"+p1, p1, "art1-"+p1, "")
	seedAuthorChunk(t, db, "c2-"+p1, p1, "art2-"+p1, "")
	if err := repo.PatchAuthorByArtifact(ctx, p1, "art1-"+p1, alice); err != nil {
		t.Fatal(err)
	}
	if err := repo.PatchAuthorByArtifact(ctx, p1, "art2-"+p1, impostor); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.ListRecentChunksWithOptions(ctx, p1, 50, "", false, false, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ChunkID != "c1-"+p1 || rows[0].Author.KeyID != alice {
		t.Fatalf("the filter must match the key id, never the shared name: %+v", rows)
	}

	// A workflow's chunk carries its task creator as requested_by.
	task := persistence.GenerateID("task")
	if _, err := db.Exec(`INSERT INTO tasks (id, project_id, created_by_api_key_id) VALUES ($1, $2, $3)`, task, p1, alice); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tasks WHERE id = $1`, task) })
	seedAuthorChunk(t, db, "c3-"+p1, p1, "art3-"+p1, task)
	if err := repo.PatchAuthorFromTaskByArtifact(ctx, p1, "art3-"+p1, task); err != nil {
		t.Fatal(err)
	}
	if a := authorOf(t, repo, p1, "c3-"+p1); a.KeyID != alice || !a.Requested {
		t.Fatalf("a workflow chunk is requested_by its task creator: %+v", a)
	}
}
