package api

// GitHub #964 (found 2026-11-29 at e2e-lane: Claude Code speaks only the
// Anthropic Messages API, so it needed a LiteLLM translator in front of
// Vornik). /v1/messages serves that API over the chat proxy's one request
// path (OpenAI chat proxy design §9.1 to §9.3). These tests pin the request
// translation, the buffered reply, the stream's events, the errors and the
// mark.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// namedEvent is one `event:` / `data:` pair of a named-event stream.
type namedEvent struct {
	name string
	data map[string]any
}

// sseNamedEvents splits a named-event SSE body into its events, in order.
func sseNamedEvents(t *testing.T, body string) []namedEvent {
	t.Helper()
	var out []namedEvent
	var name string
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var m map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m); err != nil {
				t.Fatalf("data %q: %v", line, err)
			}
			if m["type"] != name {
				t.Errorf("event %q carries type %v", name, m["type"])
			}
			out = append(out, namedEvent{name: name, data: m})
			name = ""
		default:
			t.Fatalf("not an SSE line: %q", line)
		}
	}
	return out
}

func eventNames(evs []namedEvent) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.name)
	}
	return out
}

func postMessages(ctx context.Context, t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	rr := httptest.NewRecorder()
	s.AnthropicMessages(rr, asModelCaller(req))
	return rr
}

const messagesStreamBody = `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

// A request shaped as Claude Code sends one decodes into the chat request the
// proxy forwards (§9.2).
func TestMessages964_TheRequestTranslatesToAChatRequest(t *testing.T) {
	body := `{
	  "model": "claude-x", "max_tokens": 2048, "temperature": 0.5, "stream": true,
	  "system": [{"type":"text","text":"You are"},{"type":"text","text":"helpful."}],
	  "thinking": {"type":"enabled","budget_tokens":8000},
	  "metadata": {"user_id":"u"}, "tool_choice": {"type":"auto"}, "some_new_field": 1,
	  "tools": [{"name":"Bash","description":"run","input_schema":{"type":"object"}}],
	  "messages": [
	    {"role":"user","content":[{"type":"text","text":"look"},
	      {"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]},
	    {"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"s"},
	      {"type":"text","text":"running"},
	      {"type":"tool_use","id":"tu_1","name":"Bash","input":{"cmd":"ls"}}]},
	    {"role":"user","content":[
	      {"type":"tool_result","tool_use_id":"tu_1","is_error":true,"content":[{"type":"text","text":"no such dir"}]},
	      {"type":"text","text":"try again"}]}
	  ]}`
	req, err := anthropicChatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "claude-x" || req.MaxTokens != 2048 || req.Temperature == nil || *req.Temperature != 0.5 || !req.Stream || req.ReasoningEffort != "medium" {
		t.Errorf("fields: model %q max %d temp %v stream %v effort %q", req.Model, req.MaxTokens, tempOf(req.Temperature), req.Stream, req.ReasoningEffort)
	}
	if len(req.Tools) != 1 || req.Tools[0].Type != "function" || req.Tools[0].Function.Name != "Bash" ||
		string(req.Tools[0].Function.Parameters) != `{"type":"object"}` {
		t.Errorf("tools %+v", req.Tools)
	}
	m := req.Messages
	if len(m) != 5 {
		t.Fatalf("messages %d, want 5: %+v", len(m), m)
	}
	if m[0].Role != "system" || m[0].Content != "You are\nhelpful." {
		t.Errorf("system %+v", m[0])
	}
	if m[1].Role != "user" || len(m[1].Blocks) != 2 || m[1].Blocks[0].Text != "look" ||
		m[1].Blocks[1].ImageURL == nil || m[1].Blocks[1].ImageURL.URL != "data:image/png;base64,AAAA" {
		t.Errorf("user with image %+v", m[1])
	}
	if m[2].Role != "assistant" || m[2].Content != "running" || len(m[2].ToolCalls) != 1 ||
		m[2].ToolCalls[0].ID != "tu_1" || m[2].ToolCalls[0].Function.Name != "Bash" || m[2].ToolCalls[0].Function.Arguments != `{"cmd":"ls"}` {
		t.Errorf("assistant %+v", m[2])
	}
	if strings.Contains(m[2].Content, "hm") {
		t.Errorf("a thinking block reached the provider: %q", m[2].Content)
	}
	if m[3].Role != "tool" || m[3].ToolCallID != "tu_1" || m[3].Content != "Error: no such dir" {
		t.Errorf("tool result %+v", m[3])
	}
	if m[4].Role != "user" || m[4].Content != "try again" {
		t.Errorf("text after the tool result %+v", m[4])
	}
}

func TestMessages964_ThinkingBudgetsMapToEfforts(t *testing.T) {
	for thinking, want := range map[string]string{
		`{"type":"enabled","budget_tokens":1024}`:  "low",
		`{"type":"enabled","budget_tokens":4096}`:  "medium",
		`{"type":"enabled","budget_tokens":16384}`: "high",
		`{"type":"disabled"}`:                      "none",
	} {
		req, err := anthropicChatRequest([]byte(`{"max_tokens":1,"thinking":` + thinking + `,"messages":[{"role":"user","content":"x"}]}`))
		if err != nil || req.ReasoningEffort != want {
			t.Errorf("%s: effort %q err %v, want %q", thinking, req.ReasoningEffort, err, want)
		}
	}
}

// GitHub #1259: the client's budget is also the thinking cap, and its own
// effort, when it names one, wins over the level read from the budget.
func TestMessages1259_EffortAndCap(t *testing.T) {
	for _, tc := range []struct {
		fields, effort string
		budget         int
	}{
		{`"thinking":{"type":"enabled","budget_tokens":2048}`, "low", 2048},
		{`"thinking":{"type":"enabled","budget_tokens":31999}`, "high", 31999},
		{`"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}`, "max", 0},
		{`"output_config":{"effort":"xhigh"}`, "xhigh", 0},
		{`"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"xhigh"}`, "xhigh", 2048},
		{`"thinking":{"type":"disabled"},"output_config":{"effort":"high"}`, "none", 0},
		{`"output_config":{"format":{}}`, "", 0},
		// An effort Vornik does not know leaves the level read from the budget.
		{`"thinking":{"type":"enabled","budget_tokens":8192},"output_config":{"effort":"ultra"}`, "medium", 8192},
	} {
		req, err := anthropicChatRequest([]byte(`{"max_tokens":1,` + tc.fields + `,"messages":[{"role":"user","content":"x"}]}`))
		if err != nil || req.ReasoningEffort != tc.effort || req.ReasoningBudgetTokens != tc.budget {
			t.Errorf("%s: effort %q cap %d err %v, want %q %d", tc.fields, req.ReasoningEffort, req.ReasoningBudgetTokens, err, tc.effort, tc.budget)
		}
	}
}

