package sqlite_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1193 (found at production, 2026-12-20: a key rotated in the console
// lost permissions). A rotation keeps the key's owner, its CI trusts, its
// connected apps and its tasks (so its spend), and ends the old key in the
// same transaction. The Postgres half is TestIntegrationKeyRotation1193.
func TestKeyRotation1193_CarriesWhatTheKeyHeld(t *testing.T) {
	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)

	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	old := &persistence.APIKey{ID: "akey-1193-old", ProjectID: "p1193", Name: "laptop", KeyHash: "h1193-old", KeyPrefix: "sk-vornik-o", CreatedAt: time.Now().UTC(), ClientKind: "claude-code"}
	if err := keys.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO companion_oauth_tokens (id, token_hash, kind, family_id, client_id, key_id, resource, created_at, expires_at, family_started_at)
		VALUES ('ot1193', 'th', 'access', 'f', 'c', 'akey-1193-old', 'r', '2026-12-23 00:00:00', '2027-12-23 00:00:00', '2026-12-23 00:00:00')`)

	exec(`INSERT INTO users (id, display_name, created_at) VALUES ('u1193', 'Owner', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ('ui1193', 'u1193', 'api_key', 'akey-1193-old', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ('ui1193g', 'u1193', 'github', 'akey-1193-old', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO companion_key_oidc_trusts (id, key_id, issuer, audience, repository_id, repository, ref, job_workflow_ref, event_names, created_at, created_by)
		VALUES ('t1193', 'akey-1193-old', 'i', 'a', 1193, 'r', 'ref', 'w', 'push', '2026-12-23 00:00:00', 'op')`)
	oldID := old.ID
	if err := sqlite.NewTaskRepository(db.DB).Create(ctx, &persistence.Task{ID: "task-1193", ProjectID: "p1193", Status: persistence.TaskStatusCompleted, CreatedByAPIKeyID: &oldID}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO task_llm_usage (id, project_id, task_id, execution_id, role, model, cost_usd, recorded_at) VALUES ('l1193', 'p1193', 'task-1193', 'e', 'r', 'm', 1.5, '2026-12-23 00:00:00')`)
	if err := keys.CreateRotated(ctx, old.RotatedCopy("akey-1193-new", "h1193-new", "sk-vornik-n", "op", time.Now().UTC()), old.ID); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"the owner":            `SELECT count(*) FROM user_identities WHERE id = 'ui1193' AND external_id = 'akey-1193-new'`,
		"another channel's id": `SELECT count(*) FROM user_identities WHERE id = 'ui1193g' AND external_id = 'akey-1193-old'`,
		"the CI trust":         `SELECT count(*) FROM companion_key_oidc_trusts WHERE id = 't1193' AND key_id = 'akey-1193-new'`,
		"the old key's end":    `SELECT count(*) FROM api_keys WHERE id = 'akey-1193-old' AND revoked_at IS NOT NULL`,
		"the new key":          `SELECT count(*) FROM api_keys WHERE id = 'akey-1193-new' AND revoked_at IS NULL`,
	} {
		var n int
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil || n != 1 {
			t.Errorf("after the rotation, %s: %d rows, want 1 (%v)", what, n, err)
		}
	}
	// The budget cap compares against this sum: it must not start again.
	if spent, err := sqlite.NewTaskLLMUsageRepository(db.DB).SumCostByAPIKey(ctx, "akey-1193-new", time.Time{}, time.Time{}); err != nil || spent != 1.5 {
		t.Errorf("the new key's spend is %v (%v), want the old key's 1.5", spent, err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM companion_oauth_tokens WHERE id = 'ot1193' AND key_id = 'akey-1193-new'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the connected app did not move: %d (%v)", n, err)
	}
}

// A new column that names a key cannot be forgotten by rotation.
func TestKeyRotation1193_EveryKeyColumnIsADecision(t *testing.T) {
	db := sqlitetest.Memory(t)
	rows, err := db.QueryContext(context.Background(), `SELECT m.name || '.' || c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	census1193(t, cols)
}

// keyColumn1193 matches a column that names an API key by id.
var keyColumn1193 = regexp.MustCompile(`(^|_)key_id$`)

func census1193(t *testing.T, columns []string) {
	t.Helper()
	known := map[string]bool{}
	for _, m := range persistence.RotationMoves {
		known[m.Table+"."+m.Column] = true
	}
	for c := range persistence.RotationKeeps {
		if known[c] {
			t.Errorf("%s is listed as moved and as kept", c)
		}
		known[c] = true
	}
	seen := map[string]bool{}
	named := 0
	for _, c := range columns {
		seen[c] = true
		if !keyColumn1193.MatchString(c[strings.Index(c, ".")+1:]) {
			continue
		}
		named++
		if !known[c] {
			t.Errorf("%s names an API key: list it in RotationMoves, or in RotationKeeps with the reason", c)
		}
	}
	for c := range known {
		if !seen[c] && c != "project_memory_chunks.author_key_id" { // Postgres only
			t.Errorf("%s is listed and the schema has no such column", c)
		}
	}
	t.Logf("examined %d columns, %d of them name a key", len(columns), named)
}

// GitHub #1822 (found at review, observed at integration). The Postgres half is
// TestIntegrationKeyRotation1822.
func TestKeyRotation1822_MovesTheSpendOfTheOldestTasks(t *testing.T) {
	db := sqlitetest.Memory(t)
	exec := func(q string, args ...any) error {
		_, err := db.ExecContext(context.Background(), q, args...)
		return err
	}
	// SQLite stores any bytes as a payload; one that is no JSON must not stop
	// a rotation.
	if err := sqlite.NewTaskRepository(db.DB).Create(context.Background(), &persistence.Task{ID: "task-1822-bad", ProjectID: "p1822",
		Status: persistence.TaskStatusCompleted, Payload: []byte(`{"companion":`)}); err != nil {
		t.Fatal(err)
	}
	repotest.RunKeyRotationOldTasksSuite(t, sqlite.NewAPIKeyRepository(db.DB), sqlite.NewTaskRepository(db.DB), sqlite.NewTaskLLMUsageRepository(db.DB), exec)
}
