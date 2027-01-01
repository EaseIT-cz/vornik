package sqlite_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #994 (GDPR design §4.27.5 item 8). Found at review (the #989 build),
// observable at integration: Telegram and the steering notifier forwarded an
// open checkpoint's question and options off the host though the checkpoint
// was linked to a restricted subject. The wrapped reader returns it withheld.
func TestRestrictedCheckpoints994(t *testing.T) {
	db := sqlitetest.Memory(t)
	ctx := context.Background()
	tasks := sqlite.NewTaskRepository(db.DB)
	msgs := sqlite.NewTaskMessageRepository(db.DB)
	if err := tasks.Create(ctx, &persistence.Task{ID: "t994", ProjectID: "p", Status: persistence.TaskStatusAwaitingInput,
		MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	cp := &persistence.TaskMessage{TaskID: "t994", AuthorKind: persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint, Content: "SECRET: should I email Jane Doe?",
		Metadata: []byte(`{"options":[{"id":"a","label":"email Jane Doe"}]}`)}
	if err := msgs.Insert(ctx, cp); err != nil {
		t.Fatal(err)
	}
	r := persistence.NewRestrictedCheckpoints(msgs, db.DB)
	got, err := r.GetOpenCheckpoint(ctx, "t994")
	if err != nil || got == nil || !strings.Contains(got.Content, "SECRET") {
		t.Fatalf("unrestricted checkpoint: %+v, %v", got, err)
	}
	sqlitetest.RestrictRow(t, db.DB, "task_messages", cp.ID, "p")
	got, err = r.GetOpenCheckpoint(ctx, "t994")
	if err != nil || got == nil || strings.Contains(got.Content, "SECRET") || string(got.Metadata) != `{"kind":"restricted"}` ||
		!strings.Contains(got.Content, "restricted under Art 18") || got.ID != cp.ID {
		t.Fatalf("restricted checkpoint: %+v, %v", got, err)
	}
	// A failed check withholds too.
	blind := persistence.NewRestrictedCheckpoints(msgs, nil)
	if got, _ := blind.GetOpenCheckpoint(ctx, "t994"); got == nil || strings.Contains(got.Content, "SECRET") {
		t.Fatalf("a failed check forwarded the text: %+v", got)
	}
}