// output_config is read for its effort alone, so its other members are logged
// as ignored, once each (review of 4529caa3c).
func TestMessages1259_IgnoredOutputConfigIsLogged(t *testing.T) {
	ignoredFieldsMu.Lock()
	ignoredFieldsLogged = map[string]bool{}
	ignoredFieldsMu.Unlock()
	var log bytes.Buffer
	d := anthropicDialect{&Server{logger: zerolog.New(&log)}}
	for range 2 {
		d.decode(httptest.NewRecorder(), []byte(`{"max_tokens":1,"output_config":{"effort":"high","format":{"type":"json_schema"}},"messages":[{"role":"user","content":"x"}]}`))
	}
	if n := strings.Count(log.String(), `"field":"format"`); n != 1 {
		t.Errorf("output_config.format logged %d times, want 1: %s", n, log.String())
	}
	if strings.Contains(log.String(), "effort") {
		t.Errorf("effort is read, not ignored: %s", log.String())
	}
}

func TestMessages964_RefusalsUseTheAnthropicEnvelope(t *testing.T) {
	stub := &sseStub{model: "m", resp: sseResponse("x", "stop")}
	s := NewServer(WithChatProvider(stub))
	for name, body := range map[string]string{
		"not json":         `{`,
		"no messages":      `{"max_tokens":1,"messages":[]}`,
		"an image by url":  `{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"http://x/i.png"}}]}]}`,
		"an unknown block": `{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"hologram"}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			rr := postMessages(context.Background(), t, s, body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status %d, body %s", rr.Code, rr.Body.String())
			}
			var env struct {
				Type  string `json:"type"`
				Error struct {
					Type, Message string
				} `json:"error"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil || env.Type != "error" || env.Error.Type != "invalid_request_error" || env.Error.Message == "" {
				t.Errorf("envelope %s (err %v)", rr.Body.String(), err)
			}
		})
	}
}

