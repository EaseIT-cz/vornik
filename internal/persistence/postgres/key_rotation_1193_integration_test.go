//go:build integration

package postgres

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1193: the Postgres half of TestKeyRotation1193_CarriesWhatTheKeyHeld
// and of the column census.
func TestIntegrationKeyRotation1193(t *testing.T) {
	db := newIntegrationDB(t)
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys := NewAPIKeyRepository(db.DB)

	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	clear := func() {
		exec(`DELETE FROM users WHERE id = 'u1193'`)
		exec(`DELETE FROM api_keys WHERE id LIKE 'akey-1193-%'`)
	}
	clear()
	t.Cleanup(clear)
	old := &persistence.APIKey{ID: "akey-1193-old", ProjectID: "p1193", Name: "laptop", KeyHash: "h1193-old", KeyPrefix: "sk-vornik-o", CreatedAt: time.Now().UTC(), ClientKind: "claude-code"}
	if err := keys.Create(ctx, old); err != nil {
		t.Fatal(err)
	}

	exec(`INSERT INTO users (id, display_name, created_at) VALUES ('u1193', 'Owner', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ('ui1193', 'u1193', 'api_key', 'akey-1193-old', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES ('ui1193g', 'u1193', 'github', 'akey-1193-old', '2026-12-23 00:00:00')`)
	exec(`INSERT INTO companion_key_oidc_trusts (id, key_id, issuer, audience, repository_id, repository, ref, job_workflow_ref, event_names, created_at, created_by)
		VALUES ('t1193', 'akey-1193-old', 'i', 'a', 1193, 'r', 'ref', 'w', 'push', '2026-12-23 00:00:00', 'op')`)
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
	rows, err := db.QueryContext(ctx, `SELECT table_name || '.' || column_name FROM information_schema.columns WHERE table_schema = current_schema()`)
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
		if !seen[c] {
			t.Errorf("%s is listed and the schema has no such column", c)
		}
	}
	t.Logf("examined %d columns, %d of them name a key", len(columns), named)
}

// GitHub #1822: the Postgres half of TestKeyRotation1822_MovesTheSpendOfTheOldestTasks.
func TestIntegrationKeyRotation1822(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunKeyRotationOldTasksSuite(t, NewAPIKeyRepository(db.DB), NewTaskRepository(db.DB), NewTaskLLMUsageRepository(db.DB), func(q string, args ...any) error {
		_, err := db.ExecContext(context.Background(), q, args...)
		return err
	})
}
