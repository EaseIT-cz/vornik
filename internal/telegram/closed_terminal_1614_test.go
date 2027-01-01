package telegram

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// Issue #1614: a CLOSED child is not an active descendant. Treating
// it as one made triggerFollowup transfer the followup to work the
// operator closed, instead of resuming on the parent.
func TestFindActiveDescendant_ClosedChildReturnsEmpty(t *testing.T) {
	tr := &mocks.MockTaskRepository{
		GetChildrenFunc: func(_ context.Context, parentID string) ([]*persistence.Task, error) {
			if parentID != "parent-1" {
				return nil, nil
			}
			return []*persistence.Task{{ID: "child-1", Status: persistence.TaskStatusClosed}}, nil
		},
	}
	b := &Bot{taskRepo: tr}
	assert.Equal(t, "", b.findActiveDescendant("parent-1"),
		"a closed child must not surface as the active descendant")
}

// Issue #1614 (files_240.go): taskFileList also called the no-CLOSED
// isTerminalTaskStatus. A CLOSED task whose workflow named a file it
// never made must say "made no files" and show the missing-file note —
// a closed task will not gain files, so "has no files yet" is wrong.
func TestTaskFileList_ClosedTaskSaysMadeNoFiles(t *testing.T) {
	snap := `{"workflowId":"wf","entrypoint":"s","deliverables":["report.md"],"steps":{"s":{"type":"agent","role":"r","onSuccess":"done"}}}`
	b := &Bot{
		taskRepo: &mocks.MockTaskRepository{},
		execRepo: &mocks.MockExecutionRepository{GetByTaskIDFunc: func(_ context.Context, _ string) (*persistence.Execution, error) {
			return &persistence.Execution{WorkflowSnapshot: []byte(snap)}, nil
		}},
		artifactRepo: &mocks.MockArtifactRepository{ListFunc: func(_ context.Context, _ persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
			return nil, nil
		}},
	}
	task := &persistence.Task{ID: "t1", ProjectID: "family", Status: persistence.TaskStatusClosed}
	got, shown := b.taskFileList(context.Background(), task)
	require.Equal(t, 0, len(shown))
	assert.True(t, strings.Contains(got, "This task made no files."),
		"closed task text = %q", got)
	assert.True(t, strings.Contains(got, "Task t1 made none of the files its workflow sends."),
		"closed task should show the missing-file note, text = %q", got)
}
