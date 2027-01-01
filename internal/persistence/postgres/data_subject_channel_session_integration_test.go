//go:build integration

package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"vornik.io/vornik/internal/datasubject"
)

// channel_sessions in the Art 15/20 export, against a real database.
//
// audit 2026-10-12: channel_sessions.history was neither exported nor erased;
// the collector read only active_project, keyed on session_id although the
// primary key is (kind, session_id). Design
// 2026-07-29-art17-redact-and-reembed §15.10, GitHub #344.

func resetChannelSessionFixture(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`DELETE FROM data_subject_links WHERE subject_id LIKE 'ds_w42_%'`,
		`DELETE FROM data_subjects WHERE id LIKE 'ds_w42_%'`,
		`DELETE FROM channel_sessions WHERE session_id LIKE 'w42-%'`,
		`DELETE FROM tasks WHERE id LIKE 'w42-%'`,
		`DELETE FROM chat_audit_log WHERE id LIKE 'w42-%'`,
		`DELETE FROM users WHERE id LIKE 'w42-%'`,
	} {
		if _, err := db.DB.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("reset: %s: %v", stmt, err)
		}
	}
}

func seedSession(t *testing.T, db *DB, kind, sid, history string) {
	t.Helper()
	if _, err := db.DB.ExecContext(context.Background(),
		`INSERT INTO channel_sessions (kind, session_id, active_project, history)
		 VALUES ($1, $2, 'proj', $3::jsonb)`, kind, sid, history); err != nil {
		t.Fatalf("seed session %s/%s: %v", kind, sid, err)
	}
}

func channelSessionRepo(t *testing.T) (*DB, *DataSubjectRepository) {
	t.Helper()
	db := newIntegrationDB(t)
	resetChannelSessionFixture(t, db)
	t.Cleanup(func() { resetChannelSessionFixture(t, db) })
	repo := NewDataSubjectRepository(db.DB)
	if err := repo.CreateSubject(context.Background(), datasubject.Subject{ID: "ds_w42_a", DisplayName: "Jane Doe"}); err != nil {
		t.Fatalf("subject: %v", err)
	}
	return db, repo
}

func sessionLink(rowID string) datasubject.Link {
	return datasubject.Link{
		Table: datasubject.TableChannelSessions, RowID: rowID,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain,
		Exclusivity: datasubject.ExclusiveRow,
	}
}

