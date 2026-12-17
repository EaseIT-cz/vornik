package executor

// GitHub #1124 (dynamic tool-budget design, amendment 2026-12-15): the cap
// bounds a line to three continuations. Production (2026-12-14/15,
// easeit-companion) reached four in two branches because the depth walk
// never counted the parent itself. The older
// TestScheduleCheckpointFollowUp_DepthCapStopsRunaway passed by accident:
// its fixture gave every task a pointer to the same loop variable, so the
// leaf was its own parent and the walk looped to its guard.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// line1124 stores a root and n continuations, each pointing at the one
// before it, and returns the ids, root first.
func line1124(repo *MockTaskRepo, n int) []string {
	ids := []string{"task_root"}
	repo.AddTask(&persistence.Task{ID: "task_root", ProjectID: "p", CreationSource: persistence.TaskCreationSourceUser})
	for i := 0; i < n; i++ {
		parent := ids[len(ids)-1] // a fresh variable per task
		id := "task_cont_" + string(rune('a'+i))
		repo.AddTask(&persistence.Task{ID: id, ProjectID: "p", CreationSource: persistence.TaskCreationSourceCheckpoint, ParentTaskID: &parent})
		ids = append(ids, id)
	}
	return ids
}

func TestCheckpointDepth1124_ALineHoldsAtMostThreeContinuations(t *testing.T) {
	repo := NewMockTaskRepo()
	e := makeExecutorForCheckpointTests(repo)
	ids := line1124(repo, maxCheckpointDepth)
	get := func(id string) *persistence.Task {
		got, err := repo.Get(context.Background(), id)
		require.NoError(t, err)
		return got
	}
	for i, want := range []int{0, 1, 2, 3} {
		depth, err := e.countCheckpointDepth(context.Background(), get(ids[i]))
		require.NoError(t, err)
		require.Equal(t, want, depth, "continuations in the line ending at %s", ids[i])
	}
	_, err := e.scheduleCheckpointFollowUp(context.Background(), get(ids[maxCheckpointDepth]), "", "publish", "iteration cap")
	require.Error(t, err, "a fourth continuation must be refused")
	require.Contains(t, err.Error(), "reached cap")
	_, err = e.scheduleCheckpointFollowUp(context.Background(), get(ids[maxCheckpointDepth-1]), "", "publish", "iteration cap")
	require.NoError(t, err, "the third is allowed")
}
