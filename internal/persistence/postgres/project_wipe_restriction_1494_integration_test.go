//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1494: the sweeper asks about restrictions, then deletes files and
// rows. A restriction imposed meanwhile was not seen, and its records went.
func TestProjectWipe1494_SeesARestrictionBeingImposed(t *testing.T) {
	db := newIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := fmt.Sprintf("p1494-%d", time.Now().UnixNano())
	for _, q := range []string{
		`INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash) VALUES ($1, $1, 's', 'words', $1)`,
		`INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ($1, 'Test Person', now(), now())`,
		`INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at) VALUES ($1, $1, 'restriction', 'verified', now(), now())`,
		`INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity, created_at)
			VALUES ($1, 'project_memory_chunks', $1, 'operator', 'asserted', 'shared', now())`,
	} {
		if _, err := db.ExecContext(ctx, q, id); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by, restricted_at)
		VALUES ($1, $1, $1, 'art18_1_c', 'test', now())`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := NewProjectDataCleanupRepositoryWithoutCacheEviction(db.DB).DeleteProjectData(ctx, id, time.Time{})
		done <- err
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the wipe did not wait for the restriction (%v)", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND relation = 'data_subject_restrictions'::regclass)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var held *persistence.RestrictedError
	if err := <-done; !errors.As(err, &held) || held.Records != 1 {
		t.Errorf("err = %v, want the refusal with one record", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM project_memory_chunks WHERE id = $1`, id).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d chunk(s) left, %v; want the restricted one", left, err)
	}
}
