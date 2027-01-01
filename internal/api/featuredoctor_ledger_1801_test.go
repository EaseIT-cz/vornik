package api

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// silent1801 is paid for an answer without text.
type silent1801 struct{ chat.Provider }

func (silent1801) Model() string { return "m" }
func (silent1801) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	resp := &chat.ChatResponse{Model: "served"}
	resp.Usage.PromptTokens, resp.Usage.CompletionTokens = 20, 1
	return resp, nil
}

// GitHub #1801, found at review: the feature doctor's question to a model was in
// no cost record. The row must not make the doctor call the model degenerate:
// its answer is one word by design.
func TestFeatureDoctorProbe1801_IsRecordedAndDoesNotJudgeTheModel(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewTaskLLMUsageRepository(db.DB)
	s := NewServer(WithChatProvider(silent1801{}), WithLLMUsageRepository(repo))
	for range 3 {
		require.False(t, s.featureDeps().Models.Reachable(ctx, "m"), "the answer must be one that cannot be used")
	}
	rows, err := repo.List(ctx, persistence.TaskLLMUsageFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 3)
	require.Equal(t, []any{persistence.TaskLLMUsageSourceModelCheck, "feature_doctor", "", "served", int64(20)},
		[]any{rows[0].Source, rows[0].Role, rows[0].ProjectID, rows[0].Model, rows[0].PromptTokens})

	since := time.Now().Add(-time.Hour)
	medians, err := queryModelHealthTokenMedians(ctx, db.DB, since)
	require.NoError(t, err)
	require.Empty(t, medians, "only checks were made: nothing says how the model answers")
	require.NoError(t, repo.Record(ctx, &persistence.TaskLLMUsage{ID: "w", ProjectID: "p", Role: "coder", Model: "served",
		PromptTokens: 900, CompletionTokens: 400, Iterations: 1, Source: persistence.TaskLLMUsageSourceWorkflowStep, RecordedAt: time.Now().UTC()}))
	medians, err = queryModelHealthTokenMedians(ctx, db.DB, since)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"served": 400}, medians)
}
