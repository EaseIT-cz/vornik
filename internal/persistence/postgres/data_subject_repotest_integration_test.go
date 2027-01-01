//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #355 (2026-10-13): the data-subject store, the rights ledger, the
// Art 18 record and the firewall evaluation audit, on the lane a production
// deployment runs. Same suites as the SQLite file
// (sqlite/data_subject_repotest_test.go); a disagreement between the two is the
// finding.

func TestDataSubjectStore_PostgresContract(t *testing.T) {
	repotest.RunDataSubjectStoreSuite(t, NewDataSubjectRepository(newIntegrationDB(t).DB))
}

func TestDataSubjectLedger_PostgresContract(t *testing.T) {
	repotest.RunDataSubjectLedgerSuite(t, NewDataSubjectRepository(newIntegrationDB(t).DB))
}

func TestDataSubjectRestrictionStore_PostgresContract(t *testing.T) {
	repotest.RunDataSubjectRestrictionStoreSuite(t, NewDataSubjectRepository(newIntegrationDB(t).DB))
}

func TestDataSubjectCollectErase_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunDataSubjectCollectEraseSuite(t, NewDataSubjectRepository(db.DB),
		func(ctx context.Context, id, projectID, message string) error {
			_, err := db.DB.ExecContext(ctx, `INSERT INTO chat_audit_log (id, project_id, user_message)
				VALUES ($1, $2, $3)`, id, projectID, message)
			return err
		},
		seedChunkForSuite(db))
}

// audit 2026-10-16 (GitHub #344, slice 5d-E): transcript exports omitted tool
// arguments, signals, metadata and the author. Same suite as SQLite.
func TestDataSubjectTranscriptExport_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunDataSubjectTranscriptExportSuite(t, NewDataSubjectRepository(db.DB), pgTranscriptSeeder{db.DB})
}

type pgTranscriptSeeder struct{ db *sql.DB }

func (s pgTranscriptSeeder) SeedChatTurnFull(ctx context.Context, id, projectID, userID, message, toolCallsJSON, signalsJSON string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_audit_log
		(id, project_id, user_id, user_message, tool_calls_json, hallucination_signals_json)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, projectID, userID, message, toolCallsJSON, signalsJSON)
	return err
}

func (s pgTranscriptSeeder) SeedTaskMessage(ctx context.Context, id, projectID, authorID, content, metadataJSON string) error {
	taskID := "task-" + id
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, created_at, updated_at)
		VALUES ($1, $2, 'COMPLETED', now(), now())`, taskID, projectID); err != nil {
		return err
	}
	var author, meta any
	if authorID != "" {
		author = authorID
	}
	if metadataJSON != "" {
		meta = metadataJSON
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_messages
		(id, task_id, author_kind, author_id, message_kind, content, metadata)
		VALUES ($1, $2, 'operator', $3, 'message', $4, $5::jsonb)`,
		id, taskID, author, content, meta)
	return err
}

func TestMemoryPolicyEvaluation_PostgresContract(t *testing.T) {
	repotest.RunMemoryPolicyEvaluationSuite(t, NewMemoryPolicyEvaluationRepository(newIntegrationDB(t).DB))
}

// GitHub #344, slice 5d-1a: the guarded transcript write. Same suite as SQLite.
func TestTranscriptRedact_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunTranscriptRedactSuite(t, NewDataSubjectRepository(db.DB), repotest.DBExec{DB: db.DB})
}

// GitHub #344, slice 5d-1c: the escalation record. Same suite as SQLite.
func TestDataSubjectEscalation_PostgresContract(t *testing.T) {
	repotest.RunDataSubjectEscalationSuite(t, NewDataSubjectRepository(newIntegrationDB(t).DB))
}

// GitHub #472: per-item origins, linked-on dates and the artifact chain.
func TestDataSubjectProvenance_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunDataSubjectProvenanceSuite(t, NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.DB.ExecContext(ctx, q, args...)
			return err
		})
}

// GitHub #473: the recipients a subject's rows reached.
func TestDataSubjectReach_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunDataSubjectReachSuite(t, NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.DB.ExecContext(ctx, q, args...)
			return err
		},
		func(ctx context.Context, id, projectID, executionID, chunkID string) error {
			_, err := db.DB.ExecContext(ctx, `INSERT INTO memory_retrieval_audit (id, project_id, execution_id, query, chunk_ids)
				VALUES ($1, $2, $3, 'q', ARRAY[$4::text])`, id, projectID, executionID, chunkID)
			return err
		})
}

// GitHub #990: same suite as the SQLite file.
func TestProfileRedact_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunProfileRedactSuite(t, NewDataSubjectRepository(db.DB), NewOperatorProfileRepository(db.DB))
}

// GitHub #1346: an erasure left the person's name on the account row.
func TestDataSubjectAccountName_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunDataSubjectAccountNameSuite(t, NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.DB.ExecContext(ctx, q, args...)
			return err
		},
		func(ctx context.Context, q string, args ...any) (s string, err error) {
			err = db.DB.QueryRowContext(ctx, q, args...).Scan(&s)
			return s, err
		})
}

func TestEveryPersonNameColumnIsDecided_Postgres(t *testing.T) {
	rows, err := newIntegrationDB(t).DB.QueryContext(context.Background(), `SELECT c.table_name || '.' || c.column_name
		FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = current_schema() AND t.table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	repotest.CheckPersonNameColumnsDecided(t, columns)
}

// GitHub #1456: the messages a person wrote in tasks. Same suite as SQLite.
func TestAuthoredMessages_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunAuthoredMessagesSuite(t, NewDataSubjectRepository(db.DB), repotest.DBExec{DB: db.DB})
}

// GitHub #1464: a restriction covers the messages a person wrote in tasks.
// Same suite as SQLite.
func TestRestrictedMessages_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunRestrictedMessagesSuite(t, NewDataSubjectRepository(db.DB), NewTaskMessageRepository(db.DB), repotest.DBExec{DB: db.DB})
}

// GitHub #1484: a person's own chats, without a link. Same suites as SQLite,
// which stores no conversations.
func TestOwnTurns_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunOwnTurnsSuite(t, NewDataSubjectRepository(db.DB), repotest.DBExec{DB: db.DB}, true)
}

func TestRestrictedTurns_PostgresContract(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunRestrictedTurnsSuite(t, NewDataSubjectRepository(db.DB), NewChatAuditRepository(db.DB), repotest.DBExec{DB: db.DB}, true)
}
