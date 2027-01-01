package auditredact

import (
	"context"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1691: intent_verdicts stored a tool call's arguments unscanned.

type captureVerdicts struct{ inserted, refined []persistence.IntentVerdict }

func (c *captureVerdicts) Insert(_ context.Context, v *persistence.IntentVerdict) error {
	c.inserted = append(c.inserted, *v)
	return nil
}
func (c *captureVerdicts) UpdateLLMRefinement(_ context.Context, v *persistence.IntentVerdict) error {
	c.refined = append(c.refined, *v)
	return nil
}
func (c *captureVerdicts) ListRecent(context.Context, string, int) ([]*persistence.IntentVerdict, error) {
	return nil, nil
}

func TestIntentVerdicts1691_RedactsArgumentsAndReasoning(t *testing.T) {
	inner, audit := &captureVerdicts{}, &recordingAudit{}
	repo := NewIntentVerdicts(inner, detector(t), audit, nil)
	ctx := context.Background()

	for _, args := range []string{
		`{"note":"key ` + syntheticKey + `","password":"hunter2"}`,
		"not json: " + syntheticKey,
	} {
		v := &persistence.IntentVerdict{ID: "iv", ProjectID: "p", ToolName: "t", ToolArgs: args}
		if err := repo.Insert(ctx, v); err != nil {
			t.Fatal(err)
		}
		stored := inner.inserted[len(inner.inserted)-1].ToolArgs
		if strings.Contains(stored, syntheticKey) || strings.Contains(stored, "hunter2") || !strings.Contains(stored, "[REDACTED") {
			t.Fatalf("stored arguments %q", stored)
		}
		if v.ToolArgs != stored {
			t.Fatalf("the caller must hold what was stored, it holds %q", v.ToolArgs)
		}
	}

	reason := "it sends " + syntheticKey
	v := &persistence.IntentVerdict{ID: "iv", ProjectID: "p", LLMReasoning: &reason}
	if err := repo.UpdateLLMRefinement(ctx, v); err != nil {
		t.Fatal(err)
	}
	if got := *inner.refined[0].LLMReasoning; strings.Contains(got, syntheticKey) {
		t.Fatalf("stored reasoning %q", got)
	}
	if len(audit.events) == 0 {
		t.Fatal("the redaction must be recorded in the redaction audit")
	}
	if err := repo.UpdateLLMRefinement(ctx, &persistence.IntentVerdict{ID: "iv"}); err != nil || inner.refined[1].LLMReasoning != nil {
		t.Fatalf("no reasoning stays no reasoning: %v", err)
	}
}

func TestIntentVerdicts1691_CleanArgumentsStayAsTheyAre(t *testing.T) {
	inner := &captureVerdicts{}
	repo := NewIntentVerdicts(inner, detector(t), nil, nil)
	args := `{ "b": 1.50, "a": "list the <open> issues" }`
	_ = repo.Insert(context.Background(), &persistence.IntentVerdict{ProjectID: "p", ToolArgs: args})
	if inner.inserted[0].ToolArgs != args {
		t.Fatalf("clean arguments changed: %q", inner.inserted[0].ToolArgs)
	}
	if !slices.Contains(SeamStores, StoreIntentVerdicts) {
		t.Fatalf("SeamStores %v must list %q", SeamStores, StoreIntentVerdicts)
	}
}
