package onboarding

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
)

func column1024(context.Context) (int, error) { return 1024, nil }

// validateWidth validates p against a provider that honours a requested
// dimension when honours is set, and otherwise returns native.
func validateWidth(p MemoryConfigProposal, native int, honours bool, column func(context.Context) (int, error)) (MemoryValidationResult, []int) {
	var asked []int
	v := NewMemoryValidatorWithProbe(func(_ context.Context, cfg memory.Config) ([]float32, error) {
		asked = append(asked, cfg.EmbeddingDimension)
		if honours && cfg.EmbeddingDimension > 0 {
			return make([]float32, cfg.EmbeddingDimension), nil
		}
		if cfg.EmbeddingDimension > 0 && cfg.EmbeddingDimension != native {
			return nil, &memory.EmbedError{Reason: memory.EmbedReasonDimensionMismatch, Got: native, Want: cfg.EmbeddingDimension}
		}
		return make([]float32, native), nil
	}, time.Second).WithColumnWidth(column)
	return v.Validate(context.Background(), p), asked
}

func widthFailure(res MemoryValidationResult) string {
	for _, f := range res.Failures {
		if f.Name == FailureEmbeddingWidth && f.Severity == "blocking" {
			return f.Message + " " + f.Remediation
		}
	}
	return ""
}

// GitHub #1191 (production, 2026-12-20): setup accepted a 4096-dimension
// model, recorded 4096, and the database then refused every write.
func TestMemoryValidator1191_RefusesAWidthTheColumnCannotStore(t *testing.T) {
	http := MemoryConfigProposal{Enabled: true, EmbeddingEndpoint: "http://e/v1", EmbeddingModel: "wide"}
	for name, tc := range map[string]struct {
		declared, native int
		probes           int
	}{
		"4096 returned, none declared": {0, 4096, 1},
		"2048 returned, none declared": {0, 2048, 1},
		"768 returned, none declared":  {0, 768, 1},
		"4096 returned, 1024 declared": {1024, 4096, 1},
		// The saved value would not fit, whatever the model returns.
		"1536 declared": {1536, 1024, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := http
			p.EmbeddingDimension = tc.declared
			res, asked := validateWidth(p, tc.native, false, column1024)
			msg := widthFailure(res)
			if res.EmbeddingOK || !strings.Contains(msg, `"wide"`) || !strings.Contains(msg, "1024") {
				t.Fatalf("not refused with the model and the limit: %+v", res)
			}
			if len(asked) != tc.probes {
				t.Fatalf("probes = %d, want %d", len(asked), tc.probes)
			}
		})
	}
	if res, _ := validateWidth(http, 1024, false, column1024); !res.EmbeddingOK || len(res.Failures) != 0 {
		t.Fatalf("a 1024-dimension model must pass: %+v", res)
	}
}

// Bedrock takes a dimension in the request (Titan "dimensions", Cohere
// "output_dimension"). With none declared, setup asks for the column's width,
// so a model whose own default is 1536 still fits.
func TestMemoryValidator1191_AsksBedrockForTheColumnWidth(t *testing.T) {
	res, asked := validateWidth(MemoryConfigProposal{
		Enabled: true, EmbeddingProvider: "bedrock", BedrockRegion: "eu-central-1", EmbeddingModel: "cohere.embed-v4:0",
	}, 1536, true, column1024)
	if !res.EmbeddingOK || res.ReturnedDimension != 1024 || len(asked) != 1 || asked[0] != 1024 {
		t.Fatalf("asked for %v, result %+v; want one probe at 1024 that passes", asked, res)
	}
}

// Not examined is said, never reported as a fit.
func TestMemoryValidator1191_SaysWhenTheColumnWasNotRead(t *testing.T) {
	res, _ := validateWidth(MemoryConfigProposal{Enabled: true, EmbeddingEndpoint: "http://e/v1", EmbeddingModel: "m"}, 4096, false,
		func(context.Context) (int, error) { return 0, errors.New("down") })
	if !res.EmbeddingOK || len(res.Failures) != 1 || res.Failures[0].Name != "embedding_width_unchecked" || res.Failures[0].Severity != "advisory" {
		t.Fatalf("want the unchecked advisory: %+v", res)
	}
}
