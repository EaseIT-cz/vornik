package api

// GitHub #959 (found 2026-11-29 at e2e-lane: Claude Code 2.1.332 and Codex
// 0.172.0 pointed at /v1/chat/completions both sent stream:true and were
// refused STREAMING_NOT_SUPPORTED). The proxy now serves stream:true as
// OpenAI server-sent events (OpenAI chat proxy design §8). These tests pin
// the wire, the error timing, the mark and the disconnect rules.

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
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/aimark"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// sseStub streams the given accumulated texts through the callback, then
// returns resp (or err). before, when set, runs before each callback with
// the call's context, so a test can cancel mid-stream.
type sseStub struct {
	model  string
	texts  []string
	resp   *chat.ChatResponse
	err    error
	before func(ctx context.Context, i int)

	mu      sync.Mutex
	callCtx context.Context
}

func (s *sseStub) Complete(_ context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	return s.resp, s.err
}
func (s *sseStub) CompleteWithTools(_ context.Context, _ []chat.Message, _ []chat.Tool) (*chat.ChatResponse, error) {
	return s.resp, s.err
}
func (s *sseStub) CompleteWithToolsStream(ctx context.Context, _ []chat.Message, _ []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	s.mu.Lock()
	s.callCtx = ctx
	s.mu.Unlock()
	for i, t := range s.texts {
		if s.before != nil {
			s.before(ctx, i)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if onText != nil {
			onText(t)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.resp, s.err
}
func (s *sseStub) Model() string              { return s.model }
func (s *sseStub) SetMetrics(_ *chat.Metrics) {}

func sseResponse(content, finish string, calls ...chat.ToolCall) *chat.ChatResponse {
	resp := &chat.ChatResponse{Model: "m"}
	resp.Choices = append(resp.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: chat.Message{Role: "assistant", Content: content, ToolCalls: calls}, FinishReason: finish})
	resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens = 7, 3, 10
	return resp
}

// sseFrames splits an SSE body into its data payloads, in order.
func sseFrames(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("not an SSE data line: %q", line)
		}
		out = append(out, strings.TrimPrefix(line, "data: "))
	}
	return out
}

func decodeFrame(t *testing.T, f string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(f), &m); err != nil {
		t.Fatalf("frame %q: %v", f, err)
	}
	return m
}

func postStream(ctx context.Context, t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	rr := httptest.NewRecorder()
	s.ChatCompletions(rr, asModelCaller(req))
	return rr
}

const streamBody = `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`

func choice0(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	cs, _ := m["choices"].([]any)
	if len(cs) == 0 {
		return nil
	}
	c, _ := cs[0].(map[string]any)
	return c
}

func TestChatStream959_RoleThenDeltasThenFinishThenDone(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"Hel", "Hello", "Hello!"}, resp: sseResponse("Hello!", "stop")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	frames := sseFrames(t, rr.Body.String())
	if frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("last frame %q, want [DONE]", frames[len(frames)-1])
	}
	chunks := frames[:len(frames)-1]
	first := decodeFrame(t, chunks[0])
	if d := choice0(t, first)["delta"].(map[string]any); d["role"] != "assistant" {
		t.Fatalf("first chunk delta %v, want role assistant", d)
	}
	var text strings.Builder
	var id, created any
	for i, f := range chunks {
		m := decodeFrame(t, f)
		if m["object"] != "chat.completion.chunk" {
			t.Errorf("chunk %d object %v", i, m["object"])
		}
		if i == 0 {
			id, created = m["id"], m["created"]
		} else if m["id"] != id || m["created"] != created {
			t.Errorf("chunk %d id/created %v/%v, want %v/%v (fixed per stream)", i, m["id"], m["created"], id, created)
		}
		if c := choice0(t, m); c != nil {
			if d, ok := c["delta"].(map[string]any); ok {
				if s, ok := d["content"].(string); ok {
					text.WriteString(s)
				}
			}
		}
	}
	if text.String() != "Hello!" {
		t.Errorf("assembled text %q, want Hello!", text.String())
	}
	last := choice0(t, decodeFrame(t, chunks[len(chunks)-1]))
	if last["finish_reason"] != "stop" {
		t.Errorf("last chunk finish_reason %v, want stop", last["finish_reason"])
	}
}