func TestMessages964_TheBufferedReplyIsAMessage(t *testing.T) {
	resp := sseResponse("Listing.", "tool_calls", chat.ToolCall{ID: "call_1", Type: "function",
		Function: chat.FunctionCall{Name: "Bash", Arguments: `{"cmd":"ls"}`}})
	resp.Usage.CacheReadTokens = 4
	stub := &sseStub{model: "m", resp: resp}
	rr := postMessages(context.Background(), t, NewServer(WithChatProvider(stub)),
		`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"ls"}]}`)
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d type %q body %s", rr.Code, rr.Header().Get("Content-Type"), rr.Body.String())
	}
	var m struct {
		ID, Type, Role, Model string
		StopReason            string `json:"stop_reason"`
		StopSequence          any    `json:"stop_sequence"`
		Content               []struct {
			Type, Text, ID, Name string
			Input                map[string]any
		}
		Usage map[string]int
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.ID, "msg_") || m.Type != "message" || m.Role != "assistant" || m.Model != "m" || m.StopReason != "tool_use" {
		t.Errorf("message %+v", m)
	}
	if len(m.Content) != 2 || m.Content[0].Type != "text" || m.Content[0].Text != "Listing." ||
		m.Content[1].Type != "tool_use" || m.Content[1].ID != "call_1" || m.Content[1].Name != "Bash" || m.Content[1].Input["cmd"] != "ls" {
		t.Errorf("content %+v", m.Content)
	}
	if m.Usage["input_tokens"] != 7 || m.Usage["output_tokens"] != 3 || m.Usage["cache_read_input_tokens"] != 4 {
		t.Errorf("usage %v", m.Usage)
	}
}

func TestMessages964_FinishReasonsMapToStopReasons(t *testing.T) {
	for finish, want := range map[string]string{"stop": "end_turn", "": "end_turn", "length": "max_tokens"} {
		stub := &sseStub{model: "m", resp: sseResponse("x", finish)}
		rr := postMessages(context.Background(), t, NewServer(WithChatProvider(stub)), `{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`)
		var m map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		if m["stop_reason"] != want {
			t.Errorf("finish %q: stop_reason %v, want %s", finish, m["stop_reason"], want)
		}
	}
}

func TestMessages964_ATextStreamHasTheMessagesEvents(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"Hel", "Hello", "Hello!"}, resp: sseResponse("Hello!", "stop")}
	rr := postMessages(context.Background(), t, NewServer(WithChatProvider(stub)), messagesStreamBody)
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d type %q", rr.Code, rr.Header().Get("Content-Type"))
	}
	evs := sseNamedEvents(t, rr.Body.String())
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_delta",
		"content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if strings.Join(eventNames(evs), ",") != strings.Join(want, ",") {
		t.Fatalf("events %v, want %v", eventNames(evs), want)
	}
	msg, _ := evs[0].data["message"].(map[string]any)
	if msg["role"] != "assistant" || msg["type"] != "message" || !strings.HasPrefix(msg["id"].(string), "msg_") {
		t.Errorf("message_start %v", evs[0].data)
	}
	if _, ok := msg["usage"].(map[string]any)["input_tokens"]; !ok {
		t.Errorf("message_start has no usage.input_tokens: %v", msg)
	}
	var text strings.Builder
	for _, e := range evs[2:5] {
		d, _ := e.data["delta"].(map[string]any)
		if d["type"] != "text_delta" || e.data["index"] != float64(0) {
			t.Errorf("delta %v", e.data)
		}
		text.WriteString(d["text"].(string))
	}
	if text.String() != "Hello!" {
		t.Errorf("text %q", text.String())
	}
	md, _ := evs[6].data["delta"].(map[string]any)
	if md["stop_reason"] != "end_turn" || evs[6].data["usage"].(map[string]any)["output_tokens"] != float64(3) {
		t.Errorf("message_delta %v", evs[6].data)
	}
}

