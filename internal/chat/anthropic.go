package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// AnthropicClient calls Anthropic's native Messages API with an API key
// (GitHub #1237; llm-caching-design.md, Phase I). Anthropic documents prompt
// caching for this API only, so a key used through the OpenAI-compatible
// client gets none. It shares the request builder and the stream parser with
// ClaudeSubscriptionClient and sends nothing that belongs to a subscription.
type AnthropicClient struct {
	recipientTag // GDPR design §4.24: who receives the prompt
	endpoint     string
	apiKey       string
	model        string
	http         *http.Client
	logger       zerolog.Logger
	metrics      *Metrics
	timeout      time.Duration
	maxTokens    int
	modelCatalog []ModelInfo
}

const (
	// DefaultAnthropicEndpoint is the Messages API host.
	DefaultAnthropicEndpoint = "https://api.anthropic.com"
	// anthropicDefaultMaxTokens is sent when neither the role nor the route
	// sets a cap; the API requires one. Thinking counts toward it and most
	// current models always think, so it is above the subscription's 8192.
	anthropicDefaultMaxTokens = 16000
	// anthropicErrorBodyBytes caps how much of an error answer is read.
	anthropicErrorBodyBytes = 4096
)

// AnthropicEndpoint returns the operator's endpoint override or the default.
func AnthropicEndpoint(endpoint string) string {
	if endpoint == "" {
		return DefaultAnthropicEndpoint
	}
	return endpoint
}

// AnthropicOption configures an AnthropicClient.
type AnthropicOption func(*AnthropicClient)

// WithAnthropicLogger wires a logger.
func WithAnthropicLogger(l zerolog.Logger) AnthropicOption {
	return func(c *AnthropicClient) { c.logger = l }
}

// WithAnthropicTimeout sets the per-call timeout.
func WithAnthropicTimeout(d time.Duration) AnthropicOption {
	return func(c *AnthropicClient) { c.timeout = d }
}

// WithAnthropicMaxTokens sets the route's output cap; 0 means 16000.
func WithAnthropicMaxTokens(n int) AnthropicOption {
	return func(c *AnthropicClient) { c.maxTokens = n }
}

// WithAnthropicModelCatalog supplies what ListModels returns.
func WithAnthropicModelCatalog(models []ModelInfo) AnthropicOption {
	return func(c *AnthropicClient) { c.modelCatalog = models }
}

