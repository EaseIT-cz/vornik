package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// GitHub #1236: OpenAI-shaped providers report cached input inside
// prompt_tokens, Bedrock and Anthropic apart from it. Passed through under one
// name, the first kind was priced at the input rate and again as a cache read.
func TestPromptTokens1236_EveryReplyShapeGivesFreshAndCachedApart(t *testing.T) {
	const reply = `{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":%s}`
	for name, c := range map[string]struct {
		usage              string
		fresh, read, write int
	}{
		"openai":                  {`{"prompt_tokens":1000,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":800}}`, 200, 800, 0},
		"openrouter writes":       {`{"prompt_tokens":1000,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":700,"cache_write_tokens":200}}`, 100, 700, 200},
		"a first write":           {`{"prompt_tokens":1000,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":900}}`, 100, 0, 900},
		"no cache":                {`{"prompt_tokens":1000,"completion_tokens":5}`, 1000, 0, 0},
		"cached above the prompt": {`{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":800}}`, 0, 10, 0},
		"a vornik upstream":       {`{"prompt_tokens":1000,"fresh_prompt_tokens":150,"cache_creation_tokens":50,"cache_read_tokens":800,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":800}}`, 150, 800, 50},
		"all from the cache":      {`{"prompt_tokens":800,"fresh_prompt_tokens":0,"cache_read_tokens":800,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":800}}`, 0, 800, 0},
	} {
		for _, stream := range []bool{false, true} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":` + c.usage + "}\n\ndata: [DONE]\n\n"))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(strings.Replace(reply, "%s", c.usage, 1)))
			}))
			cl := NewClient(srv.URL, "k", "m")
			msgs := []Message{{Role: "user", Content: "hi"}}
			var resp *ChatResponse
			var err error
			if stream {
				resp, err = cl.CompleteWithToolsStream(context.Background(), msgs, nil, nil)
			} else {
				resp, err = cl.Complete(context.Background(), msgs)
			}
			srv.Close()
			if err != nil {
				t.Fatalf("%s (stream %v): %v", name, stream, err)
			}
			u := resp.Usage
			if u.PromptTokens != c.fresh || u.CacheReadTokens != c.read || u.CacheCreationTokens != c.write {
				t.Errorf("%s (stream %v): fresh %d read %d written %d, want %d %d %d", name, stream,
					u.PromptTokens, u.CacheReadTokens, u.CacheCreationTokens, c.fresh, c.read, c.write)
			}
			if got := resp.InputTokens(); got != c.fresh+c.read+c.write {
				t.Errorf("%s (stream %v): InputTokens %d", name, stream, got)
			}
		}
	}
}

func TestCodex1236_TheRequestCarriesTheCacheKey(t *testing.T) {
	c := &CodexSubscriptionClient{model: "gpt-6"}
	for _, key := range []string{"", "p:coder"} {
		raw, err := c.buildRequestBodyEffort([]Message{{Role: "user", Content: "hi"}}, nil, "", key)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if got, sent := body["prompt_cache_key"]; sent != (key != "") || (sent && got != key) {
			t.Errorf("key %q: body carries %v (%v)", key, got, sent)
		}
	}
}

type bedrockEvents1236 chan bedrocktypes.ConverseStreamOutput

func (c bedrockEvents1236) Events() <-chan bedrocktypes.ConverseStreamOutput { return c }
func (bedrockEvents1236) Close() error                                       { return nil }
func (bedrockEvents1236) Err() error                                         { return nil }

// A streamed Bedrock reply dropped its cache counts, so what the cache served
// was recorded nowhere and cost nothing.
func TestPromptTokens1236_ABedrockStreamKeepsItsCacheCounts(t *testing.T) {
	events := make(bedrockEvents1236, 3)
	events <- &bedrocktypes.ConverseStreamOutputMemberContentBlockDelta{Value: bedrocktypes.ContentBlockDeltaEvent{
		ContentBlockIndex: aws.Int32(0), Delta: &bedrocktypes.ContentBlockDeltaMemberText{Value: "ok"}}}
	events <- &bedrocktypes.ConverseStreamOutputMemberMessageStop{Value: bedrocktypes.MessageStopEvent{StopReason: bedrocktypes.StopReasonEndTurn}}
	events <- &bedrocktypes.ConverseStreamOutputMemberMetadata{Value: bedrocktypes.ConverseStreamMetadataEvent{
		Usage: &bedrocktypes.TokenUsage{InputTokens: aws.Int32(20), OutputTokens: aws.Int32(5), TotalTokens: aws.Int32(925),
			CacheReadInputTokens: aws.Int32(800), CacheWriteInputTokens: aws.Int32(100)}}}
	close(events)
	stream := bedrockruntime.NewConverseStreamEventStream(func(es *bedrockruntime.ConverseStreamEventStream) { es.Reader = events })
	resp, err := readBedrockStream(stream, "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := resp.Usage; u.PromptTokens != 20 || u.CacheReadTokens != 800 || u.CacheCreationTokens != 100 {
		t.Errorf("usage %+v", u)
	}
}
