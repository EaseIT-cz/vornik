package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1827, found reviewing #1237 against #1381: a proxy that closes the stream in the
// middle of an answer made the part the whole answer, with the tool calls that
// had come. #1381 had fixed it for OpenAI-compatible servers only.
//
// Found at: review, observed at executor-e2e. Regression test at: integration.
func TestAnthropic1827_AStreamThatJustEndsIsNotAnAnswer(t *testing.T) {
	head, _, _ := strings.Cut(claudeSSE1237, "event: message_delta\n")
	for name, c := range map[string]struct {
		body     string
		complete bool
	}{
		"ends in the middle":    {head, false},
		"nothing at all":        {"", false},
		"stop_reason, no stop":  {head + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n", true},
		"stop, no stop_reason":  {head + `data: {"type":"message_stop"}` + "\n\n", true},
		"the whole of a stream": {claudeSSE1237, true},
	} {
		base, _, _, _ := anthropicServer(t, 200, c.body)
		_, err := NewAnthropicClient(base, key1237, "claude-opus-5-6").Complete(context.Background(), []Message{{Role: "user", Content: "hi"}})
		if c.complete && err != nil || !c.complete && !cutShort1827(err) {
			t.Errorf("%s: error %v; the answer is complete: %v", name, err, c.complete)
		}
	}
}

// A refusal is not an answer, and the calls beside it are not to be run.
func TestAnthropic1827_ARefusalIsSaidAndItsCallsAreNotRun(t *testing.T) {
	base, _, _, _ := anthropicServer(t, 200,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"shell"}}`+"\n\n"+
			`data: {"type":"content_block_stop","index":0}`+"\n\n"+
			`data: {"type":"message_delta","delta":{"stop_reason":"refusal"}}`+"\n\n"+
			`data: {"type":"message_stop"}`+"\n\n")
	resp, err := NewAnthropicClient(base, key1237, "claude-opus-5-6").Complete(context.Background(), []Message{{Role: "user", Content: "hi"}})
	assertRefused1827(t, resp, err)
}

// cutShort1827: the error is a failed request, and one to try again.
func cutShort1827(err error) bool {
	return errors.Is(err, ErrRequestFailed) && IsUpstreamInfraError(err)
}

func bedrockStream1827(t *testing.T, events ...[]byte) (*ChatResponse, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		for _, e := range events {
			_, _ = w.Write(e)
		}
	}))
	defer srv.Close()
	p := &BedrockProvider{model: "m", region: "us-east-1", client: bedrockCovRuntimeClient(t, srv.URL)}
	return p.CompleteWithToolsStream(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, nil)
}

func TestBedrock1827_StreamEnd(t *testing.T) {
	call := [][]byte{
		bedrockCovEvent(t, "messageStart", `{"role":"assistant"}`),
		bedrockCovEvent(t, "contentBlockStart", `{"start":{"toolUse":{"toolUseId":"t","name":"shell"}},"contentBlockIndex":0}`),
		bedrockCovEvent(t, "contentBlockStop", `{"contentBlockIndex":0}`),
	}
	if resp, err := bedrockStream1827(t, call...); !cutShort1827(err) {
		t.Errorf("no messageStop: answer %+v, error %v; want a lost connection", resp, err)
	}
	resp, err := bedrockStream1827(t, append(call, bedrockCovEvent(t, "messageStop", `{"stopReason":"content_filtered"}`))...)
	assertRefused1827(t, resp, err)
}

func TestResponses1827_StreamEnd(t *testing.T) {
	const call = `data: {"type":"response.output_item.added","item":{"type":"function_call","call_id":"c","name":"shell"}}` + "\n\n" +
		`data: {"type":"response.function_call_arguments.done"}` + "\n\n"
	for name, end := range map[string]string{
		"nothing more":    "",
		"response.failed": `data: {"type":"response.failed","response":{"status":"failed"}}` + "\n\n",
	} {
		if resp, err := parseCodexResponsesSSE(strings.NewReader(call+end), nil); !cutShort1827(err) {
			t.Errorf("%s: answer %+v, error %v; want a lost connection", name, resp, err)
		}
	}
	resp, err := parseCodexResponsesSSE(strings.NewReader(call+
		`data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`+"\n\n"), nil)
	assertRefused1827(t, resp, err)
}

func TestOpenAI1827_CallsBesideAContentFilterAreNotRun(t *testing.T) {
	const calls = `"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"shell","arguments":"{}"}}]`
	for name, body := range map[string]string{
		"stream": `data: {"choices":[{"index":0,"delta":{` + calls + `},"finish_reason":"content_filter"}]}` + "\n\ndata: [DONE]\n\n",
		"whole":  `{"choices":[{"index":0,"message":{"role":"assistant",` + calls + `},"finish_reason":"content_filter"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "k", "m", WithHTTPClient(srv.Client()))
			ask := []Message{{Role: "user", Content: "hi"}}
			if name == "stream" {
				resp, err := c.CompleteWithToolsStream(context.Background(), ask, nil, nil)
				assertRefused1827(t, resp, err)
				return
			}
			resp, err := c.CompleteWithTools(context.Background(), ask, nil)
			assertRefused1827(t, resp, err)
		})
	}
}

func assertRefused1827(t *testing.T, resp *ChatResponse, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if c := resp.Choices[0]; c.FinishReason != "content_filter" || len(c.Message.ToolCalls) != 0 {
		t.Errorf("finish %q with calls %v, want content_filter and none", c.FinishReason, c.Message.ToolCalls)
	}
}
