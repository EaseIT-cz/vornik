//go:build integration

package cli

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/postgres"
)

// The clean-up commands pick their rows by a rule, so nobody decided about a
// restricted person's record (Art 18). They deleted it all the same (review,
// 2026-12-26). Each test has one restricted row and one like it that goes.

func restrictedPerson(t *testing.T, db *sql.DB) (link func(table, row string)) {
	t.Helper()
	person := dbcovUniqueProject("person")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ($1, 'Test Person', now(), now())`, person)
	exec(`INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at) VALUES ($1, $1, 'restriction', 'verified', now(), now())`, person)
	exec(`INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by, restricted_at)
		VALUES ($1, $1, $1, 'art18_1_c', 'test', now())`, person)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM data_subject_restrictions WHERE subject_id = $1`, `DELETE FROM data_subject_requests WHERE subject_id = $1`,
			`DELETE FROM data_subject_links WHERE subject_id = $1`, `DELETE FROM data_subjects WHERE id = $1`} {
			exec(q, person)
		}
	})
	return func(table, row string) {
		t.Helper()
		exec(`INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity, created_at)
			VALUES ($1, $2, $3, 'operator', 'asserted', 'shared', now())`, person, table, row)
	}
}

func cleanupExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func idsIn(t *testing.T, db *sql.DB, table, project string) string {
	t.Helper()
	var ids string
	if err := db.QueryRow(`SELECT COALESCE(string_agg(id, ' ' ORDER BY id), '') FROM `+table+` WHERE project_id = $1`, project).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestIntegration_PurgeProducerFailed_KeepsRestricted(t *testing.T) {
	db := dbcovSetup(t)
	p := dbcovUniqueProject("purge-r")
	dbcovCleanupProject(t, db, p)
	link := restrictedPerson(t, db)
	cleanupExec(t, db, `INSERT INTO tasks (id, project_id, status, payload) VALUES ($1, $1, 'FAILED', '{}')`, p)
	cleanupExec(t, db, `INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status) VALUES ($1, $1, $1, 'w', 'r', 'FAILED')`, p)
	cleanupExec(t, db, `INSERT INTO artifacts (id, project_id, task_id, execution_id, name, artifact_class, storage_path) VALUES ($1, $1, $1, $1, 'f', 'OUTPUT', '/nonexistent')`, p)
	t.Cleanup(func() {
		cleanupExec(t, db, `DELETE FROM project_memory_chunks WHERE project_id = $1`, p)
		cleanupExec(t, db, `DELETE FROM tasks WHERE id = $1`, p)
	})
	for _, id := range []string{p + "-free", p + "-held"} {
		cleanupExec(t, db, `INSERT INTO project_memory_chunks (id, project_id, task_id, artifact_id, source_name, content, content_hash) VALUES ($1, $2, $2, $2, 's', 'words', $1)`, id, p)
	}
	link("project_memory_chunks", p+"-held")

	purgeProducerProject, purgeProducerConfirm, purgeProducerExpectCount = p, true, 1
	t.Cleanup(func() { purgeProducerProject, purgeProducerConfirm, purgeProducerExpectCount = "", false, -1 })
	if out, err := dbcovCapture(t, func() error { return runMemoryPurgeProducerFailed(memoryPurgeProducerFailedCmd, nil) }); err != nil {
		t.Errorf("purge of the one free chunk: %v\n%s", err, out)
	}
	if got := idsIn(t, db, "project_memory_chunks", p); got != p+"-held" {
		t.Errorf("left: %q, want the restricted chunk alone", got)
	}
}

// GitHub #1494: evict and wipe took restricted records without a word.
func TestIntegration_EvictAndWipe_AskAboutRestricted(t *testing.T) {
	db := dbcovSetup(t)
	link := restrictedPerson(t, db)
	evict := func() error { return runMemoryEvict(memoryEvictCmd, nil) }
	wipe := func() error { return runMemoryWipe(memoryWipeCmd, nil) }
	memoryEvictConfirm, memoryWipeYes = true, true
	t.Cleanup(func() {
		memoryEvictProject, memoryEvictChunks, memoryEvictConfirm, memoryEvictRestricted = "", "", false, false
		memoryWipeProject, memoryWipeYes, memoryWipeRestricted = "", false, false
	})
	for name, run := range map[string]func() error{"evict": evict, "wipe": wipe} {
		t.Run(name, func(t *testing.T) {
			p := dbcovUniqueProject("ask-r")
			dbcovCleanupProject(t, db, p)
			for _, id := range []string{p + "-free", p + "-held"} {
				cleanupExec(t, db, `INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash) VALUES ($1, $2, 's', 'words', $1)`, id, p)
			}
			link("project_memory_chunks", p+"-held")
			memoryEvictProject, memoryEvictChunks, memoryWipeProject = p, p+"-free,"+p+"-held", p

			memoryEvictRestricted, memoryWipeRestricted = false, false
			_, err := dbcovCapture(t, run)
			if err == nil || !strings.Contains(err.Error(), "1 memory record(s) are under a restriction") || !strings.Contains(err.Error(), "--confirm-restricted") {
				t.Errorf("err = %v, want the refusal", err)
			}
			if got := idsIn(t, db, "project_memory_chunks", p); got != p+"-free "+p+"-held" {
				t.Errorf("left after the refusal: %q", got)
			}
			memoryEvictRestricted, memoryWipeRestricted = true, true
			if out, err := dbcovCapture(t, run); err != nil {
				t.Errorf("confirmed: %v\n%s", err, out)
			}
			if got := idsIn(t, db, "project_memory_chunks", p); got != "" {
				t.Errorf("left after the confirmation: %q", got)
			}
			if name == "evict" {
				var marked string
				if err := db.QueryRow(`SELECT string_agg(chunk_id, ' ') FROM memory_eviction_audit WHERE project_id = $1 AND reason LIKE '%under a restriction%'`, p).Scan(&marked); err != nil || marked != p+"-held" {
					t.Errorf("tombstones that name the restriction: %q, %v", marked, err)
				}
			}
		})
	}
}

func TestIntegration_PruneOrphanedEntities_KeepsRestricted(t *testing.T) {
	db := dbcovSetup(t)
	p := dbcovUniqueProject("prune-r")
	dbcovCleanupProject(t, db, p)
	link := restrictedPerson(t, db)
	t.Cleanup(func() { cleanupExec(t, db, `DELETE FROM knowledge_entities WHERE project_id = $1`, p) })
	for _, id := range []string{"-free", "-held", "-related"} {
		cleanupExec(t, db, `INSERT INTO knowledge_entities (id, project_id, type, canonical_name) VALUES ($1, $2, 'PERSON', $1)`, p+id, p)
	}
	link("knowledge_entities", p+"-held")
	// Deleting the entity at the other end would delete the restricted person's relation.
	cleanupExec(t, db, `INSERT INTO knowledge_edges (id, project_id, from_entity, to_entity, predicate, source_chunks) VALUES ($1, $2, $3, $4, 'knows', '{}')`,
		p+"-edge", p, p+"-related", p+"-held")

	pruneOrphanedProject, pruneOrphanedExecute = p, true
	t.Cleanup(func() { pruneOrphanedProject, pruneOrphanedExecute = "", false })
	out, err := dbcovCapture(t, func() error { return runMemoryPruneOrphaned(memoryPruneOrphanedCmd, nil) })
	if err != nil {
		t.Fatalf("prune: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Deleted 1 entit") || !strings.Contains(out, p+": 1 (") {
		t.Errorf("the preview and the result must both say 1:\n%s", out)
	}
	if got := idsIn(t, db, "knowledge_entities", p); got != p+"-held "+p+"-related" {
		t.Errorf("entities left: %q", got)
	}
	if got := idsIn(t, db, "knowledge_edges", p); got != p+"-edge" {
		t.Errorf("relations left: %q", got)
	}
}

func TestIntegration_MemoryReassign_KeepsRestrictedDuplicate(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	t.Cleanup(memoryReassign_reset)
	from, to := dbcovUniqueProject("re-r-from"), dbcovUniqueProject("re-r-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)
	link := restrictedPerson(t, db)
	add := func(project, id, hash string) {
		cleanupExec(t, db, `INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash) VALUES ($1, $2, 's', 'words', $3)`, id, project, hash)
	}
	add(from, from+"-dup", "h1")
	add(from, from+"-held", "h2")
	add(from, from+"-only", "h3")
	add(to, to+"-1", "h1")
	add(to, to+"-2", "h2")
	link("project_memory_chunks", from+"-held")

	memoryReassignFrom, memoryReassignTo = from, to
	out, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) })
	if err != nil {
		t.Fatalf("reassign: %v\n%s", err, out)
	}
	if !strings.Contains(out, "reassigned 1 rows") || !strings.Contains(out, "1 duplicates dropped") || !strings.Contains(out, "stay (restricted):     1 rows") {
		t.Errorf("output:\n%s", out)
	}
	if got := idsIn(t, db, "project_memory_chunks", from); got != from+"-held" {
		t.Errorf("left in the source: %q, want the restricted duplicate", got)
	}
}

