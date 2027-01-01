package onboarding

import (
	"context"
	"errors"
	"fmt"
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
	// MayShorten allows a second probe that asks a wide model for vectors of
	// the column's width (GitHub #1191). Only a caller that saves the
	// shortening setting sets it; it is not client input.
	MayShorten bool `json:"-"`
	// Shortening probes with memory.embedding_shorten on, for a check of the
	// running settings: one request, as the daemon sends it. Not client input.
	Shortening bool `json:"-"`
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
	// Shortened is true when the vectors fit only because the request asked
	// for the column's width; the daemon must then ask for it too (#1191).
	Shortened bool `json:"shortened,omitempty"`
	// ColumnWidth is the width the memory column stores, 0 when it has none of
	// its own or was not read: the check then decided nothing about shortening.
	ColumnWidth int `json:"-"`
	// DimensionMatches is true when the declared EmbeddingDimension equals
	// ReturnedDimension. Advisory: a mismatch is the classic cause of
	// pgvector insert failures, but the operator may be intentionally
	// re-declaring (the returned value is authoritative).
	DimensionMatches bool `json:"dimension_matches"`
	// KeywordOnly is true when a valid keyword-only proposal was accepted:
	// memory is on with keyword search, and EmbeddingOK stays false because
	// nothing was probed (GitHub #940).
	KeywordOnly bool `json:"keyword_only,omitempty"`
	// EmbeddingKeySource says which key the probe used: typed, memory (the
	// saved memory key), chat (the saved chat key) or none (GitHub #1182).
	// The setup handlers set it; it never carries a key.
	EmbeddingKeySource string         `json:"embedding_key_source,omitempty"`
	Failures           []CheckFailure `json:"failures,omitempty"`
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
	probe       embedProbe
	timeout     time.Duration
	columnWidth func(context.Context) (int, error)
}

// FailureEmbeddingWidth names the blocking failure for a model whose vectors
// the memory column cannot store. It is not a failed probe: force does not
// pass it (GitHub #1191).
const FailureEmbeddingWidth = "embedding_width_unsupported"

// FailureEmbeddingWidthUnchecked names the advisory for a column whose width
// was not read: the check then says nothing about shortening either.
const FailureEmbeddingWidthUnchecked = "embedding_width_unchecked"