func TestChatStream959_ToolCallsRideTheLastChunk(t *testing.T) {
	call := chat.ToolCall{ID: "call_1", Type: "function"}
	call.Function.Name = "shell"
	call.Function.Arguments = `{"command":"uname -s"}`
	stub := &sseStub{model: "m", resp: sseResponse("", "tool_calls", call)} // no text at all
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	frames := sseFrames(t, rr.Body.String())
	if len(frames) < 3 || frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("frames %v", frames)
	}
	if d := choice0(t, decodeFrame(t, frames[0]))["delta"].(map[string]any); d["role"] != "assistant" {
		t.Fatalf("a tool-only reply must still start with the role chunk; first delta %v", d)
	}
	last := choice0(t, decodeFrame(t, frames[len(frames)-2]))
	if last["finish_reason"] != "tool_calls" {
		t.Errorf("finish_reason %v", last["finish_reason"])
	}
	tcs, _ := last["delta"].(map[string]any)["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("tool_calls %v", last["delta"])
	}
	tc := tcs[0].(map[string]any)
	fn := tc["function"].(map[string]any)
	if tc["index"] != float64(0) || tc["id"] != "call_1" || tc["type"] != "function" || fn["name"] != "shell" {
		t.Errorf("tool call %v", tc)
	}
	if args, ok := fn["arguments"].(string); !ok || args != `{"command":"uname -s"}` {
		t.Errorf("arguments %v, want the JSON string", fn["arguments"])
	}
}

