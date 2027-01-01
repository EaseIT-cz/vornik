package onboarding

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/integrations/dialguard"
)

// ChatConfigProposal is the chat-config input the validator tests
// against the real endpoint. These are PROPOSED credentials — the
// daemon's loaded config is never consulted.
type ChatConfigProposal struct {
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"api_key"`
	Model    string `json:"model"`
}

// KeylessAPIKey stands in for a key the operator left blank: a local model
// server may need none. It is what the check sends and what is saved, so a
// configured model always has a key, and a lost one is still told apart at
// start (GitHub #1036, #1354).
const KeylessAPIKey = "local"

// WithKey is the proposal with a blank key replaced by KeylessAPIKey.
func (p ChatConfigProposal) WithKey() ChatConfigProposal {
	if strings.TrimSpace(p.APIKey) == "" {
		p.APIKey = KeylessAPIKey
	}
	return p
}

// CheckFailure is one structured validation finding with remediation
// text the UI renders inline.
type CheckFailure struct {
	Name        string `json:"name"`
	Severity    string `json:"severity"` // "blocking" | "advisory"
	Message     string `json:"message"`
	Remediation string `json:"remediation"`
}

// ChatValidationResult is the setup-guide chat decision payload shared
// by the UI and the validate/commit API endpoints. PingOK is the
// single blocking signal for commit.
type ChatValidationResult struct {
	EndpointOK   bool             `json:"endpoint_ok"`
	ModelsListed bool             `json:"models_listed"`
	ModelKnown   bool             `json:"model_known"`
	PingOK       bool             `json:"ping_ok"`
	ModelOptions []chat.ModelInfo `json:"model_options,omitempty"`
	Failures     []CheckFailure   `json:"failures,omitempty"`
}

// chatReachable is the minimal client surface Validate needs. The
// production factory returns a *chat.Client; tests return a fake.
type chatReachable interface {
	ListModels(ctx context.Context) ([]chat.ModelInfo, error)
	PingCompletion(ctx context.Context) error
}

// chatClientFactory builds a chatReachable from proposed credentials.
type chatClientFactory func(endpoint, apiKey, model string) chatReachable

// ChatValidatorInterface is the seam the API handlers depend on so
// they can be tested with a stub instead of a real validator.
type ChatValidatorInterface interface {
	Validate(ctx context.Context, p ChatConfigProposal) ChatValidationResult
}

// ChatValidator tests proposed chat credentials against the real
// endpoint. It is a pure function of (proposal, factory behavior).
type ChatValidator struct {
	factory chatClientFactory
	timeout time.Duration
	// answer bounds the model's one-token answer; zero means timeout.
	answer time.Duration
}

// setupProbeTimeout bounds one chat setup probe request.
const setupProbeTimeout = 10 * time.Second

// setupAnswerTimeout bounds a model's first answer: a local server loads the
// model from disk for it (GitHub #1796). setup.js waits longer than this.
const setupAnswerTimeout = 3 * time.Minute

// setupProbeHTTPClient is the client every setup probe dials through
// (GitHub #502; 18-security-and-tenancy.md, "Amendment 2026-10-22 (#502)",
// S3). The endpoint is the caller's: a local or LAN model server is the
// common case, so private and loopback addresses are admitted, while the
// metadata service and the rest of the link-local range are refused, no
// proxy is consulted and no redirect is followed.
func setupProbeHTTPClient(timeout time.Duration) *http.Client {
	return dialguard.DialGuard{AllowPrivate: true}.NoRedirectHTTPClient(timeout)
}

// NewChatValidator returns a validator that builds real *chat.Client
// instances, dialling through setupProbeHTTPClient: 10s for the model list,
// setupAnswerTimeout for the model's answer.
func NewChatValidator() ChatValidator {
	return ChatValidator{
		factory: func(endpoint, apiKey, model string) chatReachable {
			return chat.NewClient(endpoint, apiKey, model,
				chat.WithTimeout(setupAnswerTimeout), chat.WithHTTPClient(setupProbeHTTPClient(setupAnswerTimeout)))
		},
		timeout: setupProbeTimeout,
		answer:  setupAnswerTimeout,
	}
}

// managedProbeGuard is the dial rule of the owner's model-provider probe on a
// managed instance (GitHub #794; security design 18, amendment 2026-11-16,
// P4/F1): managed mode's run-time rule for models. A public address passes, a
// vouched model host may resolve to a private address, and loopback,
// link-local and metadata addresses are refused. Unlike setupProbeHTTPClient
// it never admits every private address.
func managedProbeGuard(modelHosts []string) dialguard.DialGuard {
	return dialguard.DialGuard{PrivateHosts: slices.Clone(modelHosts)}
}

// NewManagedChatValidator returns the validator the owner's model-provider
// page uses: setup's checks, dialling through managedProbeGuard with no
// redirect and no proxy. modelHosts is the running hosting.model_hosts.
func NewManagedChatValidator(modelHosts []string) ChatValidator {
	client := managedProbeGuard(modelHosts).NoRedirectHTTPClient(setupProbeTimeout)
	return ChatValidator{
		factory: func(endpoint, apiKey, model string) chatReachable {
			return chat.NewClient(endpoint, apiKey, model,
				chat.WithTimeout(setupProbeTimeout), chat.WithHTTPClient(client))
		},
		timeout: 10 * time.Second,
	}
}

// NewChatValidatorWithFactory is the test constructor.
func NewChatValidatorWithFactory(fn chatClientFactory, timeout time.Duration) ChatValidator {
	return ChatValidator{factory: fn, timeout: timeout}
}

// ListModels returns the models the proposed endpoint + key can see,
// WITHOUT the invocation (ping) check. It powers the setup form's
// "Fetch models" button so the operator can pick a model from a dropdown
// before committing — they shouldn't have to know the exact model ID by
// heart. Returns an error (not a structured result) so the handler maps
// it to a simple inline message; the authoritative pass/fail gate stays
// with Validate's ping.
func (v ChatValidator) ListModels(ctx context.Context, endpoint, apiKey string) ([]chat.ModelInfo, error) {
	if strings.TrimSpace(endpoint) == "" || strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("endpoint or API key is empty")
	}
	client := v.factory(endpoint, apiKey, "")
	listCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	return client.ListModels(listCtx)
}

// Validate runs the list + ping checks and returns a structured result.
// PingOK is the single blocking signal: ModelKnown is advisory because
// some providers don't list every invocable model.
func (v ChatValidator) Validate(ctx context.Context, p ChatConfigProposal) ChatValidationResult {
	result := ChatValidationResult{}

	if strings.TrimSpace(p.Endpoint) == "" || strings.TrimSpace(p.APIKey) == "" {
		result.Failures = append(result.Failures, CheckFailure{
			Name:        "endpoint_unreachable",
			Severity:    "blocking",
			Message:     "endpoint or API key is empty",
			Remediation: "Enter the chat base URL and API key.",
		})
		return result
	}

	client := v.factory(p.Endpoint, p.APIKey, p.Model)

	// --- List check ---
	listCtx, listCancel := context.WithTimeout(ctx, v.timeout)
	defer listCancel()
	models, err := client.ListModels(listCtx)
	if err != nil {
		if errors.Is(listCtx.Err(), context.DeadlineExceeded) {
			result.Failures = append(result.Failures, CheckFailure{
				Name:        "timeout",
				Severity:    "blocking",
				Message:     "endpoint did not respond within the validation timeout",
				Remediation: "Check network latency or raise the chat timeout.",
			})
			return result
		}
		if isAuthError(err) {
			remediation := "The API key was rejected. Verify the key and that it has access to this endpoint."
			if p.APIKey == KeylessAPIKey {
				remediation = "This service needs an API key. Enter it and try again."
			}
			result.Failures = append(result.Failures, CheckFailure{
				Name:        "key_rejected",
				Severity:    "blocking",
				Message:     err.Error(),
				Remediation: remediation,
			})
		} else {
			result.Failures = append(result.Failures, CheckFailure{
				Name:        "endpoint_unreachable",
				Severity:    "blocking",
				Message:     err.Error(),
				Remediation: "Check the base URL and that the endpoint is reachable from the daemon host.",
			})
		}
		return result
	}
	result.EndpointOK = true
	result.ModelsListed = true
	result.ModelOptions = models
	for _, m := range models {
		if m.ID == p.Model {
			result.ModelKnown = true
			break
		}
	}
	if !result.ModelKnown {
		result.Failures = append(result.Failures, CheckFailure{
			Name:        "model_unknown",
			Severity:    "advisory",
			Message:     "model not present in the endpoint's model list",
			Remediation: "Confirm the model ID spelling or pick from the list. The ping below is the authoritative check.",
		})
	}

	// --- PingCompletion check (the authoritative gate) ---
	if failure := pingCheck(ctx, client, cmp.Or(v.answer, v.timeout)); failure != nil {
		result.Failures = append(result.Failures, *failure)
		return result
	}
	result.PingOK = true
	return result
}

// pingCheck runs the PingCompletion probe and returns a blocking
// CheckFailure on failure, or nil on success.
func pingCheck(ctx context.Context, client chatReachable, timeout time.Duration) *CheckFailure {
	pingCtx, pingCancel := context.WithTimeout(ctx, timeout)
	defer pingCancel()
	if err := client.PingCompletion(pingCtx); err != nil {
		if errors.Is(pingCtx.Err(), context.DeadlineExceeded) {
			return &CheckFailure{
				Name:        "timeout",
				Severity:    "blocking",
				Message:     "the model did not answer in time",
				Remediation: "A model on your own computer is first loaded into memory, which can take minutes: try again, or choose a smaller model. For a provider, check the network.",
			}
		}
		return &CheckFailure{
			Name:        "ping_failed",
			Severity:    "blocking",
			Message:     err.Error(),
			Remediation: "Model is listed but the key can't invoke it. Check billing, quota, and model-access permissions for this key.",
		}
	}
	return nil
}

// isAuthError recognizes 401/403-style rejections from the chat client.
func isAuthError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "401") || strings.Contains(msg, "403") ||
		strings.Contains(strings.ToLower(msg), "unauthorized") ||
		strings.Contains(strings.ToLower(msg), "invalid api key") ||
		strings.Contains(strings.ToLower(msg), "permission")
}