// Two kinds share one session id: the export reads the linked kind's history
// and no other.
func TestIntegrationChannelSession_ExportReadsTheLinkedKindsHistory(t *testing.T) {
	db, repo := channelSessionRepo(t)
	seedSession(t, db, "webchat", "w42-same", `[{"role":"user","content":"jane webchat turn"}]`)
	if err := repo.AddIdentifier(context.Background(), "ds_w42_a", datasubject.Identifier{Kind: datasubject.KindWebChat, Value: "w42-same",
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	seedSession(t, db, "slack", "w42-same", `[{"role":"user","content":"someone else's slack turn"}]`)

	items, err := repo.CollectItems(context.Background(), "ds_w42_a",
		[]datasubject.Link{sessionLink("webchat/w42-same")})
	if err != nil {
		t.Fatalf("CollectItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("want one item, got %+v", items)
	}
	if !strings.Contains(items[0].Content, "jane webchat turn") || strings.Contains(items[0].Content, "slack turn") {
		t.Errorf("export must carry the linked session's history only, got %q", items[0].Content)
	}
	// Art 20: the history is exported as its structured JSON, not flattened.
	if !strings.Contains(items[0].Content, `"role": "user"`) {
		t.Errorf("the history must be exported as JSON, got %q", items[0].Content)
	}
	if items[0].Exclusivity != datasubject.ExclusiveRow {
		t.Errorf("a webchat session linked to one subject is exclusive, got %s", items[0].Exclusivity)
	}
	if !items[0].ProvidedBySubject {
		t.Error("a session history holds the subject's own messages; it is in Art 20 scope")
	}
}

// GitHub #1398: whose web chat a session is comes from what was stored with its
// turns. Only the subject's own is exported in full and erased.
func TestIntegrationChannelSession_WebChatOwner(t *testing.T) {
	db, repo := channelSessionRepo(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for id, name := range map[string]string{"w42-jane": "Jane Doe", "w42-bob": "Bob Example"} {
		exec(`INSERT INTO users (id, display_name) VALUES ($1, $2)`, id, name)
		exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ($1, $2, 'api_key', $3)`, id+"-idn", id, id+"-key")
	}
	links := []datasubject.Link{{Table: datasubject.TableUserIdentities, RowID: "w42-jane-idn", Source: datasubject.SourceOperatorAsserted,
		Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}}
	const own, other, unknown = datasubject.ChatOwnedBySubject, datasubject.ChatOwnedByOther, datasubject.ChatOwnerUnknown
	cases := []struct {
		id          string
		users       []string // chat_audit_log.user_id of each turn
		actor, key  string   // of a task the chat started
		want        datasubject.ChatOwnership
		wantAccount string
	}{
		{"account", []string{"web-chat:c", "user:w42-jane"}, "", "", own, ""},
		{"key", []string{"api_key:w42-jane-key"}, "", "", own, ""},
		{"bob", []string{"user:w42-bob"}, "", "", other, "w42-bob"},
		{"bobs key", []string{"api_key:w42-bob-key"}, "", "", other, "w42-bob"},
		{"two people", []string{"user:w42-jane", "user:w42-bob"}, "", "", other, "w42-bob"},
		{"old, with a task", []string{"web-chat:c"}, "user:w42-bob", "", other, "w42-bob"},
		{"old, with a key's task", []string{"web-chat:c"}, "", "w42-jane-key", own, ""},
		{"old", []string{"web-chat:c"}, "", "", unknown, ""},
		{"a key of nobody", []string{"user:w42-jane", "api_key:w42-none"}, "", "", unknown, ""},
		{"no turns", nil, "", "", unknown, ""},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			sid := "w42-" + c.id
			seedSession(t, db, "webchat", sid, `[{"role":"user","content":"hello"}]`)
			for i, u := range c.users {
				exec(`INSERT INTO chat_audit_log (id, chat_id, user_id) VALUES ($1, $2, $3)`, fmt.Sprintf("%s-%d", sid, i), "web-chat:"+sid, u)
			}
			if c.actor != "" || c.key != "" {
				exec(`INSERT INTO tasks (id, project_id, status, chat_turn_id, created_by_actor, created_by_api_key_id)
					VALUES ($1, 'w42-p', 'COMPLETED', $2, NULLIF($3, ''), NULLIF($4, ''))`, sid, sid+"-0", c.actor, c.key)
			}
			check := func(sid string) {
				t.Helper()
				items, err := repo.CollectItems(ctx, "ds_w42_a", append([]datasubject.Link{sessionLink("webchat/" + sid)}, links...))
				if err != nil || len(items) == 0 {
					t.Fatalf("items %+v, %v", items, err)
				}
				it := items[0]
				if it.ChatOwner.Ownership != c.want || it.ChatOwner.AccountID != c.wantAccount ||
					it.Exclusivity.TreatAsShared() != (c.want != own) || c.wantAccount != "" && it.ChatOwner.Name != "Bob Example" {
					t.Errorf("%+v, %s", it.ChatOwner, it.Exclusivity)
				}
			}
			check(sid)
			// #1416 gives an old chat its person's key; the answer stays.
			sessions := NewChannelSessionRepository(db.DB)
			_, version, err := sessions.Version(ctx, "webchat", sid)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := sessions.Rename(ctx, "webchat", sid, sid+"-moved", version); err != nil || !ok {
				t.Fatalf("rename: %v, %v", ok, err)
			}
			check(sid + "-moved")
		})
	}
}

// A multi-party kind is shared whatever the link says (Art 15(4)), so the
// export withholds its content.
func TestIntegrationChannelSession_MultiPartyKindIsWithheldAsShared(t *testing.T) {
	db, repo := channelSessionRepo(t)
	seedSession(t, db, "slack", "w42-thread", `[{"role":"user","content":"From: bob\n\nbob's words"}]`)
	items, err := repo.CollectItems(context.Background(), "ds_w42_a",
		[]datasubject.Link{sessionLink("slack/w42-thread")})
	if err != nil {
		t.Fatalf("CollectItems: %v", err)
	}
	if len(items) != 1 || items[0].Exclusivity != datasubject.SharedRow {
		t.Fatalf("a slack session must be treated as shared, got %+v", items)
	}
	// export.go withholds the content of every TreatAsShared item; that rule is
	// tested there.
	if !items[0].Exclusivity.TreatAsShared() {
		t.Error("the exporter must withhold this item")
	}
}

// A legacy bare session id resolves when unambiguous and is refused, never
// silently picked, when several kinds hold it.
func TestIntegrationChannelSession_LegacyBareIDResolvesOnlyWhenUnambiguous(t *testing.T) {
	db, repo := channelSessionRepo(t)
	ctx := context.Background()
	seedSession(t, db, "webchat", "w42-unique", `[{"role":"user","content":"only one"}]`)
	// Legacy links predate Link.Validate's form check; CollectItems takes the
	// stored link as it is.
	legacy := func(id string) []datasubject.Link { return []datasubject.Link{sessionLink(id)} }
	items, err := repo.CollectItems(ctx, "ds_w42_a", legacy("w42-unique"))
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Content, "only one") {
		t.Fatalf("an unambiguous legacy id must resolve: items=%+v err=%v", items, err)
	}

	// A legacy bare GitHub id contains "/" but does not parse as <kind>/...
	// ("w42-o" is not a kind), so it falls back to the bare-id lookup.
	seedSession(t, db, "github", "w42-o/repo#issues/1", `[{"role":"user","content":"gh turn"}]`)
	items, err = repo.CollectItems(ctx, "ds_w42_a", legacy("w42-o/repo#issues/1"))
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Content, "gh turn") {
		t.Fatalf("a legacy bare id with a slash must resolve through the fallback: items=%+v err=%v", items, err)
	}

	// No row with that bare id any more: the link is skipped, not an error.
	items, err = repo.CollectItems(ctx, "ds_w42_a", legacy("w42-gone"))
	if err != nil || len(items) != 0 {
		t.Fatalf("a legacy id with no row must be skipped: items=%+v err=%v", items, err)
	}

	seedSession(t, db, "webchat", "w42-dup", `[]`)
	seedSession(t, db, "slack", "w42-dup", `[]`)
	if _, err := repo.CollectItems(ctx, "ds_w42_a", legacy("w42-dup")); err == nil ||
		!strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("an ambiguous legacy id must be refused, got %v", err)
	}
}

// GitHub #1398, second part: a Telegram or Slack chat is another person's only
// when its address or its turns prove it. Everything else has no owner, and is
// deleted (#346 Q5).
func TestIntegrationChannelSession_PrivateChatOfOther(t *testing.T) {
	db, repo := channelSessionRepo(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const sessions = `DELETE FROM channel_sessions WHERE session_id LIKE '%4242%'`
	exec(sessions)
	t.Cleanup(func() { _, _ = db.DB.Exec(sessions) })
	for id, name := range map[string]string{"w42-jane": "Jane Doe", "w42-bob": "Bob Example"} {
		exec(`INSERT INTO users (id, display_name) VALUES ($1, $2)`, id, name)
	}
	for ext, user := range map[string]string{"telegram:42421": "w42-jane", "telegram:42422": "w42-jane", "telegram:42423": "w42-bob", "slack:U4242J": "w42-jane", "slack:U4242B": "w42-bob"} {
		channel, id, _ := strings.Cut(ext, ":")
		exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ($1, $2, $3, $4)`, "w42-"+ext, user, channel, id)
	}
	links := []datasubject.Link{{Table: datasubject.TableUserIdentities, RowID: "w42-telegram:42421", Source: datasubject.SourceOperatorAsserted,
		Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}}
	if err := repo.AddIdentifier(ctx, "ds_w42_a", datasubject.Identifier{Kind: datasubject.KindChannel, Value: "telegram:42428",
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	const none, other = datasubject.ChatOwnership(""), datasubject.ChatOwnedByOther
	for i, c := range []struct {
		name, kind, id string
		users          []string
		want           datasubject.ChatOwnership
		wantName       string
	}{
		{"her private chat", "telegram", "42421", nil, none, ""},
		{"the private chat of her other sign-in", "telegram", "42422", nil, none, ""},
		{"his private chat", "telegram", "42423", nil, other, "Bob Example"},
		{"a number of nobody, and hers is recorded", "telegram", "42429", nil, other, ""},
		{"a number of nobody that was recorded for her", "telegram", "42428", nil, none, ""},
		{"a group", "telegram", "-42423", []string{"telegram:42423"}, none, ""},
		{"her direct message", "slack", "T/D4242#1.1", []string{"slack:U4242J"}, none, ""},
		{"his direct message", "slack", "T/D4243#4242", []string{"slack:U4242B"}, other, "Bob Example"},
		{"a direct message of nobody known, and she has no recorded Slack id", "slack", "T/D4246#4242", []string{"slack:U4242X"}, none, ""},
		{"a direct message without a turn left", "slack", "T/D4244#4242", nil, none, ""},
		{"a direct message with two speakers", "slack", "T/D4245#4242", []string{"slack:U4242B", "slack:U4242J"}, none, ""},
		{"her slash command", "slack", "T/C4242#slash:U4242J", nil, none, ""},
		{"his slash command", "slack", "T/C4242#slash:U4242B", nil, other, "Bob Example"},
		{"a channel thread where only he spoke", "slack", "T/C4242#1.1", []string{"slack:U4242B"}, none, ""},
		{"an issue where only he spoke", "github", "acme/shop#issues/42425", []string{"github:bob"}, none, ""},
		{"e-mail", "email", "4242@example.com", nil, none, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			seedSession(t, db, c.kind, c.id, `[{"role":"user","content":"hello"}]`)
			for j, u := range c.users {
				exec(`INSERT INTO chat_audit_log (id, chat_id, user_id) VALUES ($1, $2, $3)`, fmt.Sprintf("w42-o%d-%d", i, j), c.kind+":"+c.id, u)
			}
			items, err := repo.CollectItems(ctx, "ds_w42_a", append([]datasubject.Link{sessionLink(c.kind + "/" + c.id)}, links...))
			if err != nil || len(items) == 0 {
				t.Fatalf("items %+v, %v", items, err)
			}
			if it := items[0]; it.ChatOwner.Ownership != c.want || it.ChatOwner.Name != c.wantName || !it.Exclusivity.TreatAsShared() {
				t.Errorf("%+v, %s", it.ChatOwner, it.Exclusivity)
			}
		})
	}
}
