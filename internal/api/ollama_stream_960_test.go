package api

// GitHub #960 (found 2026-11-29 in the #959 reviews): the Ollama-compatible
// stream fails the way Ollama's own server does (an HTTP status before any
// text, an {"error"} line and no done after it), marks the text a cut stream
// sent, ends a rewritten stream instead of resending it, and writes nothing
// after a client leaves (Ollama compat design, change 2026-11-29).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

func ollamaStream(ctx context.Context, t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	rr := httptest.NewRecorder()
	if path == "/api/generate" {
		s.OllamaGenerate(rr, asModelCaller(req))
	} else {
		s.OllamaChat(rr, asModelCaller(req))
	}
	return rr
}

func ndjsonLines(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func sentText(lines []map[string]any) string {
	var b strings.Builder
	for _, l := range lines {
		if m, ok := l["message"].(map[string]any); ok {
			if c, ok := m["content"].(string); ok {
				b.WriteString(c)
			}
		}
		if r, ok := l["response"].(string); ok {
			b.WriteString(r)
		}
	}
	return b.String()
}

const ollamaChatBody = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
const ollamaGenBody = `{"model":"m","prompt":"hi"}`

func TestOllamaStream960_AnErrorBeforeTextIsAnHTTPError(t *testing.T) {
	for path, body := range map[string]string{"/api/chat": ollamaChatBody, "/api/generate": ollamaGenBody} {
		t.Run(path, func(t *testing.T) {
			stub := &sseStub{model: "m", err: errors.New("upstream exploded")}
			rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub)), path, body)
			if rr.Code != http.StatusBadGateway {
				t.Fatalf("status %d, want 502; body %s", rr.Code, rr.Body.String())
			}
			if ct := rr.Header().Get("Content-Type"); strings.Contains(ct, "ndjson") {
				t.Errorf("Content-Type %q: nothing should have been streamed", ct)
			}
			if !strings.Contains(rr.Body.String(), "PROVIDER_ERROR") || strings.Contains(rr.Body.String(), "exploded") {
				t.Errorf("body %s: want the code, not the provider's text", rr.Body.String())
			}
		})
	}
}

func TestOllamaStream960_AnErrorAfterTextIsAnErrorLineWithTheMarkAndNoDone(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"par", "partial"}, err: errors.New("upstream exploded")}
	rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), "/api/chat", ollamaChatBody)
	lines := ndjsonLines(t, rr.Body.String())
	last := lines[len(lines)-1]
	msg, _ := last["error"].(string)
	if !strings.HasPrefix(msg, "PROVIDER_ERROR") || strings.Contains(msg, "exploded") {
		t.Errorf("last line %v: want an error line starting with the code", last)
	}
	if _, hasDone := last["done"]; hasDone {
		t.Errorf("the error line has done: a client reading done would take a cut stream as finished")
	}
	g, _ := last["ai_generated"].(map[string]any)
	compact, _ := g["mark"].(string)
	if compact == "" {
		t.Fatalf("the error line has no mark over the text sent: %v", last)
	}
	checkMark(t, compact, "partial", "ollama_api", signer)
}

func TestOllamaStream960_ARewriteEndsTheStreamInsteadOfResending(t *testing.T) {
	marker, signer, _ := testMarker()
	stub := &sseStub{model: "m", texts: []string{"abc", "ax"}, resp: sseResponse("ax", "stop")}
	rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), "/api/chat", ollamaChatBody)
	lines := ndjsonLines(t, rr.Body.String())
	if got := sentText(lines); got != "abc" {
		t.Errorf("text sent %q, want abc only (no resend)", got)
	}
	last := lines[len(lines)-1]
	if msg, _ := last["error"].(string); !strings.HasPrefix(msg, "STREAM_RESTARTED") {
		t.Errorf("last line %v, want STREAM_RESTARTED", last)
	}
	g, _ := last["ai_generated"].(map[string]any)
	compact, _ := g["mark"].(string)
	if compact == "" {
		t.Fatalf("the restart line has no mark (computed on the cancelled call?): %v", last)
	}
	checkMark(t, compact, "abc", "ollama_api", signer)
}

func TestOllamaStream960_TheSameTextTwiceIsNotARestart(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"ab", "ab", "abc"}, resp: sseResponse("abc", "stop")}
	lines := ndjsonLines(t, ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub)), "/api/chat", ollamaChatBody).Body.String())
	if got := sentText(lines); got != "abc" {
		t.Errorf("text %q, want abc", got)
	}
	if done, _ := lines[len(lines)-1]["done"].(bool); !done {
		t.Errorf("last line %v, want done:true", lines[len(lines)-1])
	}
}

func TestOllamaStream960_ADisconnectWritesNoErrorLine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stub := &sseStub{model: "m", texts: []string{"a", "ab"}, resp: sseResponse("ab", "stop"),
		before: func(_ context.Context, i int) {
			if i == 1 {
				cancel()
			}
		}}
	rr := ollamaStream(ctx, t, NewServer(WithChatProvider(stub)), "/api/chat", ollamaChatBody)
	for _, l := range ndjsonLines(t, rr.Body.String()) {
		if _, ok := l["error"]; ok {
			t.Errorf("an error line after the client left: %v", l)
		}
		if done, _ := l["done"].(bool); done {
			t.Errorf("a done line after the client left: %v", l)
		}
	}
}

func TestOllamaStream960_AToolOnlyStreamIsOneMarkedDoneLine(t *testing.T) {
	marker, _, _ := testMarker()
	call := chat.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name = "shell"
	call.Function.Arguments = `{"command":"ls"}`
	stub := &sseStub{model: "m", resp: sseResponse("", "tool_calls", call)}
	rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub), WithAIMarker(marker)), "/api/chat", ollamaChatBody)
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "ndjson") {
		t.Errorf("Content-Type %q, want NDJSON", ct)
	}
	lines := ndjsonLines(t, rr.Body.String())
	if len(lines) != 1 {
		t.Fatalf("lines %v, want one done line", lines)
	}
	if done, _ := lines[0]["done"].(bool); !done {
		t.Errorf("line %v, want done:true", lines[0])
	}
	if m, _ := lines[0]["message"].(map[string]any); m == nil || m["tool_calls"] == nil {
		t.Errorf("line %v, want the tool calls", lines[0])
	}
}

// Review 06bd F1: a provider that returns a wrapped context.Canceled while
// the client is still there is an error, not a silent disconnect.
func TestOllamaStream960_AProviderCancelWithTheClientThereIsAnError(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"ab"}, err: fmt.Errorf("upstream: %w", context.Canceled)}
	rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub)), "/api/chat", ollamaChatBody)
	lines := ndjsonLines(t, rr.Body.String())
	if _, ok := lines[len(lines)-1]["error"]; !ok {
		t.Errorf("last line %v: want an error line, not a silent end", lines[len(lines)-1])
	}
}

// Review 06bd F2: an error before any text keeps the 240-byte cut on the
// HTTP error's message, with the code first.
func TestOllamaStream960_AnErrorBeforeTextKeepsTheCut(t *testing.T) {
	longModel := strings.Repeat("z", 1000)
	stub := &sseStub{model: "m", err: &chat.ModelUnhealthyError{Route: "r", Model: longModel, State: "open"}}
	rr := ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub)), "/api/chat", ollamaChatBody)
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rr.Body.String(), err)
	}
	if body.Error.Code != "MODEL_UNHEALTHY" || strings.Contains(body.Error.Message, longModel) || !strings.HasSuffix(body.Error.Message, "…") {
		t.Errorf("error %+v: want the code and a cut message", body.Error)
	}
}
