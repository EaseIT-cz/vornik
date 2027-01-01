package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// GitHub #1237: the API-key client shares the subscription client's body
// builder. The subscription's edge refuses a request that does not look like
// the Claude CLI's, so sharing must not change one byte of it.

const claudeSSE1237 = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-6","usage":{"input_tokens":7,"output_tokens":1,"cache_creation_input_tokens":120,"cache_read_input_tokens":3400}}}` + "\n\n" +
	"event: content_block_start\n" +
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n" +
	"event: content_block_stop\n" +
	`data: {"type":"content_block_stop","index":0}` + "\n\n" +
	"event: content_block_start\n" +
	`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hel"}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"lo"}}` + "\n\n" +
	"event: content_block_stop\n" +
	`data: {"type":"content_block_stop","index":1}` + "\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":42}}` + "\n\n" +
	"event: message_stop\n" +
	`data: {"type":"message_stop"}` + "\n\n"

// request1237 is one captured request, written out as text.
func request1237(r *http.Request) string {
	body, _ := io.ReadAll(r.Body)
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", r.Method, r.URL.RequestURI())
	names := make([]string, 0, len(r.Header))
	for k := range r.Header {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(r.Header[k], ","))
	}
	fmt.Fprintf(&b, "\n%s\n", body)
	return b.String()
}

func TestClaudeSubscription1237_TheRequestIsUnchanged(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir) // never the developer's own login
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	creds := filepath.Join(dir, ".credentials.json")
	for path, content := range map[string]string{
		creds:                              `{"claudeAiOauth":{"accessToken":"tok","refreshToken":"r","expiresAt":99999999999999}}`,
		filepath.Join(dir, ".claude.json"): `{"userID":"device","oauthAccount":{"accountUuid":"account"}}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.WriteString(request1237(r))
		_, _ = io.WriteString(w, claudeSSE1237)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)

	c := NewClaudeSubscriptionClient("claude-sonnet-4-6", WithClaudeSubscriptionAuthPath(creds),
		WithClaudeSubscriptionMaxTokens(16000), WithClaudeSubscriptionThinkingBudget(2048))
	c.sessionID = "session"
	auto := WithRequestCacheStrategy(context.Background(), &CacheStrategy{Mode: CacheModeAuto})
	schema := WithRequestResponseFormatStruct(auto, &ResponseFormat{Type: "json_schema",
		JSONSchema: &ResponseJSONSchema{Name: "answer", Schema: json.RawMessage(`{"type":"object"}`)}})
	for _, call := range []struct {
		ctx   context.Context
		tools []Tool
	}{
		{auto, []Tool{{}}},
		{WithReasoningEffort(auto, ReasoningEffortHigh), nil},
		{schema, nil},
	} {
		if _, err := c.CompleteWithTools(call.ctx, conversation1234(1), call.tools); err != nil {
			t.Fatal(err)
		}
	}

	const golden = "testdata/claude_subscription_request_1237.golden"
	if os.Getenv("UPDATE_GOLDEN_1237") != "" {
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("the subscription request changed\n got: %s\nwant: %s", got.String(), want)
	}
}

// A schema directive with no schema registers no answer tool, so none may be
// forced: the API answers 400 to a tool_choice that names an absent tool.
func TestClaudeSubscription1237_AnEmptySchemaForcesNoTool(t *testing.T) {
	ctx := WithRequestResponseFormatStruct(context.Background(), &ResponseFormat{
		Type: "json_schema", JSONSchema: &ResponseJSONSchema{Name: "answer"}})
	body, err := NewClaudeSubscriptionClient("claude-sonnet-4-6").buildRequestBodyCtx(ctx, conversation1234(1), nil, claudeAccountInfo{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "tool_choice") {
		t.Errorf("forced a tool that is not in the request: %s", body)
	}
}
