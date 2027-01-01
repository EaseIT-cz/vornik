package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// GitHub #239: OpenRouter requests carried neither the session id its sticky
// routing keys on nor the cache_control marks Claude and Qwen need there, so
// those models paid full price for the whole history on every turn.

type sentRequest239 struct {
	SessionID      string `json:"session_id"`
	PromptCacheKey string `json:"prompt_cache_key"`
	Messages       []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// marks returns the marked blocks as "message.block".
func (r sentRequest239) marks() (marks []string) {
	for i, m := range r.Messages {
		var blocks []map[string]any
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for j, b := range blocks {
			if b["cache_control"] != nil {
				marks = append(marks, fmt.Sprintf("%d.%d", i, j))
			}
		}
	}
	return marks
}

// send239 returns the body the client put on the wire.
func send239(ctx context.Context, t *testing.T, model string, in []Message, tools []Tool, stream bool, opts ...ClientOption) (sentRequest239, string) {
	t.Helper()
	var raw []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		if stream {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		encodeOKResponse(w)
	}))
	defer server.Close()
	c := NewClient(server.URL, "k", model, opts...)
	var err error
	if stream {
		_, err = c.CompleteWithToolsStream(ctx, in, tools, nil)
	} else {
		_, err = c.CompleteWithTools(ctx, in, tools)
	}
	if err != nil {
		t.Fatal(err)
	}
	var got sentRequest239
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got, string(raw)
}

func cacheCtx239(mode string) context.Context {
	return WithRequestCacheStrategy(context.Background(), &CacheStrategy{Mode: mode})
}

var oneTool239 = []Tool{{Type: "function", Function: ToolFunction{Name: "file_read", Parameters: json.RawMessage(`{}`)}}}

func TestOpenRouterCacheMarks_239(t *testing.T) {
	schema := WithRequestResponseFormatStruct(cacheCtx239(CacheModeAuto), &ResponseFormat{
		Type: "json_schema", JSONSchema: &ResponseJSONSchema{Name: "answer", Schema: json.RawMessage(`{"type":"object"}`)},
	})
	// conversation1234(2): 0 system, 1 user, 2 assistant, 3-4 tool,
	// 5 assistant, 6-7 tool. The parallel results 3-4 are one user turn on the
	// provider's side, so the previous request ended at 4.
	for _, tc := range []struct {
		name, model string
		ctx         context.Context
		turns       int
		tools       []Tool
		want        []string
	}{
		{"claude marks system and conversation", "anthropic/claude-sonnet-5.6", cacheCtx239(CacheModeAuto), 2, oneTool239, []string{"0.0", "4.0", "7.0"}},
		{"claude latest alias", "~anthropic/claude-sonnet-latest", cacheCtx239(CacheModeAuto), 2, oneTool239, []string{"0.0", "4.0", "7.0"}},
		{"first turn has no earlier request", "anthropic/claude-sonnet-5.6", cacheCtx239(CacheModeAuto), 0, oneTool239, []string{"0.0", "1.0"}},
		{"qwen with documented explicit caching", "qwen/qwen3-coder-plus", cacheCtx239(CacheModeAuto), 2, oneTool239, []string{"0.0", "4.0", "7.0"}},
		{"no tools: nothing reads the write", "anthropic/claude-sonnet-5.6", cacheCtx239(CacheModeAuto), 2, nil, []string{"0.0"}},
		{"forced answer ends the step", "anthropic/claude-sonnet-5.6", schema, 2, oneTool239, []string{"0.0"}},
		{"off", "anthropic/claude-sonnet-5.6", cacheCtx239(CacheModeOff), 2, oneTool239, nil},
		{"prefix, the old name of auto (#1330)", "anthropic/claude-sonnet-5.6", cacheCtx239(cacheModePrefix), 2, oneTool239, []string{"0.0", "4.0", "7.0"}},
		{"qwen snapshot is documented as unsupported", "qwen/qwen3.5-plus-02-15", cacheCtx239(CacheModeAuto), 2, oneTool239, nil},
		{"automatic vendors get no mark", "z-ai/glm-5.3", cacheCtx239(CacheModeAuto), 2, oneTool239, nil},
		{"gemini caches implicitly", "google/gemini-3.8-flash", cacheCtx239(CacheModeAuto), 2, oneTool239, nil},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				got, _ := send239(tc.ctx, t, tc.model, conversation1234(tc.turns), tc.tools, stream, WithOpenRouterCaching())
				if !slices.Equal(got.marks(), tc.want) {
					t.Errorf("marks = %v, want %v", got.marks(), tc.want)
				}
			})
		}
	}
}

