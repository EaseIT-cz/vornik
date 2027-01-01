package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunStepPromptSuite pins the contract of the content-addressed step-prompt
// store on both backends (step-prompt persistence design §4, §6): Save is
// idempotent and Get round-trips bytes exactly. What the sweep keeps and removes
// is in RunRunTables1450Suite and RunStepPromptGrace1475Suite.
func RunStepPromptSuite(t *testing.T, prompts persistence.StepPromptRepository, outcomes persistence.ExecutionStepOutcomeRepository) {
	t.Helper()
	t.Run("MissContract", func(t *testing.T) {
		AssertMissRepo(t, "StepPromptRepository.Get", prompts.Get)
	})
	t.Run("SaveIsIdempotent_GetRoundTrips", func(t *testing.T) { stepPromptSaveGet(t, prompts) })
	t.Run("OutcomeRowCarriesTheHashes", func(t *testing.T) { stepPromptOutcomeRoundTrip(t, outcomes) })
}

func stepPromptSaveGet(t *testing.T, prompts persistence.StepPromptRepository) {
	t.Helper()
	ctx := context.Background()
	{
		body := "You are interacting with an AI system.\n  indented — with 'quotes' and ünïcode " + uniqueID("salt")
		hash, err := prompts.Save(ctx, persistence.StepPromptSystem, body)
		if err != nil {
			t.Fatalf("Save: %v", err)
		}
		if hash != persistence.HashStepPrompt(body) {
			t.Fatalf("Save returned %q, want the sha256 of the stored bytes", hash)
		}
		again, err := prompts.Save(ctx, persistence.StepPromptSystem, body)
		if err != nil || again != hash {
			t.Fatalf("Save (second, same bytes) = %q, %v; want the same hash and no error", again, err)
		}
		got, err := prompts.Get(ctx, hash)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Body != body || got.Part != persistence.StepPromptSystem || got.Hash != hash {
			t.Fatalf("Get round-trip lost something: %+v", got)
		}
		if _, err := prompts.Get(ctx, uniqueID("absent")); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("Get(absent) = %v, want ErrNotFound", err)
		}
	}
}

func stepPromptOutcomeRoundTrip(t *testing.T, outcomes persistence.ExecutionStepOutcomeRepository) {
	t.Helper()
	ctx := context.Background()
	{
		exec := uniqueID("exec")
		o := &persistence.ExecutionStepOutcome{
			ID: uniqueID("out"), ProjectID: "p", TaskID: uniqueID("task"), ExecutionID: exec,
			StepID: "write", Role: "writer", Model: "m", Outcome: "ok", RecordedAt: time.Now().UTC(),
			PromptHashes: persistence.StepPromptHashes{System: "s1", User: "u1", Tools: "t1", Input: "i1", Result: "r1"},
		}
		if err := outcomes.Record(ctx, o); err != nil {
			t.Fatalf("Record: %v", err)
		}
		rows, err := outcomes.List(ctx, persistence.ExecutionStepOutcomeFilter{ExecutionID: &exec, PageSize: 10})
		if err != nil || len(rows) != 1 {
			t.Fatalf("List: %v (%d rows)", err, len(rows))
		}
		if rows[0].PromptHashes != o.PromptHashes {
			t.Fatalf("hashes round-trip: got %+v want %+v", rows[0].PromptHashes, o.PromptHashes)
		}
	}
}
