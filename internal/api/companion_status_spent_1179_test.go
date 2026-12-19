package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1179 (issue datapoints design §4): status reports the recorded cost
// of a task's own steps to the key that started it, and to no other key of
// the project (status is project-scoped, so the gate is the creator).

type stepSpendStub struct {
	persistence.TaskLLMUsageRepository
	steps []persistence.StepSpend
}

func (s stepSpendStub) TaskCostBreakdown(context.Context, string) ([]persistence.StepSpend, error) {
	return s.steps, nil
}

func TestCompanionStatus_SpentUSDOnlyForTheKeyThatStartedIt_1179(t *testing.T) {
	srv, keyRepo, taskRepo := newCompanionMCPServer(t)
	srv.llmUsageRepo = stepSpendStub{steps: []persistence.StepSpend{{CostUSD: 0.12345}, {CostUSD: 0.5}}}
	raw, key := seedCompanionKey(t, keyRepo, "alpha", nil)
	other := "akey-someone-else"
	taskRepo.GetFunc = func(_ context.Context, id string) (*persistence.Task, error) {
		creator := &key.ID
		if id == "task_other" {
			creator = &other // another key of the same project started it
		}
		return &persistence.Task{ID: id, ProjectID: "alpha", Status: persistence.TaskStatusCompleted,
			CreatedAt: time.Now(), CreatedByAPIKeyID: creator}, nil
	}
	read := func(taskID string) map[string]any {
		text, isErr := cmcpCallTool(t, srv, raw, "status", map[string]any{"task_id": taskID})
		require.False(t, isErr, text)
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &out))
		return out
	}
	require.InDelta(t, 0.6235, read("task_mine")["spent_usd"], 1e-9, "the creator sees the sum of the task's steps")
	_, has := read("task_other")["spent_usd"]
	require.False(t, has, "another key of the project must not see the creator's spend")

	srv.llmUsageRepo = nil
	_, has = read("task_mine")["spent_usd"]
	require.False(t, has, "without the ledger the field is absent, never zero")
}
