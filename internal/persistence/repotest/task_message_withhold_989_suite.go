package repotest

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunTaskMessageWithholdSuite pins TaskMessageFilter.WithholdRestricted
// (GitHub #989, GDPR design §4.27.2 item 1) on both drivers: a message under
// an active restriction is left out by the SQL (its text is never read), an
// unrestricted one is kept, the restricted one returns after the lift, the
// flag unset returns every message, and CountRestricted counts the thread's
// restricted messages.
func RunTaskMessageWithholdSuite(t *testing.T, msgs persistence.TaskMessageRepository, seed TextTableSeeder) {
	t.Helper()
	ctx := context.Background()
	proj := uniqueID("proj")
	first := uniqueID("msg")
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	if err := seed.SeedTaskMessage(ctx, first, proj, "first message", at); err != nil {
		t.Fatal(err)
	}
	taskID := "task-" + first
	restricted := &persistence.TaskMessage{TaskID: taskID, AuthorKind: "operator", MessageKind: "message", Content: "secret about the subject"}
	if err := msgs.Insert(ctx, restricted); err != nil {
		t.Fatal(err)
	}
	kept := &persistence.TaskMessage{TaskID: taskID, AuthorKind: "operator", MessageKind: "message", Content: "ordinary note"}
	if err := msgs.Insert(ctx, kept); err != nil {
		t.Fatal(err)
	}
	lift, err := seed.Restrict(ctx, "task_messages", restricted.ID, proj)
	if err != nil {
		t.Fatal(err)
	}
	list := func(withhold bool) string {
		t.Helper()
		got, err := msgs.List(ctx, persistence.TaskMessageFilter{TaskID: taskID, Limit: 50, WithholdRestricted: withhold})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, m := range got {
			parts = append(parts, m.Content)
		}
		return strings.Join(parts, "|")
	}
	if got := list(true); strings.Contains(got, "secret") || !strings.Contains(got, "ordinary note") || !strings.Contains(got, "first message") {
		t.Errorf("withheld list = %q", got)
	}
	if got := list(false); !strings.Contains(got, "secret") {
		t.Errorf("without the flag every message is listed: %q", got)
	}
	if c, ok := msgs.(persistence.RestrictedMessageCounter); !ok {
		t.Fatal("the repository does not count restricted messages")
	} else if n, err := c.CountRestricted(ctx, taskID); err != nil || n != 1 {
		t.Errorf("CountRestricted = %d, %v; want 1", n, err)
	}
	if err := lift(); err != nil {
		t.Fatal(err)
	}
	if got := list(true); !strings.Contains(got, "secret") {
		t.Errorf("after the lift the message is listed again: %q", got)
	}
}

// RunLinkedRowRestrictedSuite pins persistence.LinkedRowRestricted on both
// drivers (GitHub #989, GDPR design §4.27.2 item 2): false for an unlinked
// id, true while a restriction holds, false after the lift.
func RunLinkedRowRestrictedSuite(t *testing.T, db persistence.DBTX, seed TextTableSeeder) {
	t.Helper()
	ctx := context.Background()
	id, proj := uniqueID("extdoc"), uniqueID("proj")
	check := func(want bool) {
		t.Helper()
		got, err := persistence.LinkedRowRestricted(ctx, db, persistence.TextTableExtractedDocuments, id)
		if err != nil || got != want {
			t.Fatalf("LinkedRowRestricted = %v, %v; want %v", got, err, want)
		}
	}
	check(false)
	lift, err := seed.Restrict(ctx, persistence.TextTableExtractedDocuments, id, proj)
	if err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := lift(); err != nil {
		t.Fatal(err)
	}
	check(false)
}
