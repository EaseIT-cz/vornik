package sqlite_test

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #477 (found at review: the GDPR umbrella audit 2026-10-21, #115,
// listed the free-text backstop as reaching memory chunks only). Same suite
// as the Postgres lane.
func TestSubjectTextTables_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunSubjectTextTablesSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), sqliteTextTables{db})
}

type sqliteTextTables struct{ db *sqlite.DB }

func sqliteTS(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func (s sqliteTextTables) SeedChatTurn(ctx context.Context, id, projectID, userMessage, response, toolCalls string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_audit_log (id, ts, project_id, user_message, response, tool_calls_json)
		VALUES (?, ?, ?, ?, ?, ?)`, id, sqliteTS(at), projectID, userMessage, response, toolCalls)
	return err
}

func (s sqliteTextTables) SeedTaskMessage(ctx context.Context, id, projectID, content string, at time.Time) error {
	taskID := "task-" + id
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, created_at, updated_at)
		VALUES (?, ?, 'COMPLETED', ?, ?)`, taskID, projectID, sqliteTS(at), sqliteTS(at)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_messages (id, task_id, author_kind, message_kind, content, created_at)
		VALUES (?, ?, 'operator', 'message', ?, ?)`, id, taskID, content, sqliteTS(at))
	return err
}

func (s sqliteTextTables) Link(ctx context.Context, subjectID, table, rowID, projectID, source string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO data_subject_links
		(subject_id, table_name, row_id, project_id, source, confidence, exclusivity, created_at)
		VALUES (?, ?, ?, ?, ?, 'possible', 'unknown', ?)`,
		subjectID, table, rowID, projectID, source, sqliteTS(time.Now()))
	return err
}

func (s sqliteTextTables) Restrict(ctx context.Context, table, rowID, projectID string) (func() error, error) {
	subject, rid, now := "ds_"+rowID, "dsx_"+rowID, sqliteTS(time.Now())
	if err := s.Link(ctx, subject, table, rowID, projectID, "operator_asserted"); err != nil {
		return nil, err
	}
	// The request the restriction answers, as the Postgres lane writes it
	// (review 7e92 F4).
	if _, err := s.db.ExecContext(ctx, `INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at)
		VALUES (?, ?, 'restriction', 'verified', ?, ?)`, "dsr_"+rowID, subject, now, now); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO data_subject_restrictions
		(id, subject_id, request_id, ground, restricted_by, restricted_at)
		VALUES (?, ?, ?, 'art18_1_a', 'suite', ?)`, rid, subject, "dsr_"+rowID, now); err != nil {
		return nil, err
	}
	return func() error {
		_, err := s.db.ExecContext(context.Background(), `UPDATE data_subject_restrictions
			SET lifted_at = ?, lifted_by = 'suite', lift_reason = 'test', subject_informed_at = ? WHERE id = ?`, now, now, rid)
		return err
	}, nil
}

func TestSubjectDocumentList_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunSubjectDocumentListSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), sqliteTextTables{db})
}

func (s sqliteTextTables) SeedExtractedDocument(ctx context.Context, id, projectID, status, storagePath, outlineJSON string, totalBytes int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO extracted_documents
		(id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, outline_blob,
		 section_count, total_text_bytes, status, extracted_at)
		VALUES (?, ?, ?, 'test', '1', 'text/plain', ?, ?, 1, ?, ?, ?)`,
		id, projectID, "art-"+id, storagePath, outlineJSON, totalBytes, status, sqliteTS(at))
	return err
}

// GitHub #989: same suite as the Postgres lane.
func TestTaskMessageWithhold_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTaskMessageWithholdSuite(t, sqlite.NewTaskMessageRepository(db.DB), sqliteTextTables{db})
}

func TestLinkedRowRestricted_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunLinkedRowRestrictedSuite(t, db.DB, sqliteTextTables{db})
}

// GitHub #990: same suite as the Postgres lane.
func TestSubjectProfileSearch_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunSubjectProfileSearchSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), sqlite.NewOperatorProfileRepository(db.DB), sqliteTextTables{db})
}

// GitHub #990, review 993b F1/F2: SQLite has no channel_sessions table, so a
// session search errors there rather than reporting nothing found.
func TestSubjectSessionSearch990_SQLiteErrors(t *testing.T) {
	db := newTestDB(t)
	got, err := persistence.NewSQLSubjectTextSearch(db.DB).FindMentions(context.Background(), persistence.SubjectTextQuery{
		Term: "anyone", Table: persistence.LinkedTableChannelSessions})
	if err == nil {
		t.Fatalf("a session search on SQLite returned %d rows and no error", len(got))
	}
}

// GitHub #990: same suite as the Postgres lane.
func TestSubjectUnlinkable_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunSubjectUnlinkableSuite(t, persistence.NewSQLSubjectTextSearch(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.ExecContext(ctx, q, args...)
			return err
		},
		func(int) string { return "?" })
}
