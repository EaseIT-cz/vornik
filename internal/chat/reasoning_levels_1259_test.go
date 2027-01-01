package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/smithy-go"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"vornik.io/vornik/internal/config"
)

// GitHub #1259 (reasoning-control design, amendment 2026-12-24): the levels
// xhigh and max, a cap on thinking in tokens, and what each provider kind is
// sent for them. The OpenAI-compatible kinds as the daemon builds them are
// tested in internal/service (reasoning_levels_1259_test.go).

var hi1259 = []Message{{Role: "user", Content: "hi"}}

// ctx1259 is a request context with a level and a cap; "" and 0 set nothing.
func ctx1259(level string, budget int) context.Context {
	return WithReasoningBudget(WithReasoningEffort(context.Background(), level), budget)
}

func resetReasoning1259() {
	resetReasoningRefusals()
	resetReasoningOffAsLow()
	reasoningBudgetRefusals.Clear()
}

// wire1259 is a server that records each request body and answers what
// refuse says (nil = OK).
func wire1259(t *testing.T, ok string, refuse func(body map[string]any) (int, string)) (string, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		bodies = append(bodies, m)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if refuse != nil {
			if status, msg := refuse(m); status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, msg)
				return
			}
		}
		_, _ = io.WriteString(w, ok)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return slices.Clone(bodies) }
}

const okChat1259 = `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`

// sent1259 is the reasoning part of each recorded body.
func sent1259(bodies []map[string]any) []string {
	out := []string{}
	for _, b := range bodies {
		s := "-"
		if e, ok := b["reasoning_effort"]; ok {
			s = fmt.Sprint(e)
		}
		if n, ok := b["reasoning_budget_tokens"]; ok {
			s += fmt.Sprintf("/%v", n)
		}
		out = append(out, s)
	}
	return out
}