func TestMessages964_ToolCallsStreamAsToolUseBlocksAfterTheText(t *testing.T) {
	call := chat.ToolCall{ID: "call_1", Type: "function", Function: chat.FunctionCall{Name: "Bash", Arguments: `{"cmd":"ls"}`}}
	for name, tc := range map[string]struct {
		texts     []string
		content   string
		toolIndex float64
	}{"after text": {[]string{"ok"}, "ok", 1}, "tool only": {nil, "", 0}} {
		t.Run(name, func(t *testing.T) {
			stub := &sseStub{model: "m", texts: tc.texts, resp: sseResponse(tc.content, "tool_calls", call)}
			evs := sseNamedEvents(t, postMessages(context.Background(), t, NewServer(WithChatProvider(stub)), messagesStreamBody).Body.String())
			var start, delta map[string]any
			for _, e := range evs {
				if e.name == "content_block_start" && e.data["index"] == tc.toolIndex {
					start = e.data
				}
				if e.name == "content_block_delta" && e.data["index"] == tc.toolIndex {
					delta = e.data
				}
				if tc.texts == nil && e.name == "content_block_start" && e.data["content_block"].(map[string]any)["type"] == "text" {
					t.Errorf("a tool-only reply opened a text block")
				}
			}
			cb, _ := start["content_block"].(map[string]any)
			if cb["type"] != "tool_use" || cb["id"] != "call_1" || cb["name"] != "Bash" {
				t.Fatalf("tool block start %v (events %v)", start, eventNames(evs))
			}
			d, _ := delta["delta"].(map[string]any)
			if d["type"] != "input_json_delta" || d["partial_json"] != `{"cmd":"ls"}` {
				t.Errorf("tool delta %v", delta)
			}
			for _, e := range evs {
				if e.name == "message_delta" && e.data["delta"].(map[string]any)["stop_reason"] != "tool_use" {
					t.Errorf("stop_reason %v", e.data)
				}
			}
		})
	}
}

func TestMessages964_AnErrorBeforeTextIsAnAnthropicErrorStatus(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		status int
		typ    string
	}{
		"provider error": {errors.New("upstream exploded"), http.StatusBadGateway, "api_error"},
		"overflow":       {&chat.RouteOverflowError{Route: "r"}, http.StatusServiceUnavailable, "overloaded_error"},
	} {
		t.Run(name, func(t *testing.T) {
			rr := postMessages(context.Background(), t, NewServer(WithChatProvider(&sseStub{model: "m", err: c.err})), messagesStreamBody)
			if rr.Code != c.status || strings.HasPrefix(rr.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatalf("status %d type %q", rr.Code, rr.Header().Get("Content-Type"))
			}
			var env map[string]any
			_ = json.Unmarshal(rr.Body.Bytes(), &env)
			if e, _ := env["error"].(map[string]any); env["type"] != "error" || e["type"] != c.typ || strings.Contains(rr.Body.String(), "exploded") {
				t.Errorf("body %s", rr.Body.String())
			}
		})
	}
}

func TestMessages964_AnErrorAfterTextEndsWithAnErrorEventAndNoMessageStop(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"par"}, err: errors.New("upstream exploded")}
	rr := postMessages(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), messagesStreamBody)
	evs := sseNamedEvents(t, rr.Body.String())
	last := evs[len(evs)-1]
	for _, e := range evs {
		if e.name == "message_stop" {
			t.Fatalf("a cut stream sent message_stop: %v", eventNames(evs))
		}
	}
	if e, _ := last.data["error"].(map[string]any); last.name != "error" || e["type"] != "api_error" || strings.Contains(rr.Body.String(), "exploded") {
		t.Fatalf("last event %v", last)
	}
	g, _ := last.data["ai_generated"].(map[string]any)
	checkMark(t, g["mark"].(string), "par", "chat_api", signer)
}

func TestMessages964_TheMarkRidesMessageStopAndTheBufferedBody(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"Hi"}, resp: sseResponse("Hi", "stop")}
	s := NewServer(WithChatProvider(stub), WithAIMarker(marker))
	rr := postMessages(context.Background(), t, s, messagesStreamBody)
	if rr.Header().Get("AI-Disclosure") != "ai-generated" {
		t.Errorf("AI-Disclosure %q", rr.Header().Get("AI-Disclosure"))
	}
	evs := sseNamedEvents(t, rr.Body.String())
	g, _ := evs[len(evs)-1].data["ai_generated"].(map[string]any)
	if evs[len(evs)-1].name != "message_stop" || g == nil {
		t.Fatalf("message_stop %v", evs[len(evs)-1])
	}
	checkMark(t, g["mark"].(string), "Hi", "chat_api", signer)

	rr = postMessages(context.Background(), t, s, `{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`)
	var m map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &m)
	if g, _ := m["ai_generated"].(map[string]any); g == nil || rr.Header().Get("X-Vornik-AI-Mark") == "" {
		t.Errorf("buffered body not marked: %s", rr.Body.String())
	}
}

