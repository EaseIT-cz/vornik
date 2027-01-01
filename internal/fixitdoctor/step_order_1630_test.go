package fixitdoctor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1630 (production, 2026-12-29, task_20261229104105_11e6877496cfb00b):
// a format rule refused two runs of the first model, then the backup model used
// up its output limit. The store lists the newest step first and the doctor
// numbered them so, so the model called the refusals "later" and proposed to
// raise the output limit, which would have fixed nothing.
//
// Found at: production. Regression test at: integration, over the real store.
// What a model answers cannot be fixed in a test; what it is told can.
func TestStepsAreToldInTheOrderTheyRan1630(t *testing.T) {
	ctx := context.Background()
	repo := sqlite.NewExecutionStepOutcomeRepository(sqlitetest.Memory(t).DB)
	at := time.Now().UTC().Add(-time.Hour)
	for i, s := range []struct{ step, class string }{
		{"review", "verify_claims_failed"}, {"review_shape_retry", "verify_claims_failed"}, {"review_model_fallback", "output_cap"},
	} {
		require.NoError(t, repo.Record(ctx, &persistence.ExecutionStepOutcome{ID: "o-" + s.step, ProjectID: "p", TaskID: "t", ExecutionID: "e",
			StepID: s.step, Role: "reviewer", Outcome: "failed", ErrorClass: s.class, RecordedAt: at.Add(time.Duration(i) * time.Minute)}))
	}
	a := &Assembler{
		Tasks:        &fakeTaskRepo{tasks: map[string]*persistence.Task{"t": {ID: "t", ProjectID: "p", LastErrorClass: strPtr(persistence.TaskFailureClassOutputCap)}}},
		Executions:   &fakeExecutionRepo{byTask: map[string]*persistence.Execution{"t": {ID: "e", TaskID: "t"}}},
		StepOutcomes: repo,
	}
	bundle, err := a.Assemble(ctx, FailureRef{Kind: FailureKindFailedTask, ID: "t"})
	require.NoError(t, err)

	for name, text := range map[string]string{"prompt": BuildSystemPrompt(bundle, "enterprise", ""), "opening": BuildOpeningSummary(bundle)} {
		require.Contains(t, text, "Step 1 step id: review\n", name)
		require.Contains(t, text, "Step 2 step id: review_shape_retry\n", name)
		require.Contains(t, text, "Step 3 step id: review_model_fallback\n", name)
		require.Contains(t, text, "Error class of the last failure: ", name)
		require.Contains(t, text, "Likely cause of the last failure: ", name)
	}
	prompt := BuildSystemPrompt(bundle, "enterprise", "")
	rules, _, found := strings.Cut(prompt, "## Grounding")
	require.True(t, found)
	require.Contains(t, rules, "oldest first")
	require.Contains(t, rules, "_model_fallback")

	a.StepOutcomeLimit = 2
	bundle, err = a.Assemble(ctx, FailureRef{Kind: FailureKindFailedTask, ID: "t"})
	require.NoError(t, err)
	require.Len(t, bundle.FailedTask.StepOutcomes, 2)
	require.Equal(t, "review_shape_retry", bundle.FailedTask.StepOutcomes[0].StepID.Value, "the limit keeps the newest steps")
}
