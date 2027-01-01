package executor

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// paidDistillLLM answers with 100 tokens, and the task's context ends meanwhile.
type paidDistillLLM struct {
	fakeDistillLLM
	leave context.CancelFunc
}

func (f paidDistillLLM) Complete(ctx context.Context, m []chat.Message) (*chat.ChatResponse, error) {
	resp, err := f.fakeDistillLLM.Complete(ctx, m)
	resp.Usage.PromptTokens = 100
	f.leave()
	return resp, err
}

// GitHub #1795, found at review: most tasks teach nothing, and those calls are
// paid all the same.
func TestMaybeDistillSkill_NothingToKeepIsRecorded(t *testing.T) {
	for _, answer := range []string{`{"skip":true}`, `not JSON`} {
		ctx, cancel := context.WithCancel(context.Background())
		repo := sqlite.NewTaskLLMUsageRepository(sqlitetest.Memory(t).DB)
		e := &Executor{skillRepo: newDistillSkillRepo(t), logger: zerolog.Nop()}
		WithSkillDistiller(paidDistillLLM{fakeDistillLLM{content: answer}, cancel},
			llmspend.New(repo, nil, persistence.TaskLLMUsageSourceSkillDistiller, "skill_distiller",
				llmspend.WithRecipients(func(string) string { return "local" })))(e)
		ordinaryDistill(e)
		e.maybeDistillSkill(ctx, &persistence.Task{ID: "t", ProjectID: "p1", Payload: []byte(`{"prompt":"x"}`)}, "r")
		rows, err := repo.List(context.Background(), persistence.TaskLLMUsageFilter{})
		require.NoError(t, err)
		require.Len(t, rows, 1, answer)
		require.Equal(t, []any{"p1", "t", int64(100)}, []any{rows[0].ProjectID, *rows[0].TaskID, rows[0].PromptTokens})
	}
}