// GitHub #1494, 2026-12-26: the link of a dropped duplicate led to no row, so an
// erasure did not find the same text in the new project and said it was complete. A
// moved chunk's link and waiting embedding stayed under the old project; its deletion
// took the embedding, so the chunk was never searchable by meaning.
func TestIntegration_MemoryReassign1494_KeepsThePersonsLinks(t *testing.T) {
	db := dbcovSetup(t)
	memoryReassign_reset()
	t.Cleanup(memoryReassign_reset)
	from, to := dbcovUniqueProject("re-l-from"), dbcovUniqueProject("re-l-to")
	dbcovCleanupProject(t, db, from)
	dbcovCleanupProject(t, db, to)
	person := dbcovUniqueProject("linked")
	t.Cleanup(func() { cleanupExec(t, db, `DELETE FROM data_subjects WHERE id = $1`, person) })
	cleanupExec(t, db, `INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ($1, 'Test Person', now(), now())`, person)
	for id, c := range map[string][2]string{from + "-dup": {from, "h1"}, from + "-only": {from, "h2"}, to + "-1": {to, "h1"}} {
		cleanupExec(t, db, `INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash) VALUES ($1, $2, 's', 'words', $3)`, id, c[0], c[1])
	}
	for _, row := range []string{from + "-dup", from + "-only"} {
		cleanupExec(t, db, `INSERT INTO data_subject_links (subject_id, table_name, row_id, project_id, source, confidence, exclusivity, created_at)
			VALUES ($1, 'project_memory_chunks', $2, $3, 'operator', 'asserted', 'exclusive', now())`, person, row, from)
	}
	cleanupExec(t, db, `INSERT INTO memory_embed_queue (chunk_id, project_id) VALUES ($1, $2)`, from+"-only", from)

	memoryReassignFrom, memoryReassignTo = from, to
	if out, err := dbcovCapture(t, func() error { return runMemoryReassign(memoryReassignCmd, nil) }); err != nil {
		t.Fatalf("reassign: %v\n%s", err, out)
	}
	if _, err := postgres.NewProjectDataCleanupRepositoryWithoutCacheEviction(db).DeleteProjectData(context.Background(), from, time.Time{}); err != nil {
		t.Fatal(err)
	}
	var links, queued string
	if err := db.QueryRow(`SELECT COALESCE(string_agg(row_id || '@' || project_id, ' ' ORDER BY row_id), '') FROM data_subject_links WHERE subject_id = $1`, person).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if want := from + "-only@" + to + " " + to + "-1@" + to; links != want {
		t.Errorf("after the move and the deletion of the old project the person's links are %q, want %q", links, want)
	}
	if err := db.QueryRow(`SELECT COALESCE(string_agg(chunk_id, ' '), '') FROM memory_embed_queue WHERE project_id = $1`, to).Scan(&queued); err != nil || queued != from+"-only" {
		t.Errorf("waiting embeddings of the new project: %q, %v", queued, err)
	}
}
