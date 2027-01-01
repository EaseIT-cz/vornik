package sqlite_test

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// audit 2026-10-12 (GitHub #355): the SQLite driver had no data_subjects,
// data_subject_identifiers or data_subject_requests table and a stub
// memory_policy_evaluations repository, so on Community's default backend a
// data-subject request could not be recorded and the firewall audit read empty.
// Each contract below is the one Postgres runs in the integration lane.

func TestDataSubjectStore_Contract(t *testing.T) {
	repotest.RunDataSubjectStoreSuite(t, sqlite.NewDataSubjectRepository(newTestDB(t).DB))
}

func TestDataSubjectLedger_Contract(t *testing.T) {
	repotest.RunDataSubjectLedgerSuite(t, sqlite.NewDataSubjectRepository(newTestDB(t).DB))
}

func TestDataSubjectRestrictionStore_Contract(t *testing.T) {
	repotest.RunDataSubjectRestrictionStoreSuite(t, sqlite.NewDataSubjectRepository(newTestDB(t).DB))
}

func TestDataSubjectCollectErase_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectCollectEraseSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		seedChatTurnForSuite(db), seedChunkForSuite(db))
}

// audit 2026-10-16 (GitHub #344, slice 5d-E): transcript exports omitted tool
// arguments, signals, metadata and the author. Same suite as Postgres.
func TestDataSubjectTranscriptExport_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectTranscriptExportSuite(t, sqlite.NewDataSubjectRepository(db.DB), sqliteTranscriptSeeder{db})
}

type sqliteTranscriptSeeder struct{ db *sqlite.DB }

func (s sqliteTranscriptSeeder) SeedChatTurnFull(ctx context.Context, id, projectID, userID, message, toolCallsJSON, signalsJSON string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_audit_log
		(id, ts, project_id, user_id, user_message, tool_calls_json, hallucination_signals_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), projectID, userID, message, toolCallsJSON, signalsJSON)
	return err
}

func (s sqliteTranscriptSeeder) SeedTaskMessage(ctx context.Context, id, projectID, authorID, content, metadataJSON string) error {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	taskID := "task-" + id
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, created_at, updated_at)
		VALUES (?, ?, 'COMPLETED', ?, ?)`, taskID, projectID, now, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_messages
		(id, task_id, author_kind, author_id, message_kind, content, metadata, created_at)
		VALUES (?, ?, 'operator', ?, 'message', ?, ?, ?)`,
		id, taskID, nullIfEmptyText(authorID), content, nullIfEmptyText(metadataJSON), now)
	return err
}

func nullIfEmptyText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func TestMemoryPolicyEvaluation_Contract(t *testing.T) {
	repotest.RunMemoryPolicyEvaluationSuite(t, sqlite.NewMemoryPolicyEvaluationRepository(newTestDB(t).DB))
}

// audit 2026-10-12 (GitHub #355): a database created before the subject store
// reached SQLite gains its tables and the collector's content_title column on
// the next Migrate, and its existing rows survive.
func TestDataSubjectStore_ReconciledOnExistingDatabase(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	for _, stmt := range []string{
		`DROP TABLE data_subjects`, `DROP TABLE data_subject_identifiers`,
		`DROP TABLE data_subject_requests`, `DROP TABLE memory_policy_evaluations`,
		`ALTER TABLE project_memory_chunks DROP COLUMN content_title`,
		`INSERT INTO project_memory_chunks (id, project_id, content, created_at)
		 VALUES ('c-old', 'p-old', 'old', '2026-10-01T00:00:00.000000000Z')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("simulate an older database (%s): %v", stmt, err)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var title *string
	if err := db.QueryRowContext(ctx, `SELECT content_title FROM project_memory_chunks WHERE id = 'c-old'`).Scan(&title); err != nil {
		t.Fatalf("content_title not reconciled: %v", err)
	}
	if title != nil {
		t.Errorf("existing chunk content_title = %q, want NULL", *title)
	}
	repotest.RunDataSubjectStoreSuite(t, sqlite.NewDataSubjectRepository(db.DB))
	repotest.RunMemoryPolicyEvaluationSuite(t, sqlite.NewMemoryPolicyEvaluationRepository(db.DB))
}

// GitHub #415 item 3 (Art 17 design §15.12): an erasure evicts the assembled
// black-box trace cache. SQLite has no such table, so the same suite asserts
// the erasure completes and reports the eviction "not applicable".
func TestDataSubjectTraceCacheEviction_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectTraceCacheEvictionSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		seedChatTurnForSuite(db), noTraceCache{})
}

type noTraceCache struct{}

func (noTraceCache) Supported() bool { return false }
func (noTraceCache) SeedAssembledTrace(context.Context, string, string, string) error {
	return nil
}
func (noTraceCache) CountAssembledTraces(context.Context, string) (int, error) { return 0, nil }

func seedChatTurnForSuite(db *sqlite.DB) repotest.SeedChatTurn {
	return func(ctx context.Context, id, projectID, message string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO chat_audit_log (id, ts, project_id, user_message)
			VALUES (?, ?, ?, ?)`, id, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), projectID, message)
		return err
	}
}

