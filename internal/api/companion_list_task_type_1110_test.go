package api

// GitHub #1110 (LLD 21, Amendment 2026-12-15): a broker client that lost
// delegate's answer finds its task by task_type. The filtered list is scoped
// to the calling key (any project), has no date window, asks the repository
// for 1001 rows and keeps the newest 1000, and says so in its envelope.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

type list1110Out struct {
	Project   *string `json:"project"`
	Scope     string  `json:"scope"`
	Truncated *bool   `json:"truncated"`
	Total     int     `json:"total"`
	Tasks     []struct {
		TaskID   string  `json:"task_id"`
		TaskType *string `json:"task_type"`
	} `json:"tasks"`
}

func companionTask1110(id, payload string, at time.Time) *persistence.Task {
	return &persistence.Task{ID: id, ProjectID: "alpha", Status: persistence.TaskStatusCompleted,
		CreatedAt: at, CreationSource: persistence.TaskCreationSourceCompanion, Payload: []byte(payload)}
}

func TestCompanionList1110_TaskTypeFilterIsScopedToTheKey(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	raw, key := seedCompanionKey(t, keyRepo, "alpha", nil)
	var seen persistence.TaskFilter
	old := time.Now().Add(-90 * 24 * time.Hour) // outside the unfiltered 14-day window
	taskRepo.ListFunc = func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
		seen = f
		return []*persistence.Task{companionTask1110("t-run-7", `{"taskType":"run-7"}`, old)}, nil
	}
	text, isErr := cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": "run-7", "status": "completed", "limit": 5})
	require.False(t, isErr, "list: %s", text)

	require.NotNil(t, seen.CreatedByAPIKeyID)
	assert.Equal(t, key.ID, *seen.CreatedByAPIKeyID, "scoped to the calling key")
	require.NotNil(t, seen.CreationSource)
	assert.Equal(t, persistence.TaskCreationSourceCompanion, *seen.CreationSource)
	require.NotNil(t, seen.TaskType)
	assert.Equal(t, "run-7", *seen.TaskType)
	assert.Nil(t, seen.ProjectID, "no project constraint: the key spans projects")
	assert.Empty(t, seen.ProjectIDs)
	assert.Equal(t, companionListTaskTypeMax+1, seen.PageSize, "asks for one row past the cap; limit is ignored")
	require.NotNil(t, seen.Status)
	assert.Equal(t, persistence.TaskStatusCompleted, *seen.Status, "status is part of the query")

	var out list1110Out
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Nil(t, out.Project, "project is null on the key-scoped answer")
	assert.Equal(t, "key", out.Scope)
	require.NotNil(t, out.Truncated)
	assert.False(t, *out.Truncated)
	require.Len(t, out.Tasks, 1, "an old task is still found: no date window")
	assert.Equal(t, "t-run-7", out.Tasks[0].TaskID)
	require.NotNil(t, out.Tasks[0].TaskType)
	assert.Equal(t, "run-7", *out.Tasks[0].TaskType)
}

func TestCompanionList1110_EmptyAndTruncated(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)

	taskRepo.ListFunc = func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil }
	text, isErr := cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": "never-used"})
	require.False(t, isErr, "list: %s", text)
	var out list1110Out
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Empty(t, out.Tasks, "an unused task_type answers an empty list")
	require.NotNil(t, out.Truncated)
	assert.False(t, *out.Truncated)

	now := time.Now()
	for _, n := range []int{companionListTaskTypeMax, companionListTaskTypeMax + 1} {
		rows := make([]*persistence.Task, n)
		for i := range rows { // newest first, as the repository returns them
			rows[i] = companionTask1110(fmt.Sprintf("t-%04d", i), `{"taskType":"busy"}`, now.Add(-time.Duration(i)*time.Second))
		}
		taskRepo.ListFunc = func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return rows, nil }
		text, isErr = cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": "busy"})
		require.False(t, isErr, "list: %s", text)
		out = list1110Out{}
		require.NoError(t, json.Unmarshal([]byte(text), &out))
		require.Len(t, out.Tasks, companionListTaskTypeMax, "%d matches", n)
		assert.Equal(t, n > companionListTaskTypeMax, *out.Truncated, "%d matches", n)
		assert.Equal(t, "t-0000", out.Tasks[0].TaskID, "the newest is kept")
		assert.Equal(t, fmt.Sprintf("t-%04d", companionListTaskTypeMax-1), out.Tasks[len(out.Tasks)-1].TaskID, "the oldest past the cap is the one left out")
		assert.Equal(t, companionListTaskTypeMax, out.Total)
	}
}

func TestCompanionList1110_Refusals(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	called := false
	taskRepo.ListFunc = func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
		called = true
		return nil, nil
	}
	text, isErr := cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": strings.Repeat("x", 201)})
	require.True(t, isErr)
	assert.Contains(t, text, "task_type is longer than 200 characters")
	text, isErr = cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": "run-7", "project": "alpha"})
	require.True(t, isErr)
	assert.Contains(t, text, "drop project")
	assert.False(t, called, "a refusal reads no task row")
}

func TestCompanionList1110_UnfilteredRowsCarryTaskType(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	now := time.Now()
	taskRepo.ListFunc = func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
		return []*persistence.Task{
			companionTask1110("typed", `{"taskType":"research"}`, now),
			companionTask1110("untyped", `{}`, now),
			companionTask1110("numeric", `{"taskType":5}`, now),
			companionTask1110("broken", `{not json`, now),
		}, nil
	}
	text, isErr := cmcpCallTool(t, srv, raw, "list", map[string]any{})
	require.False(t, isErr, "list: %s", text)
	var out list1110Out
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.NotNil(t, out.Project)
	assert.Equal(t, "alpha", *out.Project, "the unfiltered envelope keeps the project")
	assert.Empty(t, out.Scope, "the unfiltered envelope has no scope")
	assert.Nil(t, out.Truncated, "the unfiltered envelope has no truncated")
	require.Len(t, out.Tasks, 4)
	require.NotNil(t, out.Tasks[0].TaskType)
	assert.Equal(t, "research", *out.Tasks[0].TaskType)
	for _, r := range out.Tasks[1:] {
		assert.Nil(t, r.TaskType, "%s: no string taskType renders null", r.TaskID)
	}
}

// GitHub #1150 A1a-F1a (found at review, the 2026.12.4 audit): the schema's
// maxLength counts characters, the handler counted bytes, so a 200-character
// task_type of two-byte letters was refused though the schema admits it.
// The schema also says limit is ignored with task_type (A1a-F9).
func TestCompanionList1150_TaskTypeLengthIsCharacters(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	taskRepo.ListFunc = func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil }
	text, isErr := cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": strings.Repeat("é", 200)})
	require.False(t, isErr, "200 characters (400 bytes) are within the schema's maxLength: %s", text)
	text, isErr = cmcpCallTool(t, srv, raw, "list", map[string]any{"task_type": strings.Repeat("é", 201)})
	require.True(t, isErr)
	assert.Contains(t, text, "longer than 200 characters")

	for _, tool := range companionToolDefs() {
		if tool.Name == "list" {
			limit := tool.InputSchema["properties"].(map[string]any)["limit"].(map[string]any)
			assert.Contains(t, limit["description"], "ignored with task_type")
		}
	}
}
