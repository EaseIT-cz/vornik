package onboarding

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/memory"
)

// MemoryConfigProposal is the memory/RAG input the validator tests against
// the real embedding endpoint. Like ChatConfigProposal these are PROPOSED
// values — the daemon's loaded config is never consulted.
type MemoryConfigProposal struct {
	Enabled            bool   `json:"enabled"`
	EmbeddingProvider  string `json:"embedding_provider"`
	EmbeddingEndpoint  string `json:"embedding_endpoint"`
	EmbeddingAPIKey    string `json:"embedding_api_key"`
	EmbeddingModel     string `json:"embedding_model"`
	BedrockRegion      string `json:"bedrock_region"`
	EmbeddingDimension int    `json:"embedding_dimension"`
	// KeywordOnly turns memory on with keyword search and no embedding
	// endpoint (GitHub #940); it contradicts any embedding field.
	KeywordOnly bool `json:"keyword_only"`
}

// MemoryValidationResult is the setup-guide memory decision payload shared
// by the UI and the memory validate/commit endpoints. EmbeddingOK is the
// single blocking signal for commit when memory is enabled.
type MemoryValidationResult struct {
	// Skipped is true when the proposal disables memory: there is
	// nothing to probe and commit is always allowed.
	Skipped bool `json:"skipped"`
	// EmbeddingOK is true when the endpoint returned a non-empty vector
	// for the probe text — the authoritative reachability gate.
	EmbeddingOK bool `json:"embedding_ok"`
	// ReturnedDimension is the length of the vector the endpoint actually
	// produced, 0 when the probe failed. The UI offers it as the value to
	// store so the operator doesn't have to know the model's dimension.
	ReturnedDimension int `json:"returned_dimension"`
	// DimensionMatches is true when the declared EmbeddingDimension equals
	// ReturnedDimension. Advisory: a mismatch is the classic cause of
	// pgvector insert failures, but the operator may be intentionally
	// re-declaring (the returned value is authoritative).
	DimensionMatches bool `json:"dimension_matches"`
	// KeywordOnly is true when a valid keyword-only proposal was accepted:
	// memory is on with keyword search, and EmbeddingOK stays false because
	// nothing was probed (GitHub #940).
	KeywordOnly bool           `json:"keyword_only,omitempty"`
	Failures    []CheckFailure `json:"failures,omitempty"`
}

// embedProbe returns the first embedding vector for a fixed probe string,
// or an error. The production factory wraps memory.NewEmbedder; tests inject
// a fake.
type embedProbe func(ctx context.Context, cfg memory.Config) ([]float32, error)

// MemoryValidatorInterface is the seam the API handlers depend on so they
// can be tested with a stub instead of a real validator.
type MemoryValidatorInterface interface {
	Validate(ctx context.Context, p MemoryConfigProposal) MemoryValidationResult
}

// MemoryValidator tests proposed memory/embedding config against the real
// embedding endpoint.
type MemoryValidator struct {
	probe   embedProbe
	timeout time.Duration
}

// NewMemoryValidator returns a validator that probes the real embedding
// endpoint via memory.NewEmbedder with a 15s timeout.
func NewMemoryValidator() MemoryValidator {
	return memoryValidatorWithClient(setupProbeHTTPClient(15 * time.Second))
}

// NewManagedMemoryValidator probes embeddings through managedProbeGuard, with
// no redirect, as the chat validator does; the owner cannot probe the
// instance's private network (GitHub #807). modelHosts is the running
// hosting.model_hosts.
func NewManagedMemoryValidator(modelHosts []string) MemoryValidator {
	return memoryValidatorWithClient(managedProbeGuard(modelHosts).NoRedirectHTTPClient(15 * time.Second))
}

func memoryValidatorWithClient(client *http.Client) MemoryValidator {
	return MemoryValidator{
		probe: func(ctx context.Context, cfg memory.Config) ([]float32, error) {
			emb := memory.NewEmbedder(cfg)
			emb.SetHTTPClient(client)
			// Billed to infrastructure, not to a project: a reachability probe
			// has no tenant to charge. Recorded rather than skipped — "too small
			// to bill" is the judgement that left embedding spend invisible.
			vecs, err := emb.Embed(ctx,
				memory.EmbedScope{CallSite: memory.EmbedCallSiteInfraProbe},
				[]string{"vornik embedding reachability probe"})
			if err != nil {
				return nil, err
			}
			if len(vecs) == 0 || len(vecs[0]) == 0 {
				return nil, errors.New("embedding endpoint returned no vector")
			}
			return vecs[0], nil
		},
		timeout: 15 * time.Second,
	}
}

// NewMemoryValidatorWithProbe is the test constructor.
func NewMemoryValidatorWithProbe(p embedProbe, timeout time.Duration) MemoryValidator {
	return MemoryValidator{probe: p, timeout: timeout}
}

