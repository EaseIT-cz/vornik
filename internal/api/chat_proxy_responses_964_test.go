package api

// GitHub #964 (found 2026-11-29 at e2e-lane: Codex 0.172 speaks only the
// OpenAI Responses API, so it needed a LiteLLM translator in front of
// Vornik). /v1/responses serves that API over the chat proxy's one request
// path (OpenAI chat proxy design §9.1, §9.4 and §9.5).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

func postResponses(ctx context.Context, t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)).WithContext(ctx)
	rr := httptest.NewRecorder()
	s.OpenAIResponses(rr, asModelCaller(req))
	return rr
}

const responsesStreamBody = `{"model":"m","stream":true,"input":"hi"}`

// A request shaped as Codex sends one decodes into the chat request the
// proxy forwards (§9.4).
func TestResponses964_TheRequestTranslatesToAChatRequest(t *testing.T) {
	body := `{
	  "model": "gpt-x", "instructions": "Be brief.", "stream": true, "max_output_tokens": 500, "temperature": 0.2,
	  "reasoning": {"effort":"high","summary":"auto"}, "store": false, "parallel_tool_calls": false,
	  "prompt_cache_key": "k", "include": ["reasoning.encrypted_content"], "some_new_field": true,
	  "tools": [{"type":"function","name":"shell","description":"run","parameters":{"type":"object"},"strict":false}],
	  "input": [
	    {"type":"message","role":"developer","content":[{"type":"input_text","text":"env: linux"}]},
	    {"type":"message","role":"user","content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]},
	    {"type":"reasoning","summary":[],"encrypted_content":"zzz"},
	    {"type":"message","role":"assistant","content":[{"type":"output_text","text":"running"}]},
	    {"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":[\"ls\"]}"},
	    {"type":"function_call","call_id":"call_2","name":"shell","arguments":"{}"},
	    {"type":"function_call_output","call_id":"call_1","output":"a.txt"},
	    {"type":"function_call_output","call_id":"call_2","output":[{"type":"input_text","text":"b"}]},
	    {"role":"user","content":"thanks"}
	  ]}`
	req, _, err := responsesChatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "gpt-x" || req.MaxTokens != 500 || req.Temperature == nil || *req.Temperature != 0.2 || !req.Stream || req.ReasoningEffort != "high" {
		t.Errorf("fields %+v", req)
	}
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "shell" || string(req.Tools[0].Function.Parameters) != `{"type":"object"}` {
		t.Errorf("tools %+v", req.Tools)
	}
	m := req.Messages
	if len(m) != 7 {
		t.Fatalf("messages %d, want 7 (the calls join the assistant's message): %+v", len(m), m)
	}
	if m[0].Role != "system" || m[0].Content != "Be brief." || m[1].Role != "system" || m[1].Content != "env: linux" {
		t.Errorf("instructions and developer %+v %+v", m[0], m[1])
	}
	if m[2].Role != "user" || len(m[2].Blocks) != 2 || m[2].Blocks[1].ImageURL.URL != "data:image/png;base64,AAAA" {
		t.Errorf("user with image %+v", m[2])
	}
	// Calls after an assistant message join it: providers that need roles
	// to alternate refuse two assistant messages in a row.
	if m[3].Role != "assistant" || m[3].Content != "running" || len(m[3].ToolCalls) != 2 ||
		m[3].ToolCalls[0].ID != "call_1" || m[3].ToolCalls[0].Function.Arguments != `{"cmd":["ls"]}` || m[3].ToolCalls[1].ID != "call_2" {
		t.Errorf("assistant with its calls %+v", m[3])
	}
	if m[4].Role != "tool" || m[4].ToolCallID != "call_1" || m[4].Content != "a.txt" || m[5].ToolCallID != "call_2" || m[5].Content != "b" {
		t.Errorf("function call outputs %+v %+v", m[4], m[5])
	}
	if m[6].Role != "user" || m[6].Content != "thanks" {
		t.Errorf("bare message %+v", m[6])
	}
}

func TestResponses964_AStringInputIsOneUserMessage(t *testing.T) {
	req, _, err := responsesChatRequest([]byte(`{"input":"hello"}`))
	if err != nil || len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Content != "hello" {
		t.Errorf("req %+v err %v", req, err)
	}
}

