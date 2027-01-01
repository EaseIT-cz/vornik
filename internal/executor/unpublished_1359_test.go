package executor

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1359, missions design 10.15: what a job kept is counted against the
// branch it is for, without what is in a draft already.
func TestUnpublishedCommits(t *testing.T) {
	requireGitExec(t)
	ctx := context.Background()
	root := t.TempDir()
	origin := seedRepo(t, root, "origin")
	mustGit(t, origin, "git", "branch", "-M", "main")
	clone := filepath.Join(root, "proj")
	mustGit(t, root, "git", "clone", "-q", origin, clone)
	var made []string
	for _, name := range []string{"one", "two", "three"} {
		mustGit(t, clone, "git", "commit", "-q", "--allow-empty", "-m", name)
		made = append(made, gitOut(t, clone, "git", "rev-parse", "HEAD"))
	}
	keep := func(id string) { mustGit(t, clone, "git", "update-ref", missionWorkRef+id, made[2]) }
	for _, id := range []string{"task_a", "task_b", "task_round"} {
		keep(id)
	}

	published := map[string]string{} // by task, the commit a run of it published
	var listErr error
	tasks, runs := &mocks.MockTaskRepository{}, &mocks.MockExecutionRepository{}
	tasks.GetFunc = func(_ context.Context, id string) (*persistence.Task, error) {
		return missionTask(id, missionPayload), nil
	}
	runs.ListFunc = func(_ context.Context, f persistence.ExecutionFilter) ([]*persistence.Execution, error) {
		sha := published[*f.TaskID]
		if sha == "" {
			return nil, listErr
		}
		return []*persistence.Execution{{}, {WorkflowSnapshot: []byte(`{"steps":{"p":{"type":"system","handler":"forge.open_change_request"}}}`),
			StateSnapshot: []byte(`{"stepResults":{"p":{"state":"opened","cr_url":"https://f.example/1","sha":"` + sha + `"}}}`)}}, listErr
	}
	var stored []byte
	runs.SaveStateSnapshotFunc = func(_ context.Context, _ string, snapshot []byte, _ string, _ []string) error {
		stored = snapshot
		return nil
	}
	e := &Executor{config: &Config{ProjectWorkspacePath: root}, logger: zerolog.Nop(), taskRepo: tasks, execRepo: runs}
	note := func(task *persistence.Task) registry.UnpublishedWork {
		t.Helper()
		e.noteUnpublishedWork(ctx, clone, task, &persistence.Execution{ID: "e", TaskID: task.ID})
		var st struct {
			Work registry.UnpublishedWork `json:"unpublishedWork"`
		}
		require.NoError(t, json.Unmarshal(stored, &st))
		return st.Work
	}

	own := missionTask("task_a", missionPayload)
	require.Equal(t, registry.UnpublishedWork{Commits: 3, Base: "origin/main", Ref: missionWorkRef + "task_a"}, note(own))
	published["task_a"] = made[0]
	require.Equal(t, 2, note(own).Commits, "an earlier run's draft holds the first commit")

	next, parent := missionTask("task_b", missionPayload), "task_a"
	next.ParentTaskID, next.CreationSource = &parent, persistence.TaskCreationSourceCheckpoint
	published["task_a"] = made[1]
	require.Equal(t, 1, note(next).Commits, "the continued task's draft holds two")

	mustGit(t, clone, "git", "update-ref", "refs/remotes/origin/mission/issue-7-x", made[1])
	round := missionTask("task_round", `{"context":{"forge_job":{"kind":"mission","repo":"o/r","number":41,"is_change_request":true,"default_branch":"main","branch":"mission/issue-7-x","head_sha":"`+made[1]+`"}}}`)
	require.Equal(t, registry.UnpublishedWork{Commits: 1, Base: "origin/mission/issue-7-x", Ref: missionWorkRef + "task_round"}, note(round), "the draft's own commits are published")

	// A round's push went through and its comment failed: no run says "updated",
	// but the draft has the commit (design 10.24).
	mustGit(t, clone, "git", "update-ref", "refs/remotes/origin/mission/issue-7-x", made[2])
	require.Zero(t, note(round).Commits)

	// What cannot be counted is said, never passed over.
	require.True(t, note(missionTask("task_gone", missionPayload)).Uncounted, "git fails")
	listErr = errors.New("database is locked")
	require.True(t, note(own).Uncounted, "the earlier runs cannot be read")
}
