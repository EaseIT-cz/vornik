package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1263 (llm-caching design, Phase I, amendment 2026-12-24): the Claude
// subscription forced the answer tool on every model. Current models answer
// 400 to a forced tool, and every model does beside a thinking budget
// (Anthropic, "Define tools", Forcing tool use, read 2026-12-24), so a role
// with an answer schema failed on them.
//
// Found at: review of #1259. No test can reach Anthropic; this one checks the
// request, which decides the answer.

func schemaCtx1263(level string) context.Context {
	return WithRequestResponseFormatStruct(ctx1259(level, 0), &ResponseFormat{Type: "json_schema",
		JSONSchema: &ResponseJSONSchema{Name: "answer", Schema: json.RawMessage(`{"type":"object"}`)}})
}

func TestClaudeSubscription1263_TheAnswerToolIsForcedOnlyWhereThatWorks(t *testing.T) {
	for _, tc := range []struct {
		model, level string
		routeBudget  int
		forced       bool
	}{
		// Refuse a forced tool on every request.
		{"claude-opus-5-6", "", 0, false}, {"claude-opus-5-5", "", 0, false},
		{"claude-sonnet-5-6", "", 0, false}, {"claude-sonnet-5-5", "", 0, false},
		{"claude-fable-5-2", "", 0, false}, {"claude-fable-5-1", "", 0, false},
		{"claude-mythos-5-2", "", 0, false}, {"claude-mythos-5-1", "", 0, false},
		{"claude-opus-5-6", "xhigh", 0, false}, {"claude-opus-5-5-20260901", "", 0, false},
		// Not known here: offering works on every model.
		{"claude-opus-6", "", 0, false}, {"claude-haiku-6", "high", 0, false}, {"claude-sonnet-5-7", "", 0, false},
		// Take one.
		{"claude-opus-5", "", 0, true}, {"claude-opus-5-20260301", "", 0, true},
		{"claude-sonnet-5", "", 0, true}, {"claude-fable-5", "", 0, true}, {"claude-mythos-5", "", 0, true},
		{"claude-haiku-5-5", "high", 0, true}, {"claude-mythos-preview", "", 0, true},
		{"claude-opus-4-8", "", 0, true}, {"claude-opus-4-7", "max", 0, true}, // beside adaptive thinking
		{"claude-sonnet-4-6", "", 0, true}, {"claude-sonnet-4-6", "off", 8192, true},
		{"claude-haiku-4-5-20251001", "", 0, true}, {"claude-opus-4-5-20251101", "", 0, true},
		// Those, with a thinking budget: from the level, or the route's own.
		{"claude-sonnet-4-6", "low", 0, false}, {"claude-haiku-4-5-20251001", "high", 0, false},
		{"claude-sonnet-4-6", "", 8192, false},
	} {
		c := NewClaudeSubscriptionClient(tc.model, WithClaudeSubscriptionMaxTokens(32000), WithClaudeSubscriptionThinkingBudget(tc.routeBudget))
		raw, err := c.buildRequestBodyCtx(schemaCtx1263(tc.level), hi1259, nil, claudeAccountInfo{}, "s")
		if err != nil {
			t.Fatal(err)
		}
		var b struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			ToolChoice map[string]any `json:"tool_choice"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		if len(b.Tools) != 1 || b.Tools[0].Name != "answer" {
			t.Errorf("%s: tools %v, want the answer tool offered", tc.model, b.Tools)
		}
		if got := b.ToolChoice["name"] == "answer"; got != tc.forced || (!got && b.ToolChoice != nil) {
			t.Errorf("%s level %q route budget %d: tool_choice %v, want forced=%v", tc.model, tc.level, tc.routeBudget, b.ToolChoice, tc.forced)
		}
	}
}

// A model that was not forced may put a remark before the call, or answer in
// text. Both native clients hand on the call's arguments alone, or the text.
func TestClaude1263_AnUnforcedAnswer(t *testing.T) {
	const (
		remark = "event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Here it is."}}` + "\n\n"
		call = "event: content_block_start\n" +
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t","name":"answer","input":{}}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"ok\":true}"}}` + "\n\n" +
			"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":1}` + "\n\n"
		text = "event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"{\"ok\":false}"}}` + "\n\n"
	)
	creds := filepath.Join(t.TempDir(), ".credentials.json")
	if err := os.WriteFile(creds, []byte(`{"claudeAiOauth":{"accessToken":"tok","refreshToken":"r","expiresAt":99999999999999}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sse, want string }{
		{"a remark, then the call", remark + call, `{"ok":true}`},
		{"the call alone", call, `{"ok":true}`},
		{"text", text, `{"ok":false}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, tc.sse+"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
		}))
		t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
		for kind, p := range map[string]Provider{
			"subscription": NewClaudeSubscriptionClient("claude-opus-5-6", WithClaudeSubscriptionAuthPath(creds)),
			"API key":      NewAnthropicClient(srv.URL, key1237, "claude-opus-5-6"),
		} {
			for _, stream := range []bool{false, true} {
				var streamed string
				var resp *ChatResponse
				var err error
				if stream {
					resp, err = p.CompleteWithToolsStream(schemaCtx1263(""), hi1259, nil, func(sofar string) { streamed = sofar })
				} else {
					resp, err = p.Complete(schemaCtx1263(""), hi1259)
				}
				if err != nil {
					t.Fatalf("%s, %s stream=%v: %v", tc.name, kind, stream, err)
				}
				if m := resp.Choices[0].Message; m.Content != tc.want || len(m.ToolCalls) != 0 {
					t.Errorf("%s, %s stream=%v: %q and %d calls, want %q alone", tc.name, kind, stream, m.Content, len(m.ToolCalls), tc.want)
				}
				// The chat proxy sends the final text only where it extends
				// what was streamed: a streamed remark would lose the answer.
				if !strings.HasPrefix(tc.want, streamed) {
					t.Errorf("%s, %s: streamed %q, which the answer %q does not extend", tc.name, kind, streamed, tc.want)
				}
			}
		}
		srv.Close()
	}
}
