package registry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1268: which ended tasks carry their terminal's message.
func TestEndMessage_1268(t *testing.T) {
	snapshot, err := json.Marshal(&Workflow{ID: "wf", Entrypoint: "a",
		Steps: map[string]WorkflowStep{"a": {Type: "agent", OnSuccess: "done", OnFail: "partial"}},
		Terminals: map[string]WorkflowTerminal{
			"done":    {Status: "COMPLETED"},
			"partial": {Status: "COMPLETED", Recovery: true, Message: " something is missing\n"},
			"failed":  {Status: "FAILED", Message: "it failed"},
		}})
	require.NoError(t, err)
	at := func(step string, status persistence.ExecutionStatus) *persistence.Execution {
		return &persistence.Execution{Status: status, CurrentStepID: &step, WorkflowSnapshot: snapshot}
	}
	const done, failed = persistence.ExecutionStatusCompleted, persistence.ExecutionStatusFailed
	noSnapshot := at("partial", done)
	noSnapshot.WorkflowSnapshot = nil
	badSnapshot := at("partial", done)
	badSnapshot.WorkflowSnapshot = []byte("{not json")

	for _, tc := range []struct {
		name string
		task persistence.TaskStatus
		exec *persistence.Execution
		want string
	}{
		{"a completed end with a message", persistence.TaskStatusCompleted, at("partial", done), "something is missing"},
		{"closed after it completed", persistence.TaskStatusClosed, at("partial", done), "something is missing"},
		{"a completed end without one", persistence.TaskStatusCompleted, at("done", done), ""},
		{"a failed end is the task's error already", persistence.TaskStatusFailed, at("failed", failed), ""},
		{"closed after it failed", persistence.TaskStatusClosed, at("failed", failed), ""},
		{"a lead closed the task on a step", persistence.TaskStatusCompleted, at("a", done), ""},
		{"re-queued since", persistence.TaskStatusQueued, at("partial", done), ""},
		{"cancelled while it finished", persistence.TaskStatusCancelled, at("partial", done), ""},
		{"no snapshot", persistence.TaskStatusCompleted, noSnapshot, ""},
		{"a broken snapshot", persistence.TaskStatusCompleted, badSnapshot, ""},
		{"no current step", persistence.TaskStatusCompleted, &persistence.Execution{Status: done, WorkflowSnapshot: snapshot}, ""},
		{"no run", persistence.TaskStatusCompleted, nil, ""},
	} {
		require.Equal(t, tc.want, EndMessage(&persistence.Task{Status: tc.task}, tc.exec), tc.name)
	}
	require.Empty(t, EndMessage(nil, at("partial", done)))
}
