//go:build integration

package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

func postgresSeedTime(at time.Time) any { return at }

func TestIntegrationStepPromptGrace_1475(t *testing.T) {
	db := newIntegrationDB(t).DB
	repotest.RunStepPromptGrace1475Suite(t, db, postgresSeedTime, NewStepPromptRepository(db), NewExecutionStepOutcomeRepository(db))
}

func TestIntegrationChatPromptGrace_1475(t *testing.T) {
	db := newIntegrationDB(t).DB
	repotest.RunChatPromptGrace1475Suite(t, db, postgresSeedTime, NewChatAuditRepository(db))
}

func TestIntegrationProjectTexts_1475(t *testing.T) {
	db := newIntegrationDB(t).DB
	repotest.RunProjectTexts1475Suite(t, db, postgresSeedTime, NewProjectDataCleanupRepository(db, memory.EvictProjectEmbeddingCache), true)
}

// Masking one record wrote its text over another of the same owner: two ratings
// of one person, two questions with the same message number in two chats
// (GitHub #1475, 2026-12-26). An erasure needs PostgreSQL, so there is no SQLite twin.
func TestIntegrationMaskChangesOnlyItsRecord_1475(t *testing.T) {
	p := newPerson1397(t)
	ctx := context.Background()
	mask := func(s string, _ bool) (string, bool) { return strings.ReplaceAll(s, "Jane Doe", "[erased]"), true }
	p.task("q97-t", "COMPLETED", "", nil)
	p.exec(`INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status) VALUES ('q97-run2', 'q97-t', 'q97', 'w', '1', 'COMPLETED')`)
	p.exec(`INSERT INTO execution_ratings (execution_id, rater_id, verdict, reason) VALUES
		('q97-t-run', 'q97-bob', 'down', 'Jane Doe was not asked'), ('q97-run2', 'q97-bob', 'up', 'the second run is right')`)
	t.Cleanup(func() { p.exec(`DELETE FROM execution_ratings WHERE rater_id = 'q97-bob'`) })
	if _, err := p.repo.MaskTask(ctx, "q97-t", mask); err != nil {
		t.Fatal(err)
	}
	p.exec(`INSERT INTO missions (id, project_id, charter, status, daily_token_limit, created_at, updated_at) VALUES ('q97-m', 'q97', 'c', 'STOPPED', 1, NOW(), NOW())`)
	p.exec(`INSERT INTO mission_chat_messages (channel, chat, message_id, mission_id, question, created_at) VALUES
		('telegram', '1', '55', 'q97-m', 'May I write to Jane Doe?', NOW()), ('telegram', '2', '55', 'q97-m', 'Pay the invoice?', NOW())`)
	if _, err := p.repo.MaskMission(ctx, "q97-m", mask); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ query, want string }{
		{`SELECT reason FROM execution_ratings WHERE execution_id = 'q97-t-run'`, "[erased] was not asked"},
		{`SELECT reason FROM execution_ratings WHERE execution_id = 'q97-run2'`, "the second run is right"},
		{`SELECT question FROM mission_chat_messages WHERE mission_id = 'q97-m' AND chat = '1'`, "May I write to [erased]?"},
		{`SELECT question FROM mission_chat_messages WHERE mission_id = 'q97-m' AND chat = '2'`, "Pay the invoice?"},
	} {
		if got := p.text(c.query); got != c.want {
			t.Errorf("%s: %q, want %q", c.query, got, c.want)
		}
	}
}

// Every table a masking changes is addressed by its whole primary key.
func TestIntegrationMaskKeysArePrimaryKeys_1475(t *testing.T) {
	db := newIntegrationDB(t).DB
	keys := subjectstore.MaskKeys()
	for table, key := range keys {
		var pk string
		if err := db.QueryRowContext(context.Background(), `SELECT COALESCE(string_agg(a.attname, ', ' ORDER BY array_position(i.indkey::int2[], a.attnum)), '')
			FROM pg_index i JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
			WHERE i.indisprimary AND i.indrelid = to_regclass($1)`, table).Scan(&pk); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(key, strings.Split(pk, ", ")) {
			t.Errorf("%s is changed by %v, its primary key is (%s)", table, key, pk)
		}
	}
	if len(keys) < 28 {
		t.Errorf("only %d tables examined", len(keys))
	}
	t.Logf("%d tables examined", len(keys))
}
