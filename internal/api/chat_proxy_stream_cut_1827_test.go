package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// A caller, such as an agent, whose model's stream was cut off (#1827) gets the error the executor
// retries, and nothing of the half answer: no text and no tool call.
func TestChatProxy1827_ACutStreamIsARetryableErrorToTheAgent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"run_shell"}}`+"\n\n"+
			`data: {"type":"content_block_stop","index":0}`+"\n\n")
	}))
	defer upstream.Close()
	s := NewServer(WithChatProvider(chat.NewAnthropicClient(upstream.URL, "sk-ant-test", "claude-opus-5-6")))
	rec := httptest.NewRecorder()
	s.ChatCompletions(rec, asModelCaller(httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))))
	body := rec.Body.String()
	if rec.Code != http.StatusBadGateway || strings.Contains(body, "run_shell") {
		t.Fatalf("answered %d %s, want 502 and no tool call", rec.Code, body)
	}
	// The executor reads the error as text from the agent's result.
	if !chat.IsUpstreamInfraError(errText1827(body)) {
		t.Errorf("the executor would not retry %s", body)
	}
}

type errText1827 string

func (e errText1827) Error() string { return string(e) }