func TestChatStream959_IncludeUsageAddsTheUsageChunk(t *testing.T) {
	resp := sseResponse("ok", "stop")
	resp.Choices[0].Message.ReasoningContent = "thinking!"
	stub := &sseStub{model: "m", texts: []string{"ok"}, resp: resp}
	body := `{"stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), body).Body.String())
	usage := decodeFrame(t, frames[len(frames)-2])
	if cs, _ := usage["choices"].([]any); len(cs) != 0 {
		t.Fatalf("the usage chunk has choices %v, want []", usage["choices"])
	}
	u, _ := usage["usage"].(map[string]any)
	if u["total_tokens"] != float64(10) || u["reasoning_bytes"] != float64(len("thinking!")) {
		t.Errorf("usage %v", u)
	}
	for _, f := range frames[:len(frames)-2] {
		m := decodeFrame(t, f)
		if v, present := m["usage"]; !present || v != nil {
			t.Errorf("a chunk before the usage chunk has usage %v (present %v), want null", v, present)
		}
	}
	// Without include_usage, no chunk has empty choices.
	stub2 := &sseStub{model: "m", texts: []string{"ok"}, resp: sseResponse("ok", "stop")}
	for _, f := range sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub2)), streamBody).Body.String()) {
		if f == "[DONE]" {
			continue
		}
		if cs, _ := decodeFrame(t, f)["choices"].([]any); len(cs) == 0 {
			t.Errorf("a usage chunk without include_usage: %s", f)
		}
	}
}

func TestChatStream959_AnErrorBeforeTextKeepsTodaysReply(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		nilResp  bool
		status   int
		wantCode string
	}{
		{"provider error", errors.New("upstream exploded"), false, http.StatusBadGateway, "PROVIDER_ERROR"},
		{"route overflow", &chat.RouteOverflowError{Route: "bedrock"}, false, http.StatusServiceUnavailable, "ROUTE_OVERFLOW"},
		{"nil response", nil, true, http.StatusBadGateway, "PROVIDER_ERROR"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stub := &sseStub{model: "m", err: c.err}
			if !c.nilResp && c.err == nil {
				stub.resp = sseResponse("x", "stop")
			}
			rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
			if rr.Code != c.status {
				t.Fatalf("status %d, want %d; body %s", rr.Code, c.status, rr.Body.String())
			}
			if strings.HasPrefix(rr.Header().Get("Content-Type"), "text/event-stream") {
				t.Fatalf("an error before any text must not open a stream")
			}
			if !strings.Contains(rr.Body.String(), c.wantCode) {
				t.Errorf("body %s, want code %s", rr.Body.String(), c.wantCode)
			}
		})
	}
}

func TestChatStream959_AnErrorAfterTextEndsWithAnErrorFrameAndNoDone(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"par"}, err: errors.New("upstream exploded mid-way")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	frames := sseFrames(t, rr.Body.String())
	last := frames[len(frames)-1]
	if last == "[DONE]" {
		t.Fatalf("a cut stream ended with [DONE]: %v", frames)
	}
	e, _ := decodeFrame(t, last)["error"].(map[string]any)
	if e["code"] != "PROVIDER_ERROR" {
		t.Errorf("error frame %s", last)
	}
	if strings.Contains(last, "exploded") {
		t.Errorf("the provider's own text reached the client: %s", last)
	}
}

func TestChatStream959_ACallbackThatRewritesSentTextEndsInStreamRestarted(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"abc", "ax", "axyz"}, resp: sseResponse("axyz", "stop")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	frames := sseFrames(t, rr.Body.String())
	var text strings.Builder
	for _, f := range frames {
		if f == "[DONE]" {
			t.Fatalf("a restarted stream ended with [DONE]")
		}
		if c := choice0(t, decodeFrame(t, f)); c != nil {
			if d, ok := c["delta"].(map[string]any); ok {
				if s, ok := d["content"].(string); ok {
					text.WriteString(s)
				}
			}
		}
	}
	if text.String() != "abc" {
		t.Errorf("text sent %q, want only abc (nothing after the rewrite)", text.String())
	}
	e, _ := decodeFrame(t, frames[len(frames)-1])["error"].(map[string]any)
	if e["code"] != "STREAM_RESTARTED" {
		t.Errorf("last frame %s, want STREAM_RESTARTED", frames[len(frames)-1])
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stub.callCtx.Err() == nil {
		t.Errorf("the provider call was not cancelled after the rewrite")
	}
}

func TestChatStream959_ADisconnectCancelsTheCallAndWritesNoFrame(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &sseStub{model: "m", texts: []string{"a", "ab", "abc"}, resp: sseResponse("abc", "stop"),
		before: func(_ context.Context, i int) {
			if i == 1 {
				cancel() // the client goes away after the first delta
			}
		}}
	rr := postStream(ctx, t, NewServer(WithChatProvider(stub)), streamBody)
	stub.mu.Lock()
	callDone := stub.callCtx.Err() != nil
	stub.mu.Unlock()
	if !callDone {
		t.Fatalf("the provider call's context was not cancelled by the request's")
	}
	for _, f := range sseFrames(t, rr.Body.String()) {
		if f == "[DONE]" || strings.Contains(f, `"error"`) {
			t.Errorf("a frame after the client left: %s", f)
		}
	}
}

func TestChatStream959_ATimeoutMidStreamIsAProviderError(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"a"}, err: context.DeadlineExceeded}
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if e, _ := decodeFrame(t, frames[len(frames)-1])["error"].(map[string]any); e == nil {
		t.Errorf("a provider timeout with the client still there must end in an error frame; frames %v", frames)
	}
}

func TestChatStream959_TheMarkRidesTheLastChunkAndDisclosureIsAHeader(t *testing.T) {
	marker, signer, ledger := testMarker()
	stub := &sseStub{model: "m", texts: []string{"Hi", "Hi there"}, resp: sseResponse("Hi there", "stop")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), streamBody)
	if rr.Header().Get("AI-Disclosure") != "ai-generated" {
		t.Errorf("AI-Disclosure header %q", rr.Header().Get("AI-Disclosure"))
	}
	if rr.Header().Get("X-Vornik-AI-Mark") != "" {
		t.Errorf("a stream cannot carry the text-dependent mark as a header")
	}
	frames := sseFrames(t, rr.Body.String())
	last := decodeFrame(t, frames[len(frames)-2])
	g, _ := last["ai_generated"].(map[string]any)
	compact, _ := g["mark"].(string)
	if compact == "" {
		t.Fatalf("last chunk has no ai_generated mark: %s", frames[len(frames)-2])
	}
	checkMark(t, compact, "Hi there", "chat_api", signer)
	if ledger.count() != 1 {
		t.Errorf("mark ledger rows %d, want 1", ledger.count())
	}
	for _, f := range frames[:len(frames)-2] {
		if strings.Contains(f, "ai_generated") {
			t.Errorf("an earlier chunk carries the mark: %s", f)
		}
	}
}

func TestChatStream959_ACutStreamCarriesTheMarkInItsErrorFrame(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"part"}, err: errors.New("boom")}
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), streamBody).Body.String())
	g, _ := decodeFrame(t, frames[len(frames)-1])["ai_generated"].(map[string]any)
	compact, _ := g["mark"].(string)
	if compact == "" {
		t.Fatalf("error frame without the mark over the text sent: %s", frames[len(frames)-1])
	}
	checkMark(t, compact, "part", "chat_api", signer)
}

func TestChatStream959_ChecksRefuseAStreamWithNoFrame(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), `{"stream":true,"messages":[]}`)
	if rr.Code != http.StatusBadRequest || !bytes.Contains(rr.Body.Bytes(), []byte("EMPTY_MESSAGES")) {
		t.Errorf("empty messages on a stream: %d %s", rr.Code, rr.Body.String())
	}
}

func TestChatStream959_TheSameTextTwiceIsNotARestart(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"ab", "ab", "abc"}, resp: sseResponse("abc", "stop")}
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("a repeated callback ended the stream: %v", frames)
	}
	var text strings.Builder
	for _, f := range frames[:len(frames)-1] {
		if c := choice0(t, decodeFrame(t, f)); c != nil {
			if d, ok := c["delta"].(map[string]any); ok {
				if s, ok := d["content"].(string); ok {
					text.WriteString(s)
				}
			}
		}
	}
	if text.String() != "abc" {
		t.Errorf("assembled %q, want abc", text.String())
	}
}

func TestChatStream959_AProviderThatNeverCallsBackStillStreamsItsText(t *testing.T) {
	stub := &sseStub{model: "m", resp: sseResponse("all at once", "stop")} // no callbacks
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if len(frames) < 3 || frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("frames %v", frames)
	}
	if d := choice0(t, decodeFrame(t, frames[0]))["delta"].(map[string]any); d["role"] != "assistant" {
		t.Fatalf("first delta %v", d)
	}
	if !strings.Contains(strings.Join(frames, "\n"), `"content":"all at once"`) {
		t.Errorf("the final response's text was not sent as a delta: %v", frames)
	}
}

func TestChatStream959_NoMarkerNoDisclosureHeader(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	if rr.Header().Get("AI-Disclosure") != "" {
		t.Errorf("AI-Disclosure without a marker: %q", rr.Header().Get("AI-Disclosure"))
	}
}

// A stream refused by the cross-project guards sends no frame: the same 403
// a buffered call gets (OpenAI chat proxy design §8.1).
func TestChatStream959_CrossProjectStreamsAreRefusedWithNoFrame(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	taskRepo := &mocks.MockTaskRepository{GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
		return &persistence.Task{ID: id, ProjectID: "project-b"}, nil
	}}
	s := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(taskRepo), WithChatProvider(stub))
	scoped := context.WithValue(context.Background(), projectIDKey, []string{"project-a"})
	for name, header := range map[string][2]string{
		"foreign task":           {"X-Vornik-Task-ID", "task-of-b"},
		"foreign project header": {"X-Vornik-Project-ID", "project-b"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(streamBody)).WithContext(scoped)
			req.Header.Set(header[0], header[1])
			rr := httptest.NewRecorder()
			s.ChatCompletions(rr, asModelCaller(req))
			if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "data: ") {
				t.Errorf("status %d, body %q: want a 403 and no frame", rr.Code, rr.Body.String())
			}
		})
	}
}

// The live view sees the stream's call start and end (§8.2).
func TestChatStream959_TheLiveViewSeesTheCallStartAndFinish(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	execRepo := &mocks.MockExecutionRepository{GetFunc: func(_ context.Context, id string) (*persistence.Execution, error) {
		return &persistence.Execution{ID: id, ProjectID: "project-a"}, nil
	}}
	s := NewServer(WithLogger(zerolog.Nop()), WithExecutionRepository(execRepo), WithChatProvider(stub))
	sub := &stubLiveSub{}
	s.liveSub = sub
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(streamBody))
	req.Header.Set("X-Vornik-Execution-ID", "exec_1")
	s.ChatCompletions(httptest.NewRecorder(), asModelCaller(req))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(sub.snapshot()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	kinds := map[string]bool{}
	for _, p := range sub.snapshot() {
		kinds[p.kind] = true
	}
	if !kinds[livepubsub.KindLLMCallStarted] || !kinds[livepubsub.KindLLMCallFinished] {
		t.Errorf("live events %v, want started and finished", kinds)
	}
}

// lateStub keeps the callback and calls it after the call returned, as a
// provider that calls back asynchronously would.
type lateStub struct {
	sseStub
	late chat.StreamCallback
}

func (l *lateStub) CompleteWithToolsStream(_ context.Context, _ []chat.Message, _ []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	l.late = onText
	return l.resp, nil
}

// A callback after the call returned writes nothing (§8.2: the handler is
// the only writer once the call has returned).
func TestChatStream959_ACallbackAfterTheCallReturnedWritesNothing(t *testing.T) {
	stub := &lateStub{sseStub: sseStub{model: "m", resp: sseResponse("done", "stop")}}
	rr := postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody)
	before := rr.Body.Len()
	stub.late("done and then some")
	if rr.Body.Len() != before {
		t.Errorf("a late callback wrote %q", rr.Body.String()[before:])
	}
}

// A restarted stream's error frame carries the mark over the text sent before
// the rewrite (§8.3).
func TestChatStream959_ARestartedStreamIsMarkedOverTheTextSent(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"abc", "ax"}, resp: sseResponse("ax", "stop")}
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), streamBody).Body.String())
	g, _ := decodeFrame(t, frames[len(frames)-1])["ai_generated"].(map[string]any)
	compact, _ := g["mark"].(string)
	if compact == "" {
		t.Fatalf("the restart frame has no mark: %s", frames[len(frames)-1])
	}
	checkMark(t, compact, "abc", "chat_api", signer)
}

// A disconnect writes a ledger row over the text sent and bumps the
// disconnect counter (§8.2), and records no usage row.
func TestChatStream959_ADisconnectIsLedgeredAndCounted(t *testing.T) {
	marker, _, ledger := testMarker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &sseStub{model: "m", texts: []string{"a", "ab"}, resp: sseResponse("ab", "stop"),
		before: func(_ context.Context, i int) {
			if i == 1 {
				cancel()
			}
		}}
	usage := &recordingUsageRepo{}
	s := NewServer(WithChatProvider(stub), WithAIMarker(marker), WithLLMUsageRepository(usage))
	s.apiMetrics = NewAPIMetrics(prometheus.NewRegistry())
	postStream(ctx, t, s, streamBody)
	if ledger.count() != 1 {
		t.Errorf("mark ledger rows %d, want 1 over the text sent", ledger.count())
	}
	// The daemon's default model is a bounded label; an unknown role is "other".
	if got := testutil.ToFloat64(s.apiMetrics.ChatProxyStreamDisconnectsTotal.WithLabelValues("other", "m")); got != 1 {
		t.Errorf("disconnects counted %v, want 1", got)
	}
	time.Sleep(50 * time.Millisecond) // any telemetry goroutine would have run
	usage.mu.Lock()
	n := len(usage.rows)
	usage.mu.Unlock()
	if n != 0 {
		t.Errorf("usage rows %d, want 0 for a disconnect", n)
	}
}

// A streamed success bumps the context-tier counter and sets no tier header
// (§8.3).
func TestChatStream959_TheTierIsCountedButNotAHeader(t *testing.T) {
	resp := sseResponse("ok", "stop")
	resp.Usage.PromptTokens = 160_000
	stub := &sseStub{model: "m", texts: []string{"ok"}, resp: resp}
	tier := &stubTierMetrics{}
	s := NewServer(WithChatProvider(stub), WithChatContextBudget(200_000))
	s.chatDispatcherMetrics = tier
	rr := postStream(context.Background(), t, s, streamBody)
	if rr.Header().Get(HeaderContextTier) != "" {
		t.Errorf("a stream set the tier header %q", rr.Header().Get(HeaderContextTier))
	}
	if len(tier.observed) != 1 {
		t.Errorf("tier observations %d, want 1", len(tier.observed))
	}
}

// An agent-minted key gets neither the disclosure header nor a mark on a
// stream: one predicate decides both (§8.2).
func TestChatStream959_AnAgentKeyGetsNoDisclosureAndNoMark(t *testing.T) {
	marker, _, ledger := testMarker()
	stub := &sseStub{model: "m", texts: []string{"x"}, resp: sseResponse("x", "stop")}
	s := NewServer(WithChatProvider(stub), WithAIMarker(marker))
	key := &persistence.APIKey{Name: persistence.TaskKeyNamePrefix + "t1", CreatedBy: "executor"}
	ctx := context.WithValue(context.Background(), identityKey, &auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: key}})
	rr := postStream(ctx, t, s, streamBody)
	if rr.Header().Get("AI-Disclosure") != "" || strings.Contains(rr.Body.String(), "ai_generated") || ledger.count() != 0 {
		t.Errorf("an agent key's stream was marked: header %q, ledger %d", rr.Header().Get("AI-Disclosure"), ledger.count())
	}
}

// ctxLedger refuses a write on a cancelled context, as a database would.
type ctxLedger struct{ memMarkLedger }

func (l *ctxLedger) Record(ctx context.Context, m persistence.AIOutputMark) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return l.memMarkLedger.Record(ctx, m)
}

// finishAfterLeaving completes normally after cancelling the request's
// context: a provider that finishes after the client hung up.
type finishAfterLeaving struct {
	sseStub
	leave context.CancelFunc
}

func (f *finishAfterLeaving) CompleteWithToolsStream(_ context.Context, _ []chat.Message, _ []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	onText("hello")
	f.leave()
	return f.resp, nil
}

// Review c138 F3: a provider that finishes after the client left takes the
// success path (§8.2), and the mark's ledger row must land with the spend.
func TestChatStream959_ASuccessAfterTheClientLeftIsStillLedgered(t *testing.T) {
	signer := aimark.NewSigner(make([]byte, 32))
	ledger := &ctxLedger{}
	marker := aimark.NewMarker(signer, ledger, func() string { return "test" }, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &finishAfterLeaving{sseStub: sseStub{model: "m", resp: sseResponse("hello", "stop")}, leave: cancel}
	postStream(ctx, t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), streamBody)
	if ledger.count() != 1 {
		t.Errorf("mark ledger rows %d, want 1: the row was written on the cancelled request context", ledger.count())
	}
}

// Review 06bd F1 (#960): a provider that returns a wrapped context.Canceled
// while the client is still there ends in an error frame, not silence.
func TestChatStream959_AProviderCancelWithTheClientThereIsAnError(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"ab"}, err: fmt.Errorf("upstream: %w", context.Canceled)}
	frames := sseFrames(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if e, _ := decodeFrame(t, frames[len(frames)-1])["error"].(map[string]any); e == nil {
		t.Errorf("frames %v: want an error frame", frames)
	}
}