func TestReasoning1259_AnHTTPServerGetsTheLevelAndTheCap(t *testing.T) {
	for _, tc := range []struct {
		level  string
		budget int
		want   string
	}{
		{"", 0, "-"}, {"off", 0, "none"}, {"low", 0, "low"}, {"medium", 0, "medium"},
		{"high", 0, "high"}, {"xhigh", 0, "xhigh"}, {"max", 0, "max"},
		{"xhigh", 2048, "xhigh/2048"}, {"low", 512, "low/512"},
		{"", 2048, "-/2048"},   // a cap alone is sent; the engine decides whether it thinks
		{"off", 2048, "none"},  // nothing to cap
		{"bogus", 0, "-"},      // an unknown level never reaches a provider
		{"xhigh", -5, "xhigh"}, // nor does a negative cap
	} {
		for _, stream := range []bool{false, true} {
			resetReasoning1259()
			url, bodies := wire1259(t, okChat1259, nil)
			c := NewClient(url, "k", "m")
			var err error
			if stream {
				_, err = c.CompleteWithToolsStream(ctx1259(tc.level, tc.budget), hi1259, nil, nil)
			} else {
				_, err = c.CompleteWithTools(ctx1259(tc.level, tc.budget), hi1259, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := sent1259(bodies()); !reflect.DeepEqual(got, []string{tc.want}) {
				t.Errorf("level %q cap %d stream %v: sent %v, want %s", tc.level, tc.budget, stream, got, tc.want)
			}
		}
	}
}

// A server that takes some of the levels: the refused one is sent lower, the
// answer is remembered, and no call fails.
func TestReasoning1259_ARefusedLevelIsSentLower(t *testing.T) {
	refusing := func(format string, values ...string) func(map[string]any) (int, string) {
		return func(b map[string]any) (int, string) {
			e, _ := b["reasoning_effort"].(string)
			if !slices.Contains(values, e) {
				return 0, ""
			}
			body := map[string]any{"message": strings.ReplaceAll(format, "%s", e)}
			if strings.HasPrefix(format, "Unsupported value") {
				body["param"] = "reasoning_effort" // OpenAI names the field here, not in the text
			}
			msg, _ := json.Marshal(map[string]any{"error": body})
			return 400, string(msg)
		}
	}
	const (
		llamaCpp = `reasoning_effort "%s" is not supported by the chat template, supported levels: "low", "high"`
		openAI   = `Unsupported value: '%s' is not supported with the 'm' model. Supported values are: 'low', 'medium', and 'high'.`
		ollama   = `invalid reasoning value: "%s" (must be "minimal", "low", "medium", "high" or "none")`
		noValue  = `reasoning_effort: bad value`
	)
	for _, tc := range []struct {
		name, level string
		refuse      func(map[string]any) (int, string)
		want        []string // first call's attempts, then the second call
		applied     ReasoningSupport
	}{
		{"llama.cpp max", "max", refusing(llamaCpp, "xhigh", "max"), []string{"max", "xhigh", "high", "high"}, ReasoningApproximated},
		{"OpenAI xhigh", "xhigh", refusing(openAI, "xhigh"), []string{"xhigh", "high", "high"}, ReasoningApproximated},
		{"Ollama xhigh", "xhigh", refusing(ollama, "xhigh"), []string{"xhigh", "high", "high"}, ReasoningApproximated},
		{"a model without medium", "medium", refusing(llamaCpp, "medium"), []string{"medium", "low", "low"}, ReasoningApproximated},
		{"the value is not quoted: straight to high", "max", refusing(noValue, "xhigh", "max"), []string{"max", "high", "high"}, ReasoningApproximated},
		{"no level is taken", "max", refusing(noValue, "low", "medium", "high", "xhigh", "max"), []string{"max", "high", "medium", "low", "-", "-"}, ReasoningRefused},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stream=%v", tc.name, stream), func(t *testing.T) {
				resetReasoning1259()
				url, bodies := wire1259(t, okChat1259, tc.refuse)
				c := NewClient(url, "k", "m")
				m := NewMetrics(prometheus.NewRegistry())
				c.SetMetrics(m)
				for range 2 {
					var err error
					if stream {
						_, err = c.CompleteWithToolsStream(ctx1259(tc.level, 0), hi1259, nil, nil)
					} else {
						_, err = c.Complete(ctx1259(tc.level, 0), hi1259)
					}
					if err != nil {
						t.Fatalf("a refused level must not fail the call: %v (sent %v)", err, sent1259(bodies()))
					}
				}
				if got := sent1259(bodies()); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("sent %v, want %v", got, tc.want)
				}
				if got := testutil.ToFloat64(m.ReasoningRequests.WithLabelValues("m", tc.level, string(tc.applied))); !stream && got != 2 {
					t.Errorf("applied=%s counted %v times, want 2", tc.applied, got)
				}
			})
		}
	}
}

// unrelatedRefusals1259 are 400s that quote the level and are about something
// else (review of 4529caa3c): each lowered the level for every caller of the
// model until restart. "%s" is the level.
var unrelatedRefusals1259 = map[string]string{
	"a tool schema, named by param": `{"error":{"message":"Invalid schema: enum value '%s' is not supported","param":"tools[0].function.parameters","code":"invalid_value"}}`,
	"a tool about reasoning":        `{"error":{"message":"tool reasoning_effort: enum value '%s' is not supported","param":"tools[0].function.parameters"}}`,
	"an image detail, no param":     `{"error":{"message":"Unsupported value: '%s' is not supported for image detail"}}`,
	"a tool with no schema":         `{"error":{"message":"tool \"%s\" has no schema","param":"tools"}}`,
}

func TestReasoning1259_AnotherBadRequestIsReturned(t *testing.T) {
	for name, body := range unrelatedRefusals1259 {
		for _, level := range []string{"high", "xhigh"} {
			for _, stream := range []bool{false, true} {
				resetReasoning1259()
				url, bodies := wire1259(t, okChat1259, func(map[string]any) (int, string) {
					return 400, strings.ReplaceAll(body, "%s", level)
				})
				c := NewClient(url, "k", "m")
				var err error
				if stream {
					_, err = c.CompleteWithToolsStream(ctx1259(level, 1024), hi1259, nil, nil)
				} else {
					_, err = c.Complete(ctx1259(level, 1024), hi1259)
				}
				if err == nil || len(bodies()) != 1 {
					t.Errorf("%s, %s stream=%v: err %v after %d calls, want the 400 after one", name, level, stream, err, len(bodies()))
				}
				if got := reasoningLevelToSend(c.endpoint, "m", level); got != level {
					t.Errorf("%s, %s stream=%v: later calls get %q", name, level, stream, got)
				}
			}
		}
	}
}