// WithColumnWidth makes Validate refuse a model whose vectors the memory
// column cannot store. width returns 0 when the column has no fixed width.
func (v MemoryValidator) WithColumnWidth(width func(context.Context) (int, error)) MemoryValidator {
	v.columnWidth = width
	return v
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
	bedrock := strings.EqualFold(provider, "bedrock")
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
	if bedrock {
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
	column := 0
	if v.columnWidth != nil {
		var err error
		if column, err = v.columnWidth(probeCtx); err != nil {
			result.Failures = append(result.Failures, CheckFailure{
				Name:        FailureEmbeddingWidthUnchecked,
				Severity:    "advisory",
				Message:     "Whether this model's vectors fit the memory column was not checked: the database did not say how wide the column is.",
				Remediation: "Check that the database is up and is PostgreSQL with pgvector, then test again.",
			})
		}
	}
	result.ColumnWidth = column
	// The declared width is what would be saved, so it must fit whatever the
	// model returns. The exception is a model that may be shortened: an older
	// install saved its own width, and the probe decides what is saved now.
	advice := ""
	if !p.MayShorten && !bedrock {
		advice = memory.ShorteningAdvice(p.EmbeddingModel, column)
	}
	declared := p.EmbeddingDimension
	mayShorten := p.MayShorten && !bedrock && column > 0 && memory.DocumentedShortening(p.EmbeddingModel)
	if mayShorten && declared > column {
		declared = 0
	}
	if refuseWidth(&result, p.EmbeddingModel, declared, column, advice) {
		return result
	}
	// Bedrock's Titan and Cohere models take the width in the request. With
	// none declared, ask for the one the column stores (GitHub #1191).
	ask := declared
	if ask == 0 && (bedrock || p.Shortening) {
		ask = column
	}
	cfg := memory.Config{
		EmbeddingProvider:  provider,
		EmbeddingEndpoint:  p.EmbeddingEndpoint,
		EmbeddingAPIKey:    p.EmbeddingAPIKey,
		EmbeddingModel:     p.EmbeddingModel,
		BedrockRegion:      p.BedrockRegion,
		EmbeddingDimension: ask,
		EmbeddingShorten:   p.Shortening,
	}
	vec, err := v.probe(probeCtx, cfg)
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
		// force passes an outage, not a declared width that does not fit.
		if refuseWidth(&result, p.EmbeddingModel, p.EmbeddingDimension, column, advice) {
			notSettled(&result, column)
		}
		return result
	}

	result.ReturnedDimension = returned
	unsettled := false
	if mayShorten && returned > column {
		cfg.EmbeddingDimension, cfg.EmbeddingShorten = column, true
		result.Shortened, unsettled = v.shortens(probeCtx, cfg)
	}
	if result.Shortened {
		result.Failures = append(result.Failures, CheckFailure{
			Name:        "embedding_shortened",
			Severity:    "advisory",
			Message:     fmt.Sprintf("This model's vectors are shortened from %d to %d.", returned, column),
			Remediation: "Search can be less exact than with the full vectors. The user guide, Memory, \"Choosing an embedding model\", has our test of one Qwen3 model; OpenAI's models were not measured.",
		})
		returned, result.ReturnedDimension = column, column
	}
	if refuseWidth(&result, p.EmbeddingModel, returned, column, advice) {
		if unsettled {
			notSettled(&result, column)
		}
		return result
	}
	result.EmbeddingOK = true
	result.DimensionMatches = p.EmbeddingDimension == returned
	if p.EmbeddingDimension > 0 && !result.DimensionMatches && !result.Shortened {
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

// shortens asks the model for vectors of cfg's dimension. unsettled is true
// when the provider gave no verdict: it was busy, down, silent or refused the
// key. Vectors are never cut here: that would hide a provider that ignores the
// request.
func (v MemoryValidator) shortens(ctx context.Context, cfg memory.Config) (ok, unsettled bool) {
	vec, err := v.probe(ctx, cfg)
	if err == nil {
		return len(vec) == cfg.EmbeddingDimension, false
	}
	var embErr *memory.EmbedError
	if !errors.As(err, &embErr) {
		return false, true
	}
	// A mismatch is a provider that ignores the field; 400 and 422 are one
	// that refuses it.
	settled := embErr.Reason == memory.EmbedReasonDimensionMismatch ||
		embErr.Status == http.StatusBadRequest || embErr.Status == http.StatusUnprocessableEntity
	return false, !settled
}

// notSettled adds to the width refusal just recorded that the provider gave no
// verdict on shortening.
func notSettled(result *MemoryValidationResult, column int) {
	last := &result.Failures[len(result.Failures)-1]
	last.Remediation = fmt.Sprintf("Whether this model can return %d dimensions is not known: the provider did not answer that question. Test again. ", column) + last.Remediation
}

// refuseWidth records the blocking failure when vectors of this width cannot
// be stored, and reports whether it did. advice, when not empty, comes first in
// what to do.
func refuseWidth(result *MemoryValidationResult, model string, width, column int, advice string) bool {
	msg := memory.WidthRefusal(model, width, column)
	if msg == "" {
		return false
	}
	example := ""
	if column == 1024 {
		example = ", such as bge-m3,"
	}
	result.Failures = append(result.Failures, CheckFailure{
		Name:     FailureEmbeddingWidth,
		Severity: "blocking",
		Message:  msg,
		Remediation: advice + fmt.Sprintf("Use a model that returns %d dimensions%s and leave the dimension blank or set it to %d. "+
			"Or keep keyword search only.", column, example, column),
	})
	return true
}
