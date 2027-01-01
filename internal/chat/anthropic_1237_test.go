package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
)

// GitHub #1237: an Anthropic API key reaches the native Messages API, where
// prompt caching works, without anything that belongs to the subscription.

const key1237 = "sk-ant-api03-test-key-1237"

// anthropicServer answers every request with status and body, and records
// what it was sent.
func anthropicServer(t *testing.T, status int, body string) (url string, header *http.Header, uri *string, sent *map[string]any) {
	t.Helper()
	header, uri, sent = &http.Header{}, new(string), &map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*header, *uri = r.Header.Clone(), r.Method+" "+r.URL.RequestURI()
		*sent = map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(sent); err != nil {
			t.Errorf("request body: %v", err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, header, uri, sent
}

func autoCache1237() context.Context {
	return WithRequestCacheStrategy(context.Background(), &CacheStrategy{Mode: CacheModeAuto})
}

func TestAnthropic1237_TheRequestCarriesTheKeyAndNothingOfTheSubscription(t *testing.T) {
	// The subscription's own override must not redirect an API key.
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	base, header, uri, sent := anthropicServer(t, 200, claudeSSE1237)
	for _, endpoint := range []string{base, base + "/", base + "/v1", base + "/v1/"} {
		c := NewAnthropicClient(endpoint, key1237, "claude-opus-5-6")
		if _, err := c.Complete(context.Background(), []Message{{Role: "system", Content: "role"}, {Role: "user", Content: "hi"}}); err != nil {
			t.Fatal(err)
		}
		if *uri != "POST /v1/messages" {
			t.Errorf("endpoint %q: sent %q, want POST /v1/messages", endpoint, *uri)
		}
	}
	for name, want := range map[string]string{
		"X-Api-Key":         key1237,
		"Anthropic-Version": "2023-06-01",
		"Content-Type":      "application/json",
		"User-Agent":        "vornik",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for name := range *header {
		l := strings.ToLower(name)
		if l == "authorization" || l == "anthropic-beta" || l == "x-app" ||
			strings.HasPrefix(l, "x-claude-code") || strings.HasPrefix(l, "x-stainless") || strings.HasPrefix(l, "anthropic-dangerous") {
			t.Errorf("subscription header sent: %s", name)
		}
	}
	body, _ := json.Marshal(*sent)
	if strings.Contains(string(body), "Claude Code") {
		t.Errorf("the identity prompt was sent: %s", body)
	}
	if _, ok := (*sent)["metadata"]; ok {
		t.Error("metadata was sent; it holds subscription account data")
	}
	if sys := (*sent)["system"].([]any); len(sys) != 1 || sys[0].(map[string]any)["text"] != "role" {
		t.Errorf("system = %v, want the caller's prompt alone", sys)
	}
}

func TestAnthropic1237_NoSystemPromptSendsNoSystemField(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	if _, err := NewAnthropicClient(base, key1237, "claude-opus-5-6").Complete(autoCache1237(), []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if v, ok := (*sent)["system"]; ok {
		t.Errorf("system = %v, want none", v)
	}
}

func TestAnthropic1237_AutoModeMarksTheSystemPromptAndTheConversation(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	c := NewAnthropicClient(base, key1237, "claude-opus-5-6")
	if _, err := c.CompleteWithTools(autoCache1237(), conversation1234(1), []Tool{{}}); err != nil {
		t.Fatal(err)
	}
	marked := func(block any) bool { return block.(map[string]any)["cache_control"] != nil }
	system := (*sent)["system"].([]any)
	if !marked(system[len(system)-1]) {
		t.Error("the system prompt is not marked")
	}
	msgs := (*sent)["messages"].([]any)
	last := func(i int) any {
		content := msgs[i].(map[string]any)["content"].([]any)
		return content[len(content)-1]
	}
	if len(msgs) != 3 || !marked(last(0)) || !marked(last(2)) {
		t.Errorf("the conversation is not marked at its last two user messages: %v", msgs)
	}
	// Without a cache mode nothing is marked.
	if _, err := c.CompleteWithTools(context.Background(), conversation1234(1), []Tool{{}}); err != nil {
		t.Fatal(err)
	}
	if body, _ := json.Marshal(*sent); strings.Contains(string(body), "cache_control") {
		t.Errorf("marked with caching off: %s", body)
	}
}

func TestAnthropic1237_AToolCallGoesOutAndItsResultComesBack(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, "event: message_start\n"+
		`data: {"type":"message_start","message":{"id":"m","model":"claude-opus-5-6","usage":{"input_tokens":1,"output_tokens":0}}}`+"\n\n"+
		"event: content_block_start\n"+
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"file_read","input":{}}}`+"\n\n"+
		"event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.md\"}"}}`+"\n\n"+
		"event: content_block_stop\n"+
		`data: {"type":"content_block_stop","index":0}`+"\n\n"+
		"event: message_delta\n"+
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`+"\n\n")
	c := NewAnthropicClient(base, key1237, "claude-opus-5-6")
	var tool Tool
	if err := json.Unmarshal([]byte(`{"type":"function","function":{"name":"file_read","description":"read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}`), &tool); err != nil {
		t.Fatal(err)
	}
	history := []Message{{Role: "user", Content: "read a.md"}}
	resp, err := c.CompleteWithTools(context.Background(), history, []Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	choice := resp.Choices[0]
	if choice.FinishReason != "tool_calls" || len(choice.Message.ToolCalls) != 1 || choice.Message.ToolCalls[0].Function.Arguments != `{"path":"a.md"}` {
		t.Fatalf("tool call = %+v", choice)
	}
	if got := (*sent)["tools"].([]any)[0].(map[string]any); got["name"] != "file_read" || got["input_schema"] == nil {
		t.Errorf("tool sent as %v", got)
	}

	history = append(history, choice.Message, Message{Role: "tool", ToolCallID: "toolu_1", Content: "contents"})
	if _, err := c.CompleteWithTools(context.Background(), history, []Tool{tool}); err != nil {
		t.Fatal(err)
	}
	msgs := (*sent)["messages"].([]any)
	use := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	result := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if use["type"] != "tool_use" || use["id"] != "toolu_1" || use["input"].(map[string]any)["path"] != "a.md" {
		t.Errorf("assistant turn sent back as %v", use)
	}
	if result["type"] != "tool_result" || result["tool_use_id"] != "toolu_1" || result["content"] != "contents" {
		t.Errorf("tool result sent as %v", result)
	}
}

func TestAnthropic1237_StreamsTextAndCountsCachedTokensApart(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	var updates []string
	resp, err := NewAnthropicClient(base, key1237, "claude-opus-5-6").CompleteWithToolsStream(context.Background(),
		[]Message{{Role: "user", Content: "hi"}}, nil, func(s string) { updates = append(updates, s) })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(updates, "|"); got != "Hel|Hello" || resp.Choices[0].Message.Content != "Hello" {
		t.Errorf("updates %q, content %q", got, resp.Choices[0].Message.Content)
	}
	if (*sent)["stream"] != true {
		t.Error("the request did not ask for a stream")
	}
	u := resp.Usage
	if u.PromptTokens != 7 || u.CacheCreationTokens != 120 || u.CacheReadTokens != 3400 || u.CompletionTokens != 42 {
		t.Errorf("usage = %+v, want 7 fresh, 120 written, 3400 read, 42 out", u)
	}
}

// Claude 4.7 and later answer 400 to a thinking budget, and always-thinking
// models to "disabled"; effort is what they take.
func TestAnthropic1237_AReasoningLevelIsSentAsEffort(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	for _, c := range []struct{ model, level, want string }{
		{"claude-opus-5-6", "", ""},
		{"claude-opus-5-6", ReasoningEffortOff, "low"},
		{"claude-opus-5-6", ReasoningEffortLow, "low"},
		{"claude-opus-5-6", ReasoningEffortMedium, "medium"},
		{"claude-opus-5-6", ReasoningEffortHigh, "high"},
		{"claude-haiku-5-5", ReasoningEffortHigh, "high"},
		{"claude-haiku-4-5-20251001", ReasoningEffortHigh, ""}, // takes no effort
	} {
		ctx := WithReasoningEffort(context.Background(), c.level)
		if _, err := NewAnthropicClient(base, key1237, c.model).Complete(ctx, []Message{{Role: "user", Content: "hi"}}); err != nil {
			t.Fatal(err)
		}
		if v, ok := (*sent)["thinking"]; ok {
			t.Errorf("%s/%q: thinking = %v, want none", c.model, c.level, v)
		}
		got := ""
		if oc, ok := (*sent)["output_config"].(map[string]any); ok {
			got, _ = oc["effort"].(string)
		}
		if got != c.want {
			t.Errorf("%s/%q: effort = %q, want %q", c.model, c.level, got, c.want)
		}
	}
}

func TestAnthropic1237_MaxTokensIsAlwaysSent(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, claudeSSE1237)
	for _, c := range []struct {
		opts []AnthropicOption
		want float64
	}{
		{nil, 16000},
		{[]AnthropicOption{WithAnthropicMaxTokens(64000)}, 64000},
	} {
		if _, err := NewAnthropicClient(base, key1237, "claude-opus-5-6", c.opts...).Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}); err != nil {
			t.Fatal(err)
		}
		if got := (*sent)["max_tokens"]; got != c.want {
			t.Errorf("max_tokens = %v, want %v", got, c.want)
		}
	}
}

// Opus 5.5 and later answer 400 to a forced tool, so the answer tool is
// offered; its call still becomes the plain answer, without the remark a
// model that was not forced may put before it.
func TestAnthropic1237_AnAnswerSchemaIsOfferedNotForced(t *testing.T) {
	base, _, _, sent := anthropicServer(t, 200, "event: content_block_start\n"+
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Here it is."}}`+"\n\n"+
		"event: content_block_start\n"+
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t","name":"answer","input":{}}}`+"\n\n"+
		"event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"ok\":true}"}}`+"\n\n"+
		"event: content_block_stop\n"+
		`data: {"type":"content_block_stop","index":1}`+"\n\n"+
		"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
	ctx := WithRequestResponseFormatStruct(context.Background(), &ResponseFormat{Type: "json_schema",
		JSONSchema: &ResponseJSONSchema{Name: "answer", Schema: json.RawMessage(`{"type":"object"}`)}})
	resp, err := NewAnthropicClient(base, key1237, "claude-opus-5-6").Complete(ctx, []Message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := (*sent)["tool_choice"]; ok {
		t.Errorf("tool_choice = %v, want none", v)
	}
	if tools := (*sent)["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "answer" {
		t.Errorf("tools = %v, want the answer tool", tools)
	}
	msg := resp.Choices[0].Message
	if msg.Content != `{"ok":true}` || len(msg.ToolCalls) != 0 || resp.Choices[0].FinishReason != "stop" {
		t.Errorf("answer = %+v, want the schema's JSON alone", resp.Choices[0])
	}
}

// Even an upstream (or a proxy) that echoes the key cannot put it in an
// error or a log line: refused, retried and mid-stream failures.
func TestAnthropic1237_AnErrorNeverShowsTheKey(t *testing.T) {
	envelope := `{"type":"error","error":{"type":"some_error","message":"bad key ` + key1237 + `"}}`
	for _, c := range []struct {
		name   string
		status int
		body   string
	}{
		{"refused", 401, envelope},
		{"rate limited", 429, envelope},
		{"retried", 529, envelope},
		{"mid-stream", 200, "event: error\ndata: " + envelope + "\n\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, _, _, _ := anthropicServer(t, c.status, c.body)
			var logs bytes.Buffer
			client := NewAnthropicClient(base, key1237, "claude-opus-5-6", WithAnthropicLogger(zerolog.New(&logs)))
			_, err := client.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}})
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), key1237) || strings.Contains(logs.String(), key1237) {
				t.Errorf("the key leaked\nerror: %v\nlogs: %s", err, logs.String())
			}
			if !strings.Contains(err.Error(), "bad key [redacted]") {
				t.Errorf("error = %v, want the provider's message with the key cut", err)
			}
			if c.status == 200 {
				return
			}
			var ge *GatewayError
			if !errors.As(err, &ge) || ge.Status != c.status {
				t.Errorf("error = %#v, want a GatewayError with status %d (the health gate and fallback read it)", err, c.status)
			}
		})
	}
}

func TestAnthropic1237_AMissingKeyOrModelSendsNothing(t *testing.T) {
	base, _, uri, _ := anthropicServer(t, 200, claudeSSE1237)
	hi := []Message{{Role: "user", Content: "hi"}}
	noKey := NewAnthropicClient(base, "", "claude-opus-5-6")
	if _, err := noKey.Complete(context.Background(), hi); err == nil {
		t.Error("a call with no key succeeded")
	}
	if err := noKey.Ping(context.Background()); err == nil {
		t.Error("Ping passed with no key")
	}
	c := NewAnthropicClient(base, key1237, "")
	if _, err := c.Complete(context.Background(), hi); !errors.Is(err, ErrEmptyModel) {
		t.Errorf("no model: %v, want ErrEmptyModel", err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Errorf("Ping: %v", err)
	}
	if *uri != "" {
		t.Errorf("a request was sent: %s", *uri)
	}
}

// A role's own model is a copy of the route: same key, endpoint and metrics.
func TestAnthropic1237_AModelOverrideKeepsTheRoute(t *testing.T) {
	base, header, _, sent := anthropicServer(t, 200, claudeSSE1237)
	c := NewAnthropicClient(base, key1237, "claude-opus-5-6",
		WithAnthropicModelCatalog([]ModelInfo{{ID: "claude-opus-5-6"}}))
	m := NewMetrics(prometheus.NewRegistry())
	c.SetMetrics(m)
	other := c.WithModel("claude-haiku-5-5")
	if _, err := other.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	if (*sent)["model"] != "claude-haiku-5-5" || header.Get("X-Api-Key") != key1237 {
		t.Errorf("sent model %v with key %q", (*sent)["model"], header.Get("X-Api-Key"))
	}
	if c.Model() != "claude-opus-5-6" {
		t.Errorf("the override changed the route's own model to %q", c.Model())
	}
	if got := testutil.ToFloat64(m.RequestsTotal.WithLabelValues("claude-haiku-5-5", "ok")); got != 1 {
		t.Errorf("requests counted = %v, want 1", got)
	}
	if models, err := c.ListModels(context.Background()); err != nil || len(models) != 1 {
		t.Errorf("ListModels = %v, %v", models, err)
	}
}

func TestAnthropic1237_TheTimeoutEndsAStalledCall(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c := NewAnthropicClient(srv.URL, key1237, "claude-opus-5-6", WithAnthropicTimeout(50*time.Millisecond))
	if _, err := c.Complete(context.Background(), []Message{{Role: "user", Content: "hi"}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the deadline (the fallback reads it as a provider failure)", err)
	}
}

// A step's closing turn offers no tools while its history is full of them.
func TestAnthropic1237_AToolFreeTurnSendsNoToolBlocks(t *testing.T) {
	history := []Message{
		{Role: "user", Content: "list it"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Type: "function", Function: FunctionCall{Name: "shell", Arguments: `{"cmd":"ls"}`}}}},
		{Role: "tool", ToolCallID: "c1", Content: "a.txt"},
	}
	for _, apiKey := range []bool{true, false} {
		raw, err := claudeRequest{model: "claude-opus-5-6", apiKeyShape: apiKey}.body(context.Background(), history, nil)
		if err != nil {
			t.Fatal(err)
		}
		body := string(raw)
		if got := strings.Contains(body, `"tool_result"`) || strings.Contains(body, `"tool_use"`); got == apiKey {
			t.Errorf("api key %v: tool blocks sent: %v\n%s", apiKey, got, body)
		}
		if !strings.Contains(body, "a.txt") || !strings.Contains(body, "shell") {
			t.Errorf("api key %v: the exchange was lost: %s", apiKey, body)
		}
	}
}
