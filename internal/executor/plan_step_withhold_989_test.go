package executor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #989 (GDPR design §4.27.2 item 1). Found at review (the design
// sweep), observable at executor-e2e: a task message linked to a restricted
// subject reached the lead's prompt. Driven through the plan step's own load
// and renderer, as #464's test is; lower than executor-e2e because the
// lead's prompt is built from exactly these calls.
func TestLeadThread_989_ARestrictedMessageIsWithheldAndCounted(t *testing.T) {
	db := sqlitetest.Open(t, filepath.Join(t.TempDir(), "vornik.db"))
	tasks := sqlite.NewTaskRepository(db.DB)
	msgs := sqlite.NewTaskMessageRepository(db.DB)
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	wf := "wf"
	task := &persistence.Task{ID: "t989", ProjectID: "p", WorkflowID: &wf, Status: persistence.TaskStatusRunning,
		CreationSource: persistence.TaskCreationSourceUser, Priority: 50, Payload: []byte(`{}`),
		CreatedAt: base, UpdatedAt: base, MaxAttempts: 1, Attempt: 1}
	if err := tasks.Create(ctx, task); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct{ id, kind, text string }{
		{"m1", persistence.TaskMessageKindMessage, "ordinary progress note"},
		{"m2", persistence.TaskMessageKindDirective, "SECRET-directive about the subject"},
	} {
		if err := msgs.Insert(ctx, &persistence.TaskMessage{ID: c.id, TaskID: task.ID,
			AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: c.kind, Content: c.text,
			CreatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	lift := sqlitetest.RestrictRow(t, db.DB, "task_messages", "m2", "p")
	e := &Executor{logger: zerolog.Nop(), taskMessageRepo: msgs}

	thread, withheld := e.loadLeadThread(ctx, task.ID)
	prompt := leadPromptWithWithheld(buildPlanningPromptWithContext("plan it", nil, nil, thread, nil), withheld)
	if strings.Contains(prompt, "SECRET-directive") {
		t.Fatalf("a restricted message reached the lead's prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "ordinary progress note") {
		t.Fatalf("an unrestricted message is still in the prompt:\n%s", prompt)
	}
	if want := persistence.WithheldLine(1, "message(s)"); !strings.Contains(prompt, want) {
		t.Fatalf("the prompt says %q:\n%s", want, prompt)
	}
	// A withheld operator directive applies no structured action (review
	// 6389 finding 3): the parser never sees it.
	if action := resolveOperatorCheckpointAction(thread); action != nil {
		t.Fatalf("a withheld directive produced an action: %+v", action)
	}

	lift()
	thread, withheld = e.loadLeadThread(ctx, task.ID)
	if withheld != 0 || !strings.Contains(buildPlanningPromptWithContext("plan it", nil, nil, thread, nil), "SECRET-directive") {
		t.Fatalf("after the lift the message reaches the lead again (withheld=%d)", withheld)
	}
}
