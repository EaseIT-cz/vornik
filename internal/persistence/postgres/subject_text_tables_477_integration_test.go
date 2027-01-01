//go:build integration

package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #477 (found at review: the GDPR umbrella audit 2026-10-21, #115,
// listed the free-text backstop as reaching memory chunks only). Same suite
// as the SQLite file; a disagreement between the two is the finding.
func TestSubjectTextTables_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSubjectTextTablesSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), pgTextTables{db})
}

type pgTextTables struct{ db *DB }

func (s pgTextTables) SeedChatTurn(ctx context.Context, id, projectID, userMessage, response, toolCalls string, at time.Time) error {
	_, err := s.db.DB.ExecContext(ctx, `INSERT INTO chat_audit_log (id, ts, project_id, user_message, response, tool_calls_json)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, at, projectID, userMessage, response, toolCalls)
	return err
}

func (s pgTextTables) SeedTaskMessage(ctx context.Context, id, projectID, content string, at time.Time) error {
	taskID := "task-" + id
	if _, err := s.db.DB.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, created_at, updated_at)
		VALUES ($1, $2, 'COMPLETED', $3, $3)`, taskID, projectID, at); err != nil {
		return err
	}
	_, err := s.db.DB.ExecContext(ctx, `INSERT INTO task_messages (id, task_id, author_kind, message_kind, content, created_at)
		VALUES ($1, $2, 'operator', 'message', $3, $4)`, id, taskID, content, at)
	return err
}

func (s pgTextTables) Link(ctx context.Context, subjectID, table, rowID, projectID, source string) error {
	if _, err := s.db.DB.ExecContext(ctx, `INSERT INTO data_subjects (id, display_name)
		VALUES ($1, 'suite') ON CONFLICT (id) DO NOTHING`, subjectID); err != nil {
		return err
	}
	_, err := s.db.DB.ExecContext(ctx, `INSERT INTO data_subject_links
		(subject_id, table_name, row_id, project_id, source, confidence, exclusivity)
		VALUES ($1, $2, $3, $4, $5, 'possible', 'unknown')`, subjectID, table, rowID, projectID, source)
	return err
}

func (s pgTextTables) Restrict(ctx context.Context, table, rowID, projectID string) (func() error, error) {
	subject, req, rid := "ds_"+rowID, "dsr_"+rowID, "dsx_"+rowID
	if err := s.Link(ctx, subject, table, rowID, projectID, "operator_asserted"); err != nil {
		return nil, err
	}
	if _, err := s.db.DB.ExecContext(ctx, `INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at)
		VALUES ($1, $2, 'restriction', 'verified', NOW())`, req, subject); err != nil {
		return nil, err
	}
	if _, err := s.db.DB.ExecContext(ctx, `INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by)
		VALUES ($1, $2, $3, 'art18_1_a', 'suite')`, rid, subject, req); err != nil {
		return nil, err
	}
	return func() error {
		_, err := s.db.DB.ExecContext(context.Background(), `UPDATE data_subject_restrictions
			SET lifted_at = NOW(), lifted_by = 'suite', lift_reason = 'test', subject_informed_at = NOW() WHERE id = $1`, rid)
		return err
	}, nil
}

func TestSubjectDocumentList_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSubjectDocumentListSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), pgTextTables{db})
}

func (s pgTextTables) SeedExtractedDocument(ctx context.Context, id, projectID, status, storagePath, outlineJSON string, totalBytes int64, at time.Time) error {
	_, err := s.db.DB.ExecContext(ctx, `INSERT INTO extracted_documents
		(id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, outline_blob,
		 section_count, total_text_bytes, status, extracted_at)
		VALUES ($1, $2, $3, 'test', '1', 'text/plain', $4, $5::jsonb, 1, $6, $7, $8)`,
		id, projectID, "art-"+id, storagePath, outlineJSON, totalBytes, status, at)
	return err
}

// GitHub #989: same suite as the SQLite file.
func TestTaskMessageWithhold_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTaskMessageWithholdSuite(t, NewTaskMessageRepository(db.DB), pgTextTables{db})
}

func TestLinkedRowRestricted_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunLinkedRowRestrictedSuite(t, db.DB, pgTextTables{db})
}

// GitHub #990: same suite as the SQLite file.
func TestSubjectProfileSearch_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSubjectProfileSearchSuite(t, persistence.NewSQLSubjectTextSearch(db.DB), NewOperatorProfileRepository(db.DB), pgTextTables{db})
}

// GitHub #990 (GDPR design §4.28.2 item 2): channel sessions exist only on
// Postgres. A name in the history is found with the row id <kind>/<id> and
// the session's project; a restricted session is skipped.
func TestSubjectSessionSearch990_Postgres(t *testing.T) {
	db := newIntegrationDB(t)
	ctx := context.Background()
	term := "Ygritte" + time.Now().Format("150405000000")
	kind, plain, restricted := "telegram", "s990a-"+term, "s990b-"+term
	for _, id := range []string{plain, restricted} {
		if _, err := db.DB.ExecContext(ctx, `INSERT INTO channel_sessions (kind, session_id, active_project, history)
			VALUES ($1, $2, 'proj-990', $3::jsonb)`, kind, id, `[{"role":"user","content":"tell `+term+` hello"}]`); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.DB.ExecContext(context.Background(), `DELETE FROM channel_sessions WHERE session_id IN ($1, $2)`, plain, restricted)
	})
	if _, err := (pgTextTables{db}).Restrict(ctx, persistence.LinkedTableChannelSessions, kind+"/"+restricted, "proj-990"); err != nil {
		t.Fatal(err)
	}
	got, err := persistence.NewSQLSubjectTextSearch(db.DB).FindMentions(ctx, persistence.SubjectTextQuery{
		SubjectID: "ds-none", Term: term, Table: persistence.LinkedTableChannelSessions})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RowID != kind+"/"+plain || got[0].ProjectID != "proj-990" || !strings.Contains(got[0].Content, term) {
		t.Fatalf("mentions = %+v", got)
	}
	// The row filter takes the linkable id (review 993b F4).
	one, err := persistence.NewSQLSubjectTextSearch(db.DB).FindMentions(ctx, persistence.SubjectTextQuery{
		SubjectID: "ds-none", Term: term, Table: persistence.LinkedTableChannelSessions, RowID: kind + "/" + plain})
	if err != nil || len(one) != 1 || one[0].RowID != kind+"/"+plain {
		t.Fatalf("row filter = %+v, %v", one, err)
	}
}

// GitHub #990: same suite as the SQLite file.
func TestSubjectUnlinkable_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunSubjectUnlinkableSuite(t, persistence.NewSQLSubjectTextSearch(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.DB.ExecContext(ctx, q, args...)
			return err
		},
		func(n int) string { return fmt.Sprintf("$%d", n) })
}