// Long error bodies (review of 9cff18da0): GatewayError.Body is cut at 512
// bytes for the log, so a refusal read from it alone missed a late field name
// and lost error.param. A string code is what OpenAI sends.
func longRefusals1259(size int) map[string]struct{ body, want string } {
	pad := strings.Repeat("x ", size/2)
	return map[string]struct{ body, want string }{
		"the refusal comes late":            {`{"error":{"message":"` + pad + `reasoning_effort 'high' is not supported"}}`, "medium"},
		"the refusal comes late, with code": {`{"error":{"message":"` + pad + `reasoning_effort 'high' is not supported","code":"unsupported_value"}}`, "medium"},
		"the param comes late":              {`{"error":{"message":"'high' is not supported ` + pad + `","param":"reasoning_effort"}}`, "medium"},
		"a tool schema":                     {`{"error":{"message":"tool set_effort: enum value 'high' is not supported ` + pad + `","param":"tools[0].function.parameters"}}`, "high"},
	}
}

func TestReasoning1259_ALongErrorIsReadWhole(t *testing.T) {
	for _, size := range []int{600, 6000} {
		for name, tc := range longRefusals1259(size) {
			for _, stream := range []bool{false, true} {
				resetReasoning1259()
				url, _ := wire1259(t, okChat1259, func(b map[string]any) (int, string) {
					if b["reasoning_effort"] == "high" {
						return 400, tc.body
					}
					return 0, ""
				})
				c := NewClient(url, "k", "m")
				var err error
				if stream {
					_, err = c.CompleteWithToolsStream(ctx1259("high", 0), hi1259, nil, nil)
				} else {
					_, err = c.Complete(ctx1259("high", 0), hi1259)
				}
				if (err != nil) != (tc.want == "high") {
					t.Errorf("%s, %d bytes, stream=%v: err %.120v", name, size, stream, err)
				}
				if got := reasoningLevelToSend(c.endpoint, "m", "high"); got != tc.want {
					t.Errorf("%s, %d bytes, stream=%v: later calls get %q, want %q", name, size, stream, got, tc.want)
				}
			}
		}
	}
}

// A strict server that does not know the cap: dropped, remembered, retried.
func TestReasoning1259_ARefusedCapIsDropped(t *testing.T) {
	for _, tc := range []struct {
		status int
		msg    string
	}{
		{400, `{"error":{"message":"Unrecognized request argument supplied","param":"reasoning_budget_tokens"}}`},
		{422, `{"detail":[{"type":"extra_forbidden","loc":["body","reasoning_budget_tokens"],"msg":"Extra inputs are not permitted"}]}`},
	} {
		for _, stream := range []bool{false, true} {
			resetReasoning1259()
			url, bodies := wire1259(t, okChat1259, func(b map[string]any) (int, string) {
				if _, has := b["reasoning_budget_tokens"]; has {
					return tc.status, tc.msg
				}
				return 0, ""
			})
			c := NewClient(url, "k", "m")
			for range 2 {
				var err error
				if stream {
					_, err = c.CompleteWithToolsStream(ctx1259("xhigh", 2048), hi1259, nil, nil)
				} else {
					_, err = c.Complete(ctx1259("xhigh", 2048), hi1259)
				}
				if err != nil {
					t.Fatalf("%d stream=%v: %v", tc.status, stream, err)
				}
			}
			if got, want := sent1259(bodies()), []string{"xhigh/2048", "xhigh", "xhigh"}; !reflect.DeepEqual(got, want) {
				t.Errorf("%d stream=%v: sent %v, want %v", tc.status, stream, got, want)
			}
		}
	}
}

