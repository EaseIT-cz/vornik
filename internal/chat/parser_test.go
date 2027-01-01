package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"vornik.io/vornik/internal/persistence"
)

func TestExecuteAction_UnknownAction(t *testing.T) {
	action := Action{Type: "unknown_action"}
	result, err := ExecuteAction(context.Background(), action, nil, nil, nil)
	assert.Error(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, result.Message, "Unknown action")
}

func TestActionConstants(t *testing.T) {
	// Verify action constants are defined correctly
	assert.Equal(t, "list_tasks", ActionListTasks)
	assert.Equal(t, "create_task", ActionCreateTask)
	assert.Equal(t, "cancel_task", ActionCancelTask)
	assert.Equal(t, "retry_task", ActionRetryTask)
	assert.Equal(t, "get_status", ActionGetStatus)
}

func TestAction_Struct(t *testing.T) {
	action := Action{
		Type:    "create_task",
		Project: "test-project",
		TaskID:  "task-123",
		Status:  "running",
		Type_:   "shell",
		Input: map[string]interface{}{
			"command": "echo test",
		},
	}

	assert.Equal(t, "create_task", action.Type)
	assert.Equal(t, "test-project", action.Project)
	assert.Equal(t, "task-123", action.TaskID)
	assert.Equal(t, "running", action.Status)
	assert.Equal(t, "shell", action.Type_)
	assert.NotNil(t, action.Input)
}

func TestActionResult_Struct(t *testing.T) {
	result := ActionResult{
		Success: true,
		Message: "Task created successfully",
		Data:    &persistence.Task{ID: "task-123"},
	}

	assert.True(t, result.Success)
	assert.Equal(t, "Task created successfully", result.Message)
	assert.NotNil(t, result.Data)
}