// NewAnthropicClient builds a client. endpoint is the API's base URL, with or
// without a trailing /v1; empty means Anthropic's own.
func NewAnthropicClient(endpoint, apiKey, model string, opts ...AnthropicOption) *AnthropicClient {
	hc := newChatHTTPClient(0) // the call's context carries the timeout
	hc.Transport = keyCuttingTransport{next: hc.Transport, key: apiKey}
	c := &AnthropicClient{
		endpoint: strings.TrimSuffix(strings.TrimRight(AnthropicEndpoint(endpoint), "/"), "/v1"),
		apiKey:   apiKey,
		model:    model,
		http:     hc,
		logger:   zerolog.Nop(),
		timeout:  DefaultTimeout,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

var _ Provider = (*AnthropicClient)(nil)
var _ ModelOverridable = (*AnthropicClient)(nil)
var _ Pinger = (*AnthropicClient)(nil)

// Model implements Provider.
func (c *AnthropicClient) Model() string { return c.model }

// SetMetrics implements Provider.
func (c *AnthropicClient) SetMetrics(m *Metrics) { c.metrics = m }

// ListModels implements ModelLister from the catalog the daemon supplies.
func (c *AnthropicClient) ListModels(context.Context) ([]ModelInfo, error) {
	return append([]ModelInfo(nil), c.modelCatalog...), nil
}

// WithModel implements ModelOverridable.
func (c *AnthropicClient) WithModel(model string) Provider {
	if c == nil {
		return c
	}
	clone := *c
	clone.model = model
	return &clone
}

// Ping implements Pinger. It checks only that a key is set: a probe may not
// spend tokens.
func (c *AnthropicClient) Ping(context.Context) error {
	if c == nil || c.apiKey == "" {
		return errors.New("anthropic: no API key configured")
	}
	return nil
}

// Complete implements Provider.
func (c *AnthropicClient) Complete(ctx context.Context, messages []Message) (*ChatResponse, error) {
	return c.sent(c.call(ctx, messages, nil, nil))
}

// CompleteWithTools implements Provider.
func (c *AnthropicClient) CompleteWithTools(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	return c.sent(c.call(ctx, messages, tools, nil))
}

// CompleteWithToolsStream implements Provider. onText gets the text so far.
func (c *AnthropicClient) CompleteWithToolsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	return c.sent(c.call(ctx, messages, tools, onText))
}

func (c *AnthropicClient) call(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	if c.model == "" {
		return nil, fmt.Errorf("anthropic: %w", ErrEmptyModel)
	}
	if err := c.Ping(ctx); err != nil {
		return nil, err
	}
	start, status := time.Now(), "error"
	defer func() { recordClaudeCall(c.metrics, c.model, start, status) }()

	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	body, err := claudeRequest{
		model:            c.model,
		maxTokens:        c.maxTokens,
		defaultMaxTokens: anthropicDefaultMaxTokens,
		apiKeyShape:      true,
	}.body(ctx, messages, tools)
	if err != nil {
		return nil, fmt.Errorf("anthropic: build request: %w", err)
	}

	resp, err := retryableHTTPDo(ctx, c.http, func() (*http.Request, error) { return c.newRequest(ctx, body) },
		3, 500*time.Millisecond, c.logger, withRetryOn429(parseClaudeRetryAfterBody))
	if err != nil {
		var rhe *retryableHTTPError
		if errors.As(err, &rhe) {
			return nil, anthropicStatusError(rhe.StatusCode, rhe.Body, rhe.RetryAfter)
		}
		return nil, fmt.Errorf("anthropic: %w: %w", ErrRequestFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		errBody, _ := readAllCapped(resp.Body, anthropicErrorBodyBytes)
		return nil, anthropicStatusError(resp.StatusCode, string(errBody), 0)
	}

	stream := &io.LimitedReader{R: resp.Body, N: maxChatResponseBytes}
	out, err := parseClaudeMessagesSSE(stream, claudeStreamText(ctx, onText))
	if err != nil {
		if strings.Contains(err.Error(), c.apiKey) {
			err = errors.New(cutKey(err.Error(), c.apiKey))
		}
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	if stream.N <= 0 {
		return nil, fmt.Errorf("anthropic: %w: the answer is over %d bytes", ErrInvalidResponse, maxChatResponseBytes)
	}
	if out.Model == "" {
		out.Model = c.model
	}
	unwrapAnswerCall(out, syntheticEmitResultName(ctx))
	recordClaudeTokens(c.metrics, c.model, out)
	status = "ok"
	return out, nil
}

func (c *AnthropicClient) newRequest(ctx context.Context, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "text/event-stream")
	req.Header.Set("user-agent", "vornik")
	req.Header.Set("anthropic-version", claudeAPIVersion)
	req.Header.Set("x-api-key", c.apiKey)
	return req, nil
}

// anthropicStatusError types a refused call, so the health gate and the
// model fallback read its status as they do for the other providers.
func anthropicStatusError(status int, body string, retryAfter time.Duration) error {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &env)
	return fmt.Errorf("anthropic: %w", &GatewayError{Status: status, Message: env.Error.Message, Body: truncateLogString(body, 512), RetryAfter: retryAfter})
}

// keyCuttingTransport cuts the API key out of an error answer before anything
// reads it: the retry helper logs that text and callers return it.
type keyCuttingTransport struct {
	next http.RoundTripper
	key  string
}

func (t keyCuttingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err != nil || resp.StatusCode < 400 {
		return resp, err
	}
	// Read past the cap by a key's length, so a key at the cap is whole.
	body, _ := readAllCapped(resp.Body, int64(anthropicErrorBodyBytes+len(t.key)))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(strings.NewReader(cutKey(string(body), t.key)))
	return resp, nil
}

func cutKey(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[redacted]")
}