func TestResponses964_RefusalsAre400(t *testing.T) {
	stub := &sseStub{model: "m", resp: sseResponse("x", "stop")}
	s := NewServer(WithChatProvider(stub))
	for name, body := range map[string]string{
		"not json":             `{`,
		"no input":             `{"input":[]}`,
		"previous_response_id": `{"previous_response_id":"resp_1","input":"x"}`,
		"an image by url":      `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x/i.png"}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			rr := postResponses(context.Background(), t, s, body)
			var env map[string]any
			_ = json.Unmarshal(rr.Body.Bytes(), &env)
			if e, _ := env["error"].(map[string]any); rr.Code != http.StatusBadRequest || e["message"] == "" {
				t.Errorf("status %d body %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestResponses964_TheBufferedReplyIsAResponse(t *testing.T) {
	resp := sseResponse("Listing.", "tool_calls", chat.ToolCall{ID: "call_1", Type: "function",
		Function: chat.FunctionCall{Name: "shell", Arguments: `{"cmd":["ls"]}`}})
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(&sseStub{model: "m", resp: resp})), `{"model":"m","input":"ls"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	var r struct {
		ID, Object, Status, Model string
		CreatedAt                 int64 `json:"created_at"`
		Output                    []struct {
			Type, ID, Role, Status, Name, Arguments string
			CallID                                  string `json:"call_id"`
			Content                                 []struct{ Type, Text string }
		}
		Usage struct {
			InputTokens        int `json:"input_tokens"`
			OutputTokens       int `json:"output_tokens"`
			TotalTokens        int `json:"total_tokens"`
			InputTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		}
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.ID, "resp_") || r.Object != "response" || r.Status != "completed" || r.Model != "m" || r.CreatedAt == 0 {
		t.Errorf("response %+v", r)
	}
	if len(r.Output) != 2 || r.Output[0].Type != "message" || r.Output[0].Role != "assistant" || r.Output[0].Content[0].Type != "output_text" ||
		r.Output[0].Content[0].Text != "Listing." || r.Output[1].Type != "function_call" || r.Output[1].CallID != "call_1" ||
		r.Output[1].Name != "shell" || r.Output[1].Arguments != `{"cmd":["ls"]}` {
		t.Errorf("output %+v", r.Output)
	}
	if r.Usage.InputTokens != 7 || r.Usage.OutputTokens != 3 || r.Usage.TotalTokens != 10 {
		t.Errorf("usage %+v", r.Usage)
	}
}

func TestResponses964_ALengthFinishIsIncomplete(t *testing.T) {
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(&sseStub{model: "m", resp: sseResponse("x", "length")})), `{"input":"x"}`)
	var r map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &r)
	if d, _ := r["incomplete_details"].(map[string]any); r["status"] != "incomplete" || d["reason"] != "max_output_tokens" {
		t.Errorf("body %s", rr.Body.String())
	}
}

func TestResponses964_ATextThenToolStreamHasTheResponsesEvents(t *testing.T) {
	call := chat.ToolCall{ID: "call_1", Type: "function", Function: chat.FunctionCall{Name: "shell", Arguments: `{}`}}
	stub := &sseStub{model: "m", texts: []string{"He", "Hey"}, resp: sseResponse("Hey", "tool_calls", call)}
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(stub)), responsesStreamBody)
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d", rr.Code)
	}
	evs := sseNamedEvents(t, rr.Body.String())
	want := []string{"response.created", "response.in_progress", "response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.delta", "response.output_text.done", "response.content_part.done",
		"response.output_item.done", "response.output_item.added", "response.function_call_arguments.delta",
		"response.function_call_arguments.done", "response.output_item.done", "response.completed"}
	if strings.Join(eventNames(evs), ",") != strings.Join(want, ",") {
		t.Fatalf("events\n%v\nwant\n%v", eventNames(evs), want)
	}
	for i, e := range evs {
		if e.data["sequence_number"] != float64(i) {
			t.Errorf("event %d (%s) sequence_number %v", i, e.name, e.data["sequence_number"])
		}
	}
	if d := evs[4].data; d["delta"] != "He" || d["output_index"] != float64(0) || d["content_index"] != float64(0) || d["item_id"] == "" {
		t.Errorf("text delta %v", d)
	}
	if evs[6].data["text"] != "Hey" {
		t.Errorf("output_text.done %v", evs[6].data)
	}
	if it, _ := evs[9].data["item"].(map[string]any); it["type"] != "function_call" || it["call_id"] != "call_1" || evs[9].data["output_index"] != float64(1) {
		t.Errorf("function item %v", evs[9].data)
	}
	done, _ := evs[13].data["response"].(map[string]any)
	if out, _ := done["output"].([]any); done["status"] != "completed" || len(out) != 2 {
		t.Errorf("completed %v", done)
	}
}

