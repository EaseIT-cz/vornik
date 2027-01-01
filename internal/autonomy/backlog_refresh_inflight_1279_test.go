package autonomy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1279: the refresh from origin put back the [x] and [!] marks and
// dropped [~], so an item already handed to a task read as new at the next
// tick, whatever became of its task. The duplicate window (24 h) refused it and
// the items after it waited; then it ran again.
func TestBacklogTick_1279_ADispatchedItemSurvivesTheRefresh(t *testing.T) {
	for name, tc := range map[string]struct {
		status persistence.TaskStatus
		mark   string
	}{
		"completed": {persistence.TaskStatusCompleted, "- [x] fix the parser (task: "},
		"failed":    {persistence.TaskStatusFailed, "- [!] fix the parser (task: "},
		"parked":    {persistence.TaskStatusAwaitingInput, "- [~] fix the parser (task: "},
	} {
		t.Run(name, func(t *testing.T) {
			ws, work := seedBacklogClone675(t)
			repo, tick := backlogManager675(t, ws)
			require.NoError(t, tick())
			require.Len(t, repo.createdTasks(), 1)
			repo.createdTasks()[0].Status = tc.status

			require.NoError(t, tick())

			body, err := os.ReadFile(filepath.Join(work, "BACKLOG.md"))
			require.NoError(t, err)
			assert.Contains(t, string(body), tc.mark)
			tasks := repo.createdTasks()
			require.Len(t, tasks, 2)
			assert.Contains(t, string(tasks[1].Payload), "add a test", "the second tick takes the next item")
			assert.NotContains(t, string(tasks[1].Payload), "fix the parser")
		})
	}
}
