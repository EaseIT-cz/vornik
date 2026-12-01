package onboarding

// #940: the setup API refused memory without an embedder
// (embedding_incomplete, blocking). keyword_only makes it a choice.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#940).

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
)

func TestMemoryValidator940_KeywordOnlyIsNotBlocking(t *testing.T) {
	probed := false
	v := NewMemoryValidatorWithProbe(func(context.Context, memory.Config) ([]float32, error) {
		probed = true
		return nil, nil
	}, time.Second)

	res := v.Validate(context.Background(), MemoryConfigProposal{Enabled: true, KeywordOnly: true})
	for _, f := range res.Failures {
		if f.Severity == "blocking" {
			t.Fatalf("keyword-only memory was refused: %+v", res.Failures)
		}
	}
	if !res.KeywordOnly || !hasFailure940(res, "keyword_only", "advisory") {
		t.Errorf("keyword-only memory carries no keyword_only advisory: %+v", res)
	}
	if probed {
		t.Error("keyword-only memory probed an embedding endpoint")
	}
	if res.EmbeddingOK {
		t.Error("EmbeddingOK means an endpoint answered with a vector; keyword-only must not set it")
	}

	for name, p := range map[string]MemoryConfigProposal{
		"an endpoint": {Enabled: true, KeywordOnly: true, EmbeddingEndpoint: "http://e/v1"},
		"an API key":  {Enabled: true, KeywordOnly: true, EmbeddingAPIKey: "k"},
		"a dimension": {Enabled: true, KeywordOnly: true, EmbeddingDimension: 768},
		"a region":    {Enabled: true, KeywordOnly: true, BedrockRegion: "eu-central-1"},
	} {
		if res := v.Validate(context.Background(), p); !hasFailure940(res, "keyword_only_with_embedding", "blocking") {
			t.Errorf("keyword_only with %s was not refused: %+v", name, res.Failures)
		}
	}
}

func hasFailure940(res MemoryValidationResult, name, severity string) bool {
	for _, f := range res.Failures {
		if f.Name == name && f.Severity == severity {
			return true
		}
	}
	return false
}
