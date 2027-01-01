package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type usageRows []*persistence.TaskLLMUsage

func (u usageRows) List(context.Context, persistence.TaskLLMUsageFilter) ([]*persistence.TaskLLMUsage, error) {
	if u == nil {
		return nil, errors.New("no ledger")
	}
	return u, nil
}

func TestWhoWorked_1306(t *testing.T) {
	at := func(minute int, step, model string) *persistence.TaskLLMUsage {
		return &persistence.TaskLLMUsage{StepID: step, Model: model, RecordedAt: time.Unix(int64(minute*60), 0)}
	}
	wf := &registry.Workflow{Steps: map[string]registry.WorkflowStep{"fix": {}, "review": {IndependentOf: []string{"fix"}}}}
	said, err := WhoWorked(context.Background(), usageRows{ // newest first, as the ledger lists them
		at(5, "describe", "a"), at(4, "review", "b"), at(3, "fix", "a"), at(2, "review", "b"), at(1, "fix", "a"), at(0, "", "c")}, "t", wf)
	require.NoError(t, err)
	require.Equal(t, "a worked (fix, describe). b checked (review).", said)

	said, err = WhoWorked(context.Background(), usageRows{at(1, "fix", "a"), at(2, "fix", "z")}, "t", nil)
	require.NoError(t, err)
	require.Equal(t, "a worked (fix). z worked (fix).", said, "a fallback shows too")

	said, err = WhoWorked(context.Background(), usageRows{}, "t", wf)
	require.NoError(t, err)
	require.Empty(t, said)
	_, err = WhoWorked(context.Background(), usageRows(nil), "t", wf)
	require.Error(t, err)
}
