package dispatcher

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1383: the model that reads a task's status in a chat learns that the
// task issued a value and how to give it. Without a chat there is no note.
func TestCredentialNote1383_ReachesTheModel(t *testing.T) {
	db := sqlitetest.Memory(t)
	tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
	dispatchertest.SeedFailedTask480(t, tasks, execs, "alpha")
	for _, chatID := range []int64{555, 0} {
		model := dispatchertest.NewStatusModel(t)
		agent := NewAgent(model.Provider(), tasks, execs, nil, nil, WithCredentialNote(func(_ context.Context, chat int64, task string) string {
			if chat != 555 || task != dispatchertest.TaskID480 {
				t.Errorf("asked for chat %d, task %q", chat, task)
			}
			return "NOTE-1383"
		}))
		res := agent.Process(context.Background(), Request{Messages: []chat.Message{{Role: "user", Content: "what was the password?"}},
			Project: "alpha", AllowedProjects: []string{"alpha"}, ChatID: chatID})
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		results := model.ToolResults()
		if len(results) < 2 {
			t.Fatalf("%d tool results, want get_task_status and wait_for_task", len(results))
		}
		for _, r := range results {
			if strings.Contains(r, "NOTE-1383") != (chatID == 555) {
				t.Errorf("chat %d: tool result %q", chatID, r)
			}
		}
	}
}