// A mark is accepted on a text block only, and never on an empty one.
func TestOpenRouterCacheMarks_OnlyNonEmptyText_239(t *testing.T) {
	in := []Message{
		{Role: "system", Content: "role"},
		{Role: "user", Blocks: []ContentBlock{TextBlock("see"), ImageBlock("data:image/png;base64,AA==")}},
		{Role: "assistant", ToolCalls: []ToolCall{toolCallNamed("a")}},
		{Role: "tool", ToolCallID: "a", Content: ""},
	}
	got, _ := send239(cacheCtx239(CacheModeAuto), t, "anthropic/claude-sonnet-5.6", in, oneTool239, false, WithOpenRouterCaching())
	if want := []string{"0.0", "1.0"}; !slices.Equal(got.marks(), want) {
		t.Errorf("marks = %v, want %v", got.marks(), want)
	}
}

// The caller keeps its history between turns: a mark left in it would pile up
// past the four a request may carry.
func TestOpenRouterCacheMarks_CallersMessagesUntouched_239(t *testing.T) {
	in := conversation1234(2)
	before, _ := json.Marshal(in)
	send239(cacheCtx239(CacheModeAuto), t, "anthropic/claude-sonnet-5.6", in, oneTool239, false, WithOpenRouterCaching())
	if after, _ := json.Marshal(in); string(after) != string(before) {
		t.Errorf("the caller's messages changed:\n%s\n%s", before, after)
	}
}

func TestOpenRouterSessionID_239(t *testing.T) {
	in := []Message{{Role: "user", Content: "hi"}}
	for _, stream := range []bool{false, true} {
		keyed := WithRequestPromptCacheKey(context.Background(), "proj:coder")
		if got, _ := send239(keyed, t, "z-ai/glm-5.3", in, nil, stream, WithOpenRouterCaching()); got.SessionID != "proj:coder" || got.PromptCacheKey != "proj:coder" {
			t.Errorf("stream=%v session_id=%q prompt_cache_key=%q, want both proj:coder", stream, got.SessionID, got.PromptCacheKey)
		}
		if _, raw := send239(context.Background(), t, "z-ai/glm-5.3", in, nil, stream, WithOpenRouterCaching()); strings.Contains(raw, "session_id") {
			t.Errorf("stream=%v: session_id sent without a cache key: %s", stream, raw)
		}
		long := WithRequestPromptCacheKey(context.Background(), strings.Repeat("x", 257))
		if got, _ := send239(long, t, "z-ai/glm-5.3", in, nil, stream, WithOpenRouterCaching()); got.SessionID != "" {
			t.Errorf("stream=%v: a session id over OpenRouter's 256 characters was sent", stream)
		}
	}
}

// A generic server may refuse a field it does not know, so nothing of
// OpenRouter's reaches one, even for a Claude model id.
func TestGenericServerGetsNoOpenRouterFields_239(t *testing.T) {
	ctx := WithRequestPromptCacheKey(cacheCtx239(CacheModeAuto), "proj:coder")
	for _, stream := range []bool{false, true} {
		_, raw := send239(ctx, t, "anthropic/claude-sonnet-5.6", conversation1234(2), oneTool239, stream)
		for _, field := range []string{"cache_control", "session_id"} {
			if strings.Contains(raw, field) {
				t.Errorf("stream=%v: %s sent to a generic server", stream, field)
			}
		}
	}
}

// The router pins a model with WithModel; the clone must keep caching on.
func TestOpenRouterCachingSurvivesWithModel_239(t *testing.T) {
	c := NewClient("http://x", "k", "a", WithOpenRouterCaching())
	if clone, ok := c.WithModel("b").(*Client); !ok || !clone.openRouterCaching {
		t.Error("WithModel dropped the OpenRouter caching option")
	}
}

// The families whose documentation (read 2026-12-23) says Converse takes no
// cache point, or takes one Vornik does not need, stay unmarked: a refused
// one fails the whole call (incident 2026-06-13).
func TestBedrockAutomaticFamiliesGetNoCachePoint_239(t *testing.T) {
	for _, model := range []string{
		"global.zai.glm-5.3", "global.moonshotai.kimi-k3", "global.amazon.ergo-1.0", "global.openai.gpt-6.1-sol",
		"qwen.qwen3-coder-next", "deepseek.v3.2", "minimax.minimax-m2.5", "mistral.mistral-large-3-675b-instruct",
	} {
		system, _, err := openAIMessagesToBedrockWithCache(conversation1234(2), &CacheStrategy{Mode: CacheModeAuto}, model, true)
		if err != nil {
			t.Fatal(err)
		}
		if hasSystemCachePoint(system) || len(bedrockMarks(t, conversation1234(2), model, CacheModeAuto, true)) > 0 {
			t.Errorf("%s got a cache point", model)
		}
	}
}