func TestResponses964_AToolOnlyStreamOpensNoMessageItem(t *testing.T) {
	call := chat.ToolCall{ID: "call_1", Type: "function", Function: chat.FunctionCall{Name: "shell", Arguments: `{}`}}
	evs := sseNamedEvents(t, postResponses(context.Background(), t, NewServer(WithChatProvider(&sseStub{model: "m",
		resp: sseResponse("", "tool_calls", call)})), responsesStreamBody).Body.String())
	for _, e := range evs {
		if e.name == "response.content_part.added" {
			t.Fatalf("a tool-only reply opened a message: %v", eventNames(evs))
		}
	}
	if evs[2].name != "response.output_item.added" || evs[2].data["output_index"] != float64(0) {
		t.Errorf("events %v", eventNames(evs))
	}
}

func TestResponses964_ErrorsBeforeAndAfterText(t *testing.T) {
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(&sseStub{model: "m", err: errors.New("upstream exploded")})), responsesStreamBody)
	if rr.Code != http.StatusBadGateway || strings.HasPrefix(rr.Header().Get("Content-Type"), "text/event-stream") || strings.Contains(rr.Body.String(), "exploded") {
		t.Errorf("before text: status %d body %s", rr.Code, rr.Body.String())
	}

	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"par"}, err: errors.New("upstream exploded")}
	rr = postResponses(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), responsesStreamBody)
	evs := sseNamedEvents(t, rr.Body.String())
	last := evs[len(evs)-1]
	for _, e := range evs {
		if e.name == "response.completed" {
			t.Fatalf("a cut stream sent response.completed")
		}
	}
	resp, _ := last.data["response"].(map[string]any)
	e, _ := resp["error"].(map[string]any)
	if last.name != "response.failed" || resp["status"] != "failed" || e["code"] != "PROVIDER_ERROR" || strings.Contains(rr.Body.String(), "exploded") {
		t.Fatalf("last event %v", last)
	}
	g, _ := last.data["ai_generated"].(map[string]any)
	checkMark(t, g["mark"].(string), "par", "chat_api", signer)
}

func TestResponses964_TheMarkRidesResponseCompleted(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"Hi"}, resp: sseResponse("Hi", "stop")}
	evs := sseNamedEvents(t, postResponses(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), responsesStreamBody).Body.String())
	last := evs[len(evs)-1]
	g, _ := last.data["ai_generated"].(map[string]any)
	if last.name != "response.completed" || g == nil {
		t.Fatalf("last %v", last)
	}
	checkMark(t, g["mark"].(string), "Hi", "chat_api", signer)
}

// Review ef26 F4: a client that leaves gets no response.failed.
func TestResponses964_ADisconnectWritesNoFailedEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &sseStub{model: "m", texts: []string{"a", "ab"}, resp: sseResponse("ab", "stop"),
		before: func(_ context.Context, i int) {
			if i == 1 {
				cancel()
			}
		}}
	for _, e := range sseNamedEvents(t, postResponses(ctx, t, NewServer(WithChatProvider(stub)), responsesStreamBody).Body.String()) {
		if e.name == "response.failed" || e.name == "response.completed" {
			t.Errorf("a disconnected stream wrote %s", e.name)
		}
	}
}

// GitHub #964 (found 2026-12-02 at e2e-lane: Codex 0.162 against the live
// daemon was refused UNSUPPORTED_TOOL for its default "namespace" tool
// multi_agent_v1 and its hosted web_search tool, so it could not run at all).
// A tool Vornik cannot serve is dropped, never a reason to refuse the
// request; the function tools are kept, a namespace's too since #1350. The tools below are the shapes the
// captured Codex request carried.
func TestResponses964_CodexsDefaultToolsAreServedOrDropped(t *testing.T) {
	body := `{"model":"m","stream":true,"input":"hi","tools":[
	  {"type":"function","name":"exec_command","description":"run","parameters":{"type":"object"},"strict":false},
	  {"type":"namespace","name":"multi_agent_v1","description":"sub-agents","tools":[
	    {"type":"function","name":"spawn_agent","description":"x","parameters":{"type":"object"},"strict":false}]},
	  {"type":"web_search","external_web_access":true}]}`
	req, tools, err := responsesChatRequest([]byte(body))
	if err != nil {
		t.Fatalf("Codex's default tools were refused: %v", err)
	}
	if len(req.Tools) != 2 || req.Tools[0].Function.Name != "exec_command" || req.Tools[1].Function.Name != "multi_agent_v1__spawn_agent" {
		t.Errorf("tools %+v, want exec_command and multi_agent_v1__spawn_agent", req.Tools)
	}
	if strings.Join(tools.dropped, ",") != "web_search" {
		t.Errorf("dropped %v", tools.dropped)
	}
}
