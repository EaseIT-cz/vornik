package sqlitetest

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// RestrictRow links one row of table to a fresh data subject and places that
// subject under an active Art 18 restriction, as the subject commands would
// (GitHub #989). It returns the function that lifts it. For tests of readers
// that must withhold restricted rows.
func RestrictRow(t testing.TB, db *sql.DB, table, rowID, projectID string) (lift func()) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	subject, req, rid := "ds_"+rowID, "dsr_"+rowID, "dsx_"+rowID
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO data_subject_links (subject_id, table_name, row_id, project_id, source, confidence, exclusivity, created_at)
			VALUES (?, ?, ?, ?, 'operator_asserted', 'possible', 'unknown', ?)`, []any{subject, table, rowID, projectID, now}},
		{`INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at)
			VALUES (?, ?, 'restriction', 'verified', ?, ?)`, []any{req, subject, now, now}},
		{`INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by, restricted_at)
			VALUES (?, ?, ?, 'art18_1_a', 'test', ?)`, []any{rid, subject, req, now}},
	} {
		if _, err := db.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("RestrictRow: %v", err)
		}
	}
	return func() {
		t.Helper()
		if _, err := db.ExecContext(context.Background(), `UPDATE data_subject_restrictions
			SET lifted_at = ?, lifted_by = 'test', lift_reason = 'test', subject_informed_at = ? WHERE id = ?`, now, now, rid); err != nil {
			t.Fatalf("RestrictRow lift: %v", err)
		}
	}
}