// Validate probes the embedding endpoint and returns a structured result.
// When the proposal disables memory it short-circuits to Skipped — there is
// nothing to validate and commit will simply persist memory.enabled=false.
func (v MemoryValidator) Validate(ctx context.Context, p MemoryConfigProposal) MemoryValidationResult {
	if !p.Enabled {
		return MemoryValidationResult{Skipped: true}
	}

	result := MemoryValidationResult{}
	provider := strings.TrimSpace(p.EmbeddingProvider)
	if p.KeywordOnly {
		// Keyword-only memory (GitHub #940): nothing to probe. Any embedding
		// field contradicts the choice and is refused, even under force.
		// The key and the dimension count too: a key would be written to
		// secrets/memory.env with no config key naming it (review 1d65 F1).
		if provider != "" || strings.TrimSpace(p.EmbeddingEndpoint) != "" ||
			strings.TrimSpace(p.EmbeddingModel) != "" || strings.TrimSpace(p.BedrockRegion) != "" ||
			strings.TrimSpace(p.EmbeddingAPIKey) != "" || p.EmbeddingDimension != 0 {
			result.Failures = append(result.Failures, CheckFailure{
				Name:        "keyword_only_with_embedding",
				Severity:    "blocking",
				Message:     "keyword_only was asked for together with an embedding endpoint, model or region",
				Remediation: "Choose one: keyword_only for keyword search with no embedding endpoint, or the embedding fields for semantic recall.",
			})
			return result
		}
		result.KeywordOnly = true
		result.Failures = append(result.Failures, CheckFailure{
			Name:        "keyword_only",
			Severity:    "advisory",
			Message:     "Memory is on with keyword search: recall matches words, not meaning.",
			Remediation: "Add an embedding endpoint later for semantic recall.",
		})
		return result
	}
	if strings.EqualFold(provider, "bedrock") {
		if strings.TrimSpace(p.BedrockRegion) == "" || strings.TrimSpace(p.EmbeddingModel) == "" {
			result.Failures = append(result.Failures, CheckFailure{
				Name:        "embedding_incomplete",
				Severity:    "blocking",
				Message:     "bedrock region or model is empty",
				Remediation: "Enter the Bedrock region and embedding model, or disable memory.",
			})
			return result
		}
	} else if strings.TrimSpace(p.EmbeddingEndpoint) == "" || strings.TrimSpace(p.EmbeddingModel) == "" {
		result.Failures = append(result.Failures, CheckFailure{
			Name:        "embedding_incomplete",
			Severity:    "blocking",
			Message:     "embedding endpoint or model is empty",
			Remediation: "Enter the embedding base URL and model, or disable memory.",
		})
		return result
	}

	probeCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	vec, err := v.probe(probeCtx, memory.Config{
		EmbeddingProvider:  provider,
		EmbeddingEndpoint:  p.EmbeddingEndpoint,
		EmbeddingAPIKey:    p.EmbeddingAPIKey,
		EmbeddingModel:     p.EmbeddingModel,
		BedrockRegion:      p.BedrockRegion,
		EmbeddingDimension: p.EmbeddingDimension,
	})
	// GitHub #369 item 5 (outcome-quality §S8.10): the real embedder now names
	// its cause. A dimension mismatch means the endpoint answered — it is the
	// advisory below, not an outage — and an HTTP 401/403 is a rejected key.
	// Through the old (nil, nil) both read as "unreachable".
	returned := len(vec)
	var embErr *memory.EmbedError
	if errors.As(err, &embErr) && embErr.Reason == memory.EmbedReasonDimensionMismatch {
		returned, err = embErr.Got, nil
	}
	if err != nil {
		name := "embedding_unreachable"
		remediation := "Check the embedding base URL and that it is reachable from the daemon host."
		rejected := embErr != nil && (embErr.Status == http.StatusUnauthorized || embErr.Status == http.StatusForbidden)
		if rejected || isAuthError(err) {
			name = "embedding_key_rejected"
			remediation = "The embedding API key was rejected. Verify the key has access to this endpoint."
		} else if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			name = "timeout"
			remediation = "Check network latency or the embedding endpoint's responsiveness."
		}
		result.Failures = append(result.Failures, CheckFailure{
			Name:        name,
			Severity:    "blocking",
			Message:     err.Error(),
			Remediation: remediation,
		})
		return result
	}

	result.EmbeddingOK = true
	result.ReturnedDimension = returned
	result.DimensionMatches = p.EmbeddingDimension == returned
	if p.EmbeddingDimension > 0 && !result.DimensionMatches {
		result.Failures = append(result.Failures, CheckFailure{
			Name:     "dimension_mismatch",
			Severity: "advisory",
			Message: "declared embedding_dimension does not match the vector the model returned " +
				"(declared vs returned differ)",
			Remediation: "Use the returned dimension — a mismatch is the classic cause of pgvector insert failures.",
		})
	}
	return result
}