func claudeBody1259(ctx context.Context, t *testing.T, model string, maxTokens int, opts ...ClaudeSubscriptionOption) string {
	t.Helper()
	c := NewClaudeSubscriptionClient(model, append(opts, WithClaudeSubscriptionMaxTokens(maxTokens))...)
	raw, err := c.buildRequestBodyCtx(ctx, hi1259, nil, claudeAccountInfo{}, "s")
	if err != nil {
		t.Fatal(err)
	}
	return claudeReasoning1259(t, raw)
}

// claudeReasoning1259 is a Messages body's reasoning part: "budget N",
// "adaptive", "effort L", or "-".
func claudeReasoning1259(t *testing.T, raw []byte) string {
	t.Helper()
	var b struct {
		Thinking *struct {
			Type   string `json:"type"`
			Budget int    `json:"budget_tokens"`
		} `json:"thinking"`
		OutputConfig *struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	var parts []string
	if b.Thinking != nil {
		if b.Thinking.Type == "enabled" {
			parts = append(parts, fmt.Sprintf("budget %d", b.Thinking.Budget))
		} else {
			parts = append(parts, b.Thinking.Type)
		}
	}
	if b.OutputConfig != nil {
		parts = append(parts, "effort "+b.OutputConfig.Effort)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func TestReasoning1259_ClaudeSubscription(t *testing.T) {
	for _, tc := range []struct {
		model, level string
		cap, max     int
		want         string
	}{
		// Models that take a thinking budget.
		{"claude-sonnet-4-6", "", 0, 100000, "-"},
		{"claude-sonnet-4-6", "off", 2048, 100000, "-"},
		{"claude-sonnet-4-6", "low", 0, 100000, "budget 1024"},
		{"claude-sonnet-4-6", "medium", 0, 100000, "budget 4096"},
		{"claude-sonnet-4-6", "high", 0, 100000, "budget 16384"},
		{"claude-sonnet-4-6", "xhigh", 0, 100000, "budget 32768"},
		{"claude-sonnet-4-6", "max", 0, 100000, "budget 32768"},
		{"claude-sonnet-4-6", "xhigh", 0, 16384, "budget 8192"},     // half of max_tokens
		{"claude-sonnet-4-6", "xhigh", 2048, 100000, "budget 2048"}, // the cap
		{"claude-sonnet-4-6", "low", 9000, 100000, "budget 1024"},   // a cap never raises it
		{"claude-sonnet-4-6", "high", 500, 100000, "-"},             // under Anthropic's minimum: no thinking
		{"claude-haiku-4-5-20251001", "max", 0, 100000, "budget 32768"},
		// Current models refuse a budget with HTTP 400: effort.
		{"claude-opus-5-6", "", 0, 100000, "-"},
		{"claude-opus-5-6", "off", 0, 100000, "effort low"},
		{"claude-opus-5-6", "low", 0, 100000, "effort low"},
		{"claude-opus-5-6", "medium", 0, 100000, "effort medium"},
		{"claude-opus-5-6", "high", 0, 100000, "effort high"},
		{"claude-opus-5-6", "xhigh", 2048, 100000, "effort xhigh"}, // and no cap
		{"claude-opus-5-6", "max", 0, 100000, "effort max"},
		// Opus 4.7 and 4.8 do not think unless asked (Anthropic's thinking
		// configuration page, 2026-12-24): effort alone left them not thinking.
		{"claude-opus-4-7", "", 0, 100000, "-"},
		{"claude-opus-4-7", "off", 0, 100000, "effort low"},
		{"claude-opus-4-7", "low", 0, 100000, "adaptive effort low"},
		{"claude-opus-4-7", "max", 2048, 100000, "adaptive effort max"},
		{"claude-opus-4-8", "off", 0, 100000, "effort low"},
		{"claude-opus-4-8", "high", 0, 100000, "adaptive effort high"},
	} {
		if got := claudeBody1259(ctx1259(tc.level, tc.cap), t, tc.model, tc.max); got != tc.want {
			t.Errorf("%s %q cap %d max %d: %s, want %s", tc.model, tc.level, tc.cap, tc.max, got, tc.want)
		}
	}
	// With no level, a cap lowers the route's thinking_budget and never turns
	// thinking on.
	for budget, want := range map[int]string{2048: "budget 2048", 9000: "budget 8192"} {
		if got := claudeBody1259(ctx1259("", budget), t, "claude-sonnet-4-6", 16384, WithClaudeSubscriptionThinkingBudget(8192)); got != want {
			t.Errorf("route budget 8192, cap %d: %s, want %s", budget, got, want)
		}
	}
}

// A capped route budget is what max_tokens must clear, not the uncapped one:
// the request's own max_tokens was dropped for the route's.
func TestReasoning1259_TheCapComesBeforeTheRouteBudgetCheck(t *testing.T) {
	for budget, want := range map[int]float64{0: 16384, 2048: 4000} {
		c := NewClaudeSubscriptionClient("claude-sonnet-4-6", WithClaudeSubscriptionMaxTokens(16384), WithClaudeSubscriptionThinkingBudget(8192))
		raw, err := c.buildRequestBodyCtx(WithRequestMaxTokens(ctx1259("", budget), 4000), hi1259, nil, claudeAccountInfo{}, "s")
		if err != nil {
			t.Fatal(err)
		}
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		if b["max_tokens"] != want {
			t.Errorf("cap %d: max_tokens %v, want %v", budget, b["max_tokens"], want)
		}
	}
}

func TestReasoning1259_AnthropicKey(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	for _, tc := range []struct{ model, level, want string }{
		{"claude-opus-5-6", "xhigh", "effort xhigh"}, {"claude-opus-5-6", "max", "effort max"},
		{"claude-opus-4-7", "xhigh", "adaptive effort xhigh"}, {"claude-opus-4-8", "max", "adaptive effort max"},
		{"claude-opus-4-7", "off", "effort low"}, {"claude-opus-4-6", "off", "effort low"}, {"claude-opus-5-6", "off", "effort low"},
		{"claude-opus-4-6", "xhigh", "adaptive effort high"}, {"claude-opus-4-6", "max", "adaptive effort max"},
		{"claude-sonnet-4-6", "xhigh", "adaptive effort high"}, {"claude-sonnet-4-6", "max", "adaptive effort max"},
		{"claude-opus-4-5-20251101", "xhigh", "effort high"}, {"claude-opus-4-5-20251101", "max", "effort high"},
		{"claude-haiku-4-5", "max", "-"}, {"claude-sonnet-4-5", "high", "-"},
		{"claude-opus-4-1", "high", "-"}, {"claude-sonnet-4-20250514", "high", "-"},
	} {
		// The cap has no field here: no thinking budget is ever sent.
		if _, err := NewAnthropicClient(base, key1237, tc.model).Complete(ctx1259(tc.level, 2048), hi1259); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(*sent)
		if got := claudeReasoning1259(t, raw); got != tc.want {
			t.Errorf("%s %q: %s, want %s", tc.model, tc.level, got, tc.want)
		}
	}
}

func TestReasoning1259_CodexSubscription(t *testing.T) {
	const okSSE = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
	auth := writeCodexAuth(t, t.TempDir(), "chatgpt", codexAuthToken{
		IDToken:      buildCodexJWT(t, "acct-1", time.Now().Add(time.Hour)),
		AccessToken:  buildCodexJWT(t, "acct-1", time.Now().Add(time.Hour)),
		RefreshToken: "rt", AccountID: "acct-1",
	})
	refuse := func(values ...string) func(map[string]any) (int, string) {
		return func(b map[string]any) (int, string) {
			r, _ := b["reasoning"].(map[string]any)
			if e, _ := r["effort"].(string); slices.Contains(values, e) {
				return 400, `{"error":{"message":"Unsupported value: '` + e + `' is not supported with this model. Supported values are: 'low', 'medium', and 'high'.","param":"reasoning.effort","code":"unsupported_value"}}`
			}
			return 0, ""
		}
	}
	for _, tc := range []struct {
		route, level string
		refuse       func(map[string]any) (int, string)
		want         []string
	}{
		{"", "", nil, []string{"-"}},
		{"", "off", nil, []string{"low"}}, {"", "low", nil, []string{"low"}}, {"", "medium", nil, []string{"medium"}},
		{"", "high", nil, []string{"high"}}, {"", "xhigh", nil, []string{"xhigh"}}, {"low", "max", nil, []string{"max"}},
		{"", "max", refuse("xhigh", "max"), []string{"max", "xhigh", "high"}},
		{"xhigh", "", refuse("xhigh"), []string{"xhigh", "high"}}, // the route's own level too
	} {
		resetReasoning1259()
		url, bodies := wire1259(t, okSSE, tc.refuse)
		c := NewCodexSubscriptionClient("gpt-6-luna", WithCodexSubscriptionAuthPath(auth), WithCodexSubscriptionEffortLevel(tc.route))
		c.responsesURL = url
		if _, err := c.Complete(ctx1259(tc.level, 2048), hi1259); err != nil {
			t.Fatalf("route %q level %q: %v", tc.route, tc.level, err)
		}
		got := []string{}
		for _, b := range bodies() {
			r, _ := b["reasoning"].(map[string]any)
			e, _ := r["effort"].(string)
			if e == "" {
				e = "-"
			}
			got = append(got, e)
			if raw, _ := json.Marshal(b); strings.Contains(string(raw), "2048") {
				t.Errorf("Codex has no cap field, and got one: %s", raw)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("route %q level %q: sent %v, want %v", tc.route, tc.level, got, tc.want)
		}
	}
}

func TestReasoning1259_CodexReturnsAnotherBadRequest(t *testing.T) {
	auth := writeCodexAuth(t, t.TempDir(), "chatgpt", codexAuthToken{
		IDToken:      buildCodexJWT(t, "acct-1", time.Now().Add(time.Hour)),
		AccessToken:  buildCodexJWT(t, "acct-1", time.Now().Add(time.Hour)),
		RefreshToken: "rt", AccountID: "acct-1",
	})
	bodies1259 := map[string]string{"names the field in the text only": `{"error":{"message":"reasoning.effort in tool '%s' is unknown","param":"tools[0]"}}`}
	for name, body := range unrelatedRefusals1259 {
		bodies1259[name] = body
	}
	bodies1259["a long tool schema"] = longRefusals1259(6000)["a tool schema"].body
	for name, body := range bodies1259 {
		resetReasoning1259()
		url, bodies := wire1259(t, "", func(map[string]any) (int, string) { return 400, strings.ReplaceAll(body, "%s", "high") })
		c := NewCodexSubscriptionClient("gpt-6-luna", WithCodexSubscriptionAuthPath(auth))
		c.responsesURL = url
		if _, err := c.Complete(ctx1259("high", 0), hi1259); err == nil || len(bodies()) != 1 {
			t.Errorf("%s: err %v after %d calls, want the 400 after one", name, err, len(bodies()))
		}
		if got := reasoningLevelToSend(url, "gpt-6-luna", "high"); got != "high" {
			t.Errorf("%s: later calls get %q", name, got)
		}
	}
}

// levelRefusingBedrock refuses the given reasoning_effort values as Bedrock's
// GLM did the value none.
type levelRefusingBedrock struct {
	refuse []string
	sent   []string
}

func (c *levelRefusingBedrock) answer(doc interface{ MarshalSmithyDocument() ([]byte, error) }) error {
	effort := effortOf(doc)
	c.sent = append(c.sent, effort)
	if slices.Contains(c.refuse, effort) {
		return &smithy.GenericAPIError{Code: "ValidationException", Message: strings.ReplaceAll(bedrockNoneRefusal, "'none'", "'"+effort+"'")}
	}
	return errors.New("stop here: accepted")
}

func (c *levelRefusingBedrock) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	if in.AdditionalModelRequestFields == nil {
		return nil, c.answer(nil)
	}
	return nil, c.answer(in.AdditionalModelRequestFields)
}

func (c *levelRefusingBedrock) ConverseStream(_ context.Context, in *bedrockruntime.ConverseStreamInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error) {
	if in.AdditionalModelRequestFields == nil {
		return nil, c.answer(nil)
	}
	return nil, c.answer(in.AdditionalModelRequestFields)
}

func TestReasoning1259_Bedrock(t *testing.T) {
	for _, tc := range []struct {
		level  string
		refuse []string
		want   []string // two calls
	}{
		{"", nil, []string{"", ""}},
		{"off", nil, []string{"none", "none"}}, {"low", nil, []string{"low", "low"}},
		{"medium", nil, []string{"medium", "medium"}}, {"high", nil, []string{"high", "high"}},
		{"xhigh", nil, []string{"xhigh", "xhigh"}}, {"max", nil, []string{"max", "max"}},
		{"max", []string{"max"}, []string{"max", "xhigh", "xhigh"}},
		{"xhigh", []string{"medium", "xhigh"}, []string{"xhigh", "high", "high"}},
	} {
		for _, stream := range []bool{false, true} {
			resetReasoning1259()
			fake := &levelRefusingBedrock{refuse: tc.refuse}
			p := &BedrockProvider{model: "zai.glm-5.4", region: "eu-central-1", client: fake}
			for range 2 {
				ctx := ctx1259(tc.level, 2048)
				var err error
				if stream {
					// The stream call alone: CompleteWithToolsStream answers a
					// failed stream with a plain call, which this fake would fail too.
					conv := &bedrockruntime.ConverseInput{}
					applyReasoningEffort(ctx, conv)
					_, err = p.converseStreamWithReasoning(ctx, &bedrockruntime.ConverseStreamInput{AdditionalModelRequestFields: conv.AdditionalModelRequestFields})
				} else {
					_, err = p.Complete(ctx, hi1259)
				}
				if err == nil || !strings.Contains(err.Error(), "stop here: accepted") {
					t.Fatalf("%q: %v", tc.level, err)
				}
			}
			if !reflect.DeepEqual(fake.sent, tc.want) {
				t.Errorf("%q refusing %v stream=%v: sent %q, want %q", tc.level, tc.refuse, stream, fake.sent, tc.want)
			}
		}
	}
}

func TestReasoning1259_ClaudeCLI(t *testing.T) {
	for level, want := range map[string]string{"": "route", "off": "low", "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh", "max": "max"} {
		if got := cliEffort(ctx1259(level, 2048), "route"); got != want {
			t.Errorf("%q: %q, want %q", level, got, want)
		}
	}
}

// Every kind answers every level the configuration accepts, and says what it
// does with a cap.
func TestReasoning1259_TheTableIsComplete(t *testing.T) {
	examined := 0
	for _, kind := range append(slices.Clone(registeredKinds), config.EndpointKind("box")) {
		for _, level := range config.ReasoningLevels {
			if s, ok := ReasoningSupportFor(kind, level); !ok || s == "" {
				t.Errorf("%s says nothing about %s", kind, level)
			}
			examined++
		}
		if s, ok := ReasoningBudgetSupportFor(kind); !ok || s == "" {
			t.Errorf("%s says nothing about the cap", kind)
		}
	}
	if want := 11 * 6; examined != want {
		t.Fatalf("examined %d, want %d", examined, want)
	}
	for _, level := range []string{"xhigh", "max"} {
		if s, _ := ReasoningSupportFor("vertex", level); s != ReasoningApproximated {
			t.Errorf("vertex %s = %s, want approximated", level, s)
		}
	}
	for kind, want := range map[string]ReasoningSupport{
		"http": ReasoningSent, "openrouter": ReasoningUnsupported, "ollama_cloud": ReasoningUnsupported,
		"vertex": ReasoningUnsupported, "bedrock": ReasoningUnsupported, "claude-subscription": ReasoningApproximated,
		"anthropic": ReasoningUnsupported, "codex-subscription": ReasoningUnsupported,
		"claude-cli": ReasoningUnsupported, "codex-cli": ReasoningUnsupported,
	} {
		if got, _ := ReasoningBudgetSupportFor(kind); got != want {
			t.Errorf("%s cap = %s, want %s", kind, got, want)
		}
	}
}
