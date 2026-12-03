package supportbundle

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #989 (GDPR design §4.27.2 item 1). Found at review (the design
// sweep), observable at unit: a support bundle, which leaves the host,
// copied task messages linked to a restricted subject. Driven with a real
// SQLite message repository so the withholding SQL runs.
func TestSupportBundle989_ARestrictedMessageIsCountedNotCopied(t *testing.T) {
	b, _ := fullyWiredBuilder(t)
	db := sqlitetest.Memory(t)
	ctx := context.Background()
	if err := sqlite.NewTaskRepository(db.DB).Create(ctx, &persistence.Task{ID: "task_test_1", ProjectID: "proj1",
		Status: persistence.TaskStatusRunning, MaxAttempts: 1, Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	msgs := sqlite.NewTaskMessageRepository(db.DB)
	for _, m := range []*persistence.TaskMessage{
		{ID: "m-secret", Content: "SECRET note about the subject"},
		{ID: "m-plain", Content: "ordinary note"},
	} {
		m.TaskID, m.AuthorKind, m.MessageKind, m.CreatedAt = "task_test_1", persistence.TaskMessageAuthorOperator, persistence.TaskMessageKindMessage, time.Now().UTC()
		if err := msgs.Insert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	sqlitetest.RestrictRow(t, db.DB, "task_messages", "m-secret", "proj1")
	b.Repos.Messages = msgs

	res, err := b.Build(ctx, Request{TaskID: "task_test_1", MaxSize: 200 << 20})
	if err != nil {
		t.Fatal(err)
	}
	got := string(res.Files["task/messages.json"])
	if strings.Contains(got, "SECRET note") || !strings.Contains(got, "ordinary note") {
		t.Fatalf("task/messages.json = %s", got)
	}
	if want := persistence.WithheldLine(1, "message(s)"); res.Truncations["task/messages.json"] != want {
		t.Fatalf("the bundle records %q, want %q", res.Truncations["task/messages.json"], want)
	}
}