func TestMessages964_ARewriteEndsInStreamRestarted(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"abc", "ax"}, resp: sseResponse("ax", "stop")}
	evs := sseNamedEvents(t, postMessages(context.Background(), t, NewServer(WithChatProvider(stub)), messagesStreamBody).Body.String())
	last := evs[len(evs)-1]
	if last.name != "error" || !strings.Contains(last.data["error"].(map[string]any)["message"].(string), "rewritten") {
		t.Errorf("last event %v", last)
	}
}

func TestMessages964_CrossProjectRequestsAreRefused(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	taskRepo := &mocks.MockTaskRepository{GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
		return &persistence.Task{ID: id, ProjectID: "project-b"}, nil
	}}
	s := NewServer(WithTaskRepository(taskRepo), WithChatProvider(stub))
	scoped := context.WithValue(context.Background(), projectIDKey, []string{"project-a"})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(messagesStreamBody)).WithContext(scoped)
	req.Header.Set("X-Vornik-Project-ID", "project-b")
	rr := httptest.NewRecorder()
	s.AnthropicMessages(rr, asModelCaller(req))
	if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "event: ") {
		t.Errorf("status %d body %q", rr.Code, rr.Body.String())
	}
}

// Claude Code sends its key as x-api-key, lower case (§9.1).
func TestMessages964_TheKeyIsReadFromALowerCaseXAPIKey(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Add("x-api-key", "sk-test")
	if got := extractAPIKey(req); got != "sk-test" {
		t.Errorf("key %q", got)
	}
}

