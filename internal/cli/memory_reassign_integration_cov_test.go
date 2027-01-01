//go:build integration

package cli

// Integration coverage for `vornikctl memory reassign` (the DB path in
// memory.go: runMemoryReassign). Covers validation guards, dry-run,
// the collision-drop + transactional move, and the empty-source case.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func memoryReassign_reset() {
	memoryReassignFrom, memoryReassignTo = "", ""
	memoryReassignDryRun = false
	memoryReassignNew = true // these projects have no file
}

func TestIntegration_MemoryReassign_RequiresFromTo(t *testing.T) {
	dbcovSetup(t)
	memoryReassign_reset()
	err := runMemoryReassign(memoryReassignCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "--from and --to are required") {
		t.Fatalf("expected required guard, got %v", err)
	}
}

func TestIntegration_MemoryReassign_FromToMustDiffer(t *testing.T) {
	dbcovSetup(t)
	memoryReassign_reset()
	memoryReassignFrom, memoryReassignTo = "same", "same"
	err := runMemoryReassign(memoryReassignCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("expected differ guard, got %v", err)
	}
}

func TestIntegration_MemoryReassign_DryRunCounts(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	from := dbcovUniqueProject("re-from")
	to := dbcovUniqueProject("re-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)
	dbcovSeedChunk(t, db, from, "s1", "alpha", "")
	dbcovSeedChunk(t, db, from, "s2", "beta", "")

	memoryReassignFrom, memoryReassignTo = from, to
	memoryReassignDryRun = true
	out, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) })
	if err != nil {
		t.Fatalf("reassign dry-run: %v", err)
	}
	if !strings.Contains(out, "2 rows") || !strings.Contains(out, "dry-run: no changes made") {
		t.Fatalf("dry-run output wrong:\n%s", out)
	}
	// Source untouched.
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM project_memory_chunks WHERE project_id=$1`, from).Scan(&n)
	if n != 2 {
		t.Errorf("dry-run moved rows: source has %d, want 2", n)
	}
}

func TestIntegration_MemoryReassign_EmptySourceNothingToDo(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	from := dbcovUniqueProject("re-empty-from")
	to := dbcovUniqueProject("re-empty-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)

	memoryReassignFrom, memoryReassignTo = from, to
	out, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) })
	if err != nil {
		t.Fatalf("reassign empty: %v", err)
	}
	if !strings.Contains(out, "nothing to do") {
		t.Fatalf("expected nothing-to-do:\n%s", out)
	}
}

func TestIntegration_MemoryReassign_MovesAndDropsCollisions(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	from := dbcovUniqueProject("re-move-from")
	to := dbcovUniqueProject("re-move-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)

	// Two source chunks. One shares a content_hash with a dest chunk
	// (collision → dropped); the other is unique (moved).
	// dbcovSeedChunk derives content_hash from id+content, so to force
	// a collision we insert matching hashes manually.
	_, _ = db.Exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, chunk_index, content, content_hash, created_at)
		VALUES ('s-dup','` + from + `','src','0','dup','SHARED-HASH', now())`)
	_, _ = db.Exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, chunk_index, content, content_hash, created_at)
		VALUES ('d-dup','` + to + `','src','0','dup','SHARED-HASH', now())`)
	_, _ = db.Exec(`INSERT INTO project_memory_chunks (id, project_id, source_name, chunk_index, content, content_hash, created_at)
		VALUES ('s-uniq','` + from + `','src','0','uniq','UNIQ-HASH', now())`)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM project_memory_chunks WHERE id IN ('s-dup','d-dup','s-uniq')`)
	})

	memoryReassignFrom, memoryReassignTo = from, to
	out, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) })
	if err != nil {
		t.Fatalf("reassign move: %v", err)
	}
	if !strings.Contains(out, "reassigned 1 rows") || !strings.Contains(out, "1 duplicates dropped") {
		t.Fatalf("expected 1 moved + 1 dropped:\n%s", out)
	}
	// Source now empty.
	var srcN int
	_ = db.QueryRow(`SELECT COUNT(*) FROM project_memory_chunks WHERE project_id=$1`, from).Scan(&srcN)
	if srcN != 0 {
		t.Errorf("source not drained: %d", srcN)
	}
	// Dest has its original + the moved-unique = 2.
	var dstN int
	_ = db.QueryRow(`SELECT COUNT(*) FROM project_memory_chunks WHERE project_id=$1`, to).Scan(&dstN)
	if dstN != 2 {
		t.Errorf("dest count = %d, want 2", dstN)
	}
}

// GitHub #1529: a typing error in --to moved all memory of a project out of
// reach, and neither a move nor a retag left an audit row. Found at: review,
// observed at integration.
func TestIntegration_MemoryReassign_KnownProjectAndAudit_1529(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	t.Setenv("USER", "mover1529")
	from, to := dbcovUniqueProject("re-known-from"), dbcovUniqueProject("re-known-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM admin_audit WHERE target=$1`, "project:"+from) })
	dbcovSeedChunk(t, db, from, "k1", "alpha", "")
	configs := t.TempDir()
	for _, d := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(configs, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configs, "projects", to+".yaml"), []byte("projectId: "+to+"\ndisplayName: d\nswarmId: s\ndefaultWorkflowId: w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VORNIK_CONFIGS_DIR", configs)
	memoryReassignNew = false
	left := func() (n int) {
		_ = db.QueryRow(`SELECT COUNT(*) FROM project_memory_chunks WHERE project_id=$1`, from).Scan(&n)
		return n
	}
	for _, wrong := range []string{to + " ", to[:len(to)-1]} {
		memoryReassignFrom, memoryReassignTo = from, wrong
		_, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) })
		if err == nil || !strings.Contains(err.Error(), "nothing was moved") || left() != 1 {
			t.Fatalf("--to %q: %v, %d chunks left, want a refusal and 1", wrong, err, left())
		}
	}
	memoryReassignTo = to
	if _, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) }); err != nil || left() != 0 {
		t.Fatalf("a known project: %v, %d chunks left", err, left())
	}
	var who, after string
	if err := db.QueryRow(`SELECT principal, after_state::text FROM admin_audit WHERE action='memory.reassign' AND target=$1`, "project:"+from).Scan(&who, &after); err != nil {
		t.Fatalf("no audit row of the move: %v", err)
	}
	if who != "cli:mover1529" || !strings.Contains(after, `"moved": 1`) || !strings.Contains(after, to) {
		t.Errorf("audit row: %s %s", who, after)
	}

	dbcovSeedChunk(t, db, from, "k2", "beta", "")
	memoryScopeRetagProject, memoryScopeRetagFrom, memoryScopeRetagTo, memoryScopeRetagPattern = from, "", "example.com/a/b", ""
	memoryScopeRetagDryRun, memoryScopeRetagYes = false, true
	if _, err := dbcovCapture(t, func() error { return runMemoryScopeRetag(memoryScopeRetagCmd, nil) }); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT after_state::text FROM admin_audit WHERE action='memory.scope_retag' AND target=$1`, "project:"+from).Scan(&after); err != nil || !strings.Contains(after, `"retagged": 1`) {
		t.Errorf("audit row of the retag: %q, %v", after, err)
	}
}