// GitHub #344, slice 5d-1a: the guarded transcript write. Same suite as the
// Postgres lane.
func TestTranscriptRedact_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunTranscriptRedactSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		repotest.DBExec{DB: db.DB, BindTime: sqlite.SubjectStoreDialect().BindTime})
}

// GitHub #344, slice 5d-1c: the escalation record. Same suite as Postgres.
func TestDataSubjectEscalation_Contract(t *testing.T) {
	repotest.RunDataSubjectEscalationSuite(t, sqlite.NewDataSubjectRepository(newTestDB(t).DB))
}

// GitHub #472: per-item origins, linked-on dates and the artifact chain.
func TestDataSubjectProvenance_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectProvenanceSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.ExecContext(ctx, q, args...)
			return err
		})
}

// GitHub #473: the recipients a subject's rows reached.
func TestDataSubjectReach_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectReachSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.ExecContext(ctx, q, args...)
			return err
		},
		func(ctx context.Context, id, projectID, executionID, chunkID string) error {
			_, err := db.ExecContext(ctx, `INSERT INTO memory_retrieval_audit (id, project_id, execution_id, query, chunk_ids, retrieved_at)
				VALUES ($1, $2, $3, 'q', json_array($4), '2026-11-20 09:30:00')`, id, projectID, executionID, chunkID)
			return err
		})
}

// GitHub #990: same suite as the Postgres lane.
func TestProfileRedact_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunProfileRedactSuite(t, sqlite.NewDataSubjectRepository(db.DB), sqlite.NewOperatorProfileRepository(db.DB))
}

// GitHub #1346: an erasure left the person's name on the account row.
func TestDataSubjectAccountName_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunDataSubjectAccountNameSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		func(ctx context.Context, q string, args ...any) error {
			_, err := db.ExecContext(ctx, q, args...)
			return err
		},
		func(ctx context.Context, q string, args ...any) (s string, err error) {
			err = db.QueryRowContext(ctx, q, args...).Scan(&s)
			return s, err
		})
}

func TestEveryPersonNameColumnIsDecided(t *testing.T) {
	rows, err := newTestDB(t).QueryContext(context.Background(), `SELECT m.name || '.' || c.name
		FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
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

// GitHub #1456: the messages a person wrote in tasks. Same suite as Postgres.
func TestAuthoredMessages_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunAuthoredMessagesSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		repotest.DBExec{DB: db.DB, BindTime: sqlite.SubjectStoreDialect().BindTime})
}

// GitHub #1464: a restriction covers the messages a person wrote in tasks.
// Same suite as Postgres.
func TestRestrictedMessages_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunRestrictedMessagesSuite(t, sqlite.NewDataSubjectRepository(db.DB), sqlite.NewTaskMessageRepository(db.DB),
		repotest.DBExec{DB: db.DB, BindTime: sqlite.SubjectStoreDialect().BindTime})
}

// GitHub #1484: a person's own chats, without a link. Same suites as Postgres.
func TestOwnTurns_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunOwnTurnsSuite(t, sqlite.NewDataSubjectRepository(db.DB),
		repotest.DBExec{DB: db.DB, BindTime: sqlite.SubjectStoreDialect().BindTime}, false)
}

func TestRestrictedTurns_Contract(t *testing.T) {
	db := newTestDB(t)
	repotest.RunRestrictedTurnsSuite(t, sqlite.NewDataSubjectRepository(db.DB), sqlite.NewChatAuditRepository(db.DB),
		repotest.DBExec{DB: db.DB, BindTime: sqlite.SubjectStoreDialect().BindTime}, false)
}
