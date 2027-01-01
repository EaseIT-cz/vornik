package missions

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1553: missions share autonomy's failure circuit, which never closed.
// A mission in a project whose tasks failed for some hours could start nothing
// more. After the wait it may start one trial task.
func TestMissionCircuit1553_ATrialAfterTheWait(t *testing.T) {
	w := newWorld(t)
	for i := range 8 {
		id := fmt.Sprintf("failed-%d", i)
		require.NoError(t, w.tasks.Create(w.ctx, &persistence.Task{ID: id, ProjectID: testProject, MaxAttempts: 1,
			CreationSource: persistence.TaskCreationSourceAutonomous, Status: persistence.TaskStatusRunning, CreatedAt: w.now(), UpdatedAt: w.now()}))
		require.NoError(t, w.tasks.UpdateStatus(w.ctx, id, persistence.TaskStatusFailed))
	}
	m := w.start(StartParams{})
	w.model.then(create("plain"))
	w.model.then(w.waitCall(7 * time.Hour))
	w.scan()
	require.Empty(t, w.tasksOf(m.ID))
	require.Contains(t, w.transcript(m.ID), "autonomous tasks are stopped in this project")
	require.Contains(t, w.transcript(m.ID), "one trial task may start after")

	w.pass(7*time.Hour + time.Minute)
	w.model.then(create("plain"))
	w.model.then(say("the trial runs"))
	w.scan()
	w.only(m.ID)
}
