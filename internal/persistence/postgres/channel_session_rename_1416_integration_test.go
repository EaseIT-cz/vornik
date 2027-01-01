//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1416: a web chat from before the update gets the key of its person.
// The data-subject links that name the row move in the same statement, or an
// erasure would report a vanished row while the chat lives on under a new id.
func TestChannelSessionRename1416(t *testing.T) {
	ctx := context.Background()
	db, repo := fenceRepo(t)
	const subject = "fence-subject-1416"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	clean := func() {
		exec(`DELETE FROM data_subjects WHERE id = $1`, subject)
		exec(`DELETE FROM chat_audit_log WHERE id LIKE 'fence-1416-%'`)
	}
	clean()
	t.Cleanup(clean)
	exec(`INSERT INTO data_subjects (id, display_name) VALUES ($1, 'fence')`, subject)
	link := func(rowID, exclusivity string) {
		t.Helper()
		exec(`INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity)
			VALUES ($1, 'channel_sessions', $2, 'test', 'confirmed', $3)`, subject, rowID, exclusivity)
	}
	links := func(rowID string) (n int) {
		t.Helper()
		if err := db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM data_subject_links WHERE subject_id = $1 AND row_id = $2`, subject, rowID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	turnsOf := func(chatID string) (n int) {
		t.Helper()
		if err := db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_audit_log WHERE id LIKE 'fence-1416-%' AND chat_id = $1`, chatID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	save := func(id string) int64 {
		t.Helper()
		v, ok, err := repo.SaveIfVersion(ctx, "webchat", id, "p", []byte(`[{"role":"user","content":"a"}]`), nil)
		if err != nil || !ok {
			t.Fatalf("save %s: ok=%v err=%v", id, ok, err)
		}
		return v
	}

	v := save("fence-old")
	link("webchat/fence-old", "exclusive")
	link("fence-old", "shared") // the form of older links: one person can have both
	link("webchat/fence-other", "exclusive")
	for i, chatID := range []string{"web-chat:fence-old", "web-chat:fence-old", "web-chat:fence-other"} {
		exec(`INSERT INTO chat_audit_log (id, chat_id, user_id) VALUES ($1, $2, 'user:u1')`, fmt.Sprintf("fence-1416-%d", i), chatID)
	}
	before, err := repo.Load(ctx, "webchat", "fence-old")
	if err != nil {
		t.Fatal(err)
	}

	if moved, err := repo.Rename(ctx, "webchat", "fence-old", "fence-new", v+1000); err != nil || moved {
		t.Fatalf("a stale version: moved=%v err=%v", moved, err)
	}
	save("fence-taken")
	if moved, err := repo.Rename(ctx, "webchat", "fence-old", "fence-taken", v); err != nil || moved {
		t.Fatalf("an existing target: moved=%v err=%v", moved, err)
	}
	if links("webchat/fence-old") != 1 || turnsOf("web-chat:fence-old") != 2 {
		t.Fatal("a refused rename moved the link or the turns")
	}

	if moved, err := repo.Rename(ctx, "webchat", "fence-old", "fence-new", v); err != nil || !moved {
		t.Fatalf("rename: moved=%v err=%v", moved, err)
	}
	if _, err := repo.Load(ctx, "webchat", "fence-old"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("the old id still answers: %v", err)
	}
	after, err := repo.Load(ctx, "webchat", "fence-new")
	if err != nil || string(after.History) != string(before.History) || !after.UpdatedAt.Equal(before.UpdatedAt) || after.Version == v {
		t.Fatalf("after: %+v, %v (before %+v)", after, err, before)
	}
	if links("webchat/fence-old") != 0 || links("fence-old") != 0 || links("webchat/fence-new") != 1 || links("webchat/fence-other") != 1 {
		t.Fatal("the links did not follow the chat")
	}
	var kept string
	if err := db.DB.QueryRowContext(ctx, `SELECT exclusivity FROM data_subject_links WHERE subject_id = $1 AND row_id = 'webchat/fence-new'`, subject).Scan(&kept); err != nil || kept != "shared" {
		t.Fatalf("a shared chat became %q (%v): an erasure would delete another person's words", kept, err)
	}
	// The turns say whose the chat is (#1398) and where a task's notice goes.
	if turnsOf("web-chat:fence-old") != 0 || turnsOf("web-chat:fence-new") != 2 || turnsOf("web-chat:fence-other") != 1 {
		t.Fatal("the turns did not follow the chat")
	}
}
