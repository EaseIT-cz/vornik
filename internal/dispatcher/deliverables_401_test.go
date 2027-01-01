package dispatcher

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// GitHub #401: the assistant is told of the files meant for the person, sends
// one of those when none is named, and still reaches the others by name.
func TestAssistant401_OffersTheNamedFiles(t *testing.T) {
	task := &persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusCompleted}
	rows := []*persistence.Artifact{
		{ID: "a2", Name: "ledger-20261225-ab12.json", ArtifactClass: persistence.ArtifactClassOutput},
		{ID: "a1", Name: "report-20261225-ab12.md", ArtifactClass: persistence.ArtifactClassOutput},
	}
	exec := func(named string) *ToolExecutor {
		snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: []string{named}})
		require.NoError(t, err)
		return newExecutor(
			withTaskRepo(&mocks.MockTaskRepository{GetFunc: func(context.Context, string) (*persistence.Task, error) { return task, nil }}),
			withExecRepo(&mocks.MockExecutionRepository{GetByTaskIDFunc: func(context.Context, string) (*persistence.Execution, error) {
				return &persistence.Execution{WorkflowSnapshot: snapshot}, nil
			}}),
			withArtifactRepo(&mocks.MockArtifactRepository{ListFunc: func(context.Context, persistence.ArtifactFilter) ([]*persistence.Artifact, error) { return rows, nil }}),
		)
	}
	ctx := context.Background()

	te := exec("report.md")
	for _, text := range []string{te.taskArtifactInventory(ctx, "t1", 50), te.formatWaitResult(ctx, task).Content} {
		require.Contains(t, text, "report-20261225-ab12.md")
		require.NotContains(t, text, "ledger")
		require.Contains(t, text, "1 other file was not sent")
	}
	target, refusal := te.resolveSendArtifactTarget(ctx, "t1", "")
	require.Empty(t, refusal)
	require.Equal(t, "a1", target.ID, "not the newer working file")
	target, _ = te.resolveSendArtifactTarget(ctx, "t1", "ledger-20261225-ab12.json")
	require.Equal(t, "a2", target.ID)

	te = exec("other.md")
	target, refusal = te.resolveSendArtifactTarget(ctx, "t1", "")
	require.Nil(t, target)
	require.NotEmpty(t, refusal)
	for _, text := range []string{te.taskArtifactInventory(ctx, "t1", 50), te.formatWaitResult(ctx, task).Content} {
		require.Contains(t, text, "made none of the files")
		require.NotContains(t, text, "names above")
	}
}