func TestMessages964_CountTokensEstimatesWithoutAProviderCall(t *testing.T) {
	stub := &sseStub{model: "m", err: errors.New("must not be called")}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens",
		strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"abcdefghijklmnop"}]}`))
	rr := httptest.NewRecorder()
	NewServer(WithChatProvider(stub)).AnthropicCountTokens(rr, asModelCaller(req))
	var m map[string]int
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil || rr.Code != http.StatusOK || m["input_tokens"] != 4 {
		t.Errorf("status %d body %s", rr.Code, rr.Body.String())
	}
}

// The new routes are on the production router, behind auth: Claude Code's
// lower-case x-api-key opens them, no key is refused (§9.1).
func TestDialects964_TheRoutesAreServedBehindAuth(t *testing.T) {
	const key = "sk-vornik-964-static"
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	cfg.API.APIKeys = []string{key}
	stub := &sseStub{model: "m", resp: sseResponse("ok", "stop")}
	h := SetupRoutes(NewServer(WithLogger(zerolog.Nop()), WithConfig(cfg), WithChatProvider(stub)), cfg)
	for path, body := range map[string]string{
		"/v1/messages":                  `{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`,
		"/api/v1/messages":              `{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`,
		"/v1/messages/count_tokens":     `{"messages":[{"role":"user","content":"x"}]}`,
		"/api/v1/messages/count_tokens": `{"messages":[{"role":"user","content":"x"}]}`,
		"/v1/responses":                 `{"input":"x"}`,
		"/api/v1/responses":             `{"input":"x"}`,
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s without a key: status %d", path, rr.Code)
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Add("x-api-key", key)
		rr = httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("%s with x-api-key: status %d body %s", path, rr.Code, rr.Body.String())
		}
	}
}

// Review ef26 F1: a cut stream closes its open text block before the error.
func TestMessages964_ACutStreamClosesItsTextBlockFirst(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"par"}, err: errors.New("boom")}
	evs := sseNamedEvents(t, postMessages(context.Background(), t, NewServer(WithChatProvider(stub)), messagesStreamBody).Body.String())
	n := len(evs)
	if n < 2 || evs[n-2].name != "content_block_stop" || evs[n-1].name != "error" {
		t.Errorf("events %v", eventNames(evs))
	}
}

// Review ef26 F4: a client that leaves gets no error event, and is counted
// as a disconnect, not a provider error (§8.2 for every dialect).
func TestMessages964_ADisconnectWritesNoErrorEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &sseStub{model: "m", texts: []string{"a", "ab", "abc"}, resp: sseResponse("abc", "stop"),
		before: func(_ context.Context, i int) {
			if i == 1 {
				cancel()
			}
		}}
	rr := postMessages(ctx, t, NewServer(WithChatProvider(stub)), messagesStreamBody)
	for _, e := range sseNamedEvents(t, rr.Body.String()) {
		if e.name == "error" || e.name == "message_stop" {
			t.Errorf("a disconnected stream wrote %s", e.name)
		}
	}
}

// Review ef26 F4: an agent's key gets no mark on either new dialect.
func TestDialects964_AnAgentKeyGetsNoMark(t *testing.T) {
	marker, _, ledger := testMarker()
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	s := NewServer(WithChatProvider(stub), WithAIMarker(marker))
	key := &persistence.APIKey{Name: persistence.TaskKeyNamePrefix + "t1", CreatedBy: "executor"}
	ctx := context.WithValue(context.Background(), identityKey, &auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: key}})
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"messages":  postMessages(ctx, t, s, messagesStreamBody),
		"responses": postResponses(ctx, t, s, responsesStreamBody),
	} {
		if rr.Header().Get("AI-Disclosure") != "" || strings.Contains(rr.Body.String(), "ai_generated") {
			t.Errorf("%s: an agent key's reply was marked", name)
		}
	}
	if ledger.count() != 0 {
		t.Errorf("mark ledger rows %d, want 0", ledger.count())
	}
}

// Review ef26 F3/F4: an ignored field is logged once; client-chosen names
// cannot grow the record past its cap.
func TestDialects964_IgnoredFieldsAreLoggedOnceAndCapped(t *testing.T) {
	ignoredFieldsMu.Lock()
	ignoredFieldsLogged = map[string]bool{}
	ignoredFieldsMu.Unlock()
	var buf strings.Builder
	logger := zerolog.New(&buf)
	known := map[string]bool{"messages": true}
	logIgnoredFields(logger, "messages", []byte(`{"messages":[],"top_k":5}`), known)
	logIgnoredFields(logger, "messages", []byte(`{"top_k":6}`), known)
	if n := strings.Count(buf.String(), `"field":"top_k"`); n != 1 {
		t.Errorf("top_k logged %d times, want 1: %s", n, buf.String())
	}
	for i := 0; i < 200; i++ {
		logIgnoredFields(logger, "messages", []byte(fmt.Sprintf(`{"f%d":1}`, i)), known)
	}
	ignoredFieldsMu.Lock()
	n := len(ignoredFieldsLogged)
	ignoredFieldsMu.Unlock()
	if n != maxIgnoredFieldsLogged {
		t.Errorf("record holds %d names, want the cap %d", n, maxIgnoredFieldsLogged)
	}
}

// Review ef26 F4: count_tokens runs the project check.
func TestMessages964_CountTokensRefusesAForeignProject(t *testing.T) {
	scoped := context.WithValue(context.Background(), projectIDKey, []string{"project-a"})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens",
		strings.NewReader(`{"messages":[{"role":"user","content":"x"}]}`)).WithContext(scoped)
	req.Header.Set("X-Vornik-Project-ID", "project-b")
	rr := httptest.NewRecorder()
	NewServer(WithChatProvider(&sseStub{model: "m"})).AnthropicCountTokens(rr, asModelCaller(req))
	if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "input_tokens") {
		t.Errorf("status %d body %s", rr.Code, rr.Body.String())
	}
}

// GitHub #964: a server tool (web search) in a Messages request is dropped,
// as for Responses, rather than refusing the request.
func TestMessages964_AServerToolIsDroppedNotRefused(t *testing.T) {
	body := `{"max_tokens":1,"tools":[{"name":"Bash","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"x"}]}`
	req, err := anthropicChatRequest([]byte(body))
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "Bash" {
		t.Errorf("tools %+v, want only Bash", req.Tools)
	}
}

// tempOf prints a request's temperature, which is a pointer since #1041.
func tempOf(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
