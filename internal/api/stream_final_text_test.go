package api

// Release audit addendum 2026-11-29 (review 5364 F3): a stream must deliver
// the provider's final text. Text the final response holds past the last
// callback was dropped on the OpenAI stream, and the Ollama stream sent no
// text at all for a provider that never called back.

import (
	"context"
	"strings"
	"testing"
)

func sseText(t *testing.T, body string) (string, bool) {
	t.Helper()
	var text strings.Builder
	done := false
	for _, f := range sseFrames(t, body) {
		if f == "[DONE]" {
			done = true
			continue
		}
		if c := choice0(t, decodeFrame(t, f)); c != nil {
			if d, ok := c["delta"].(map[string]any); ok {
				if s, ok := d["content"].(string); ok {
					text.WriteString(s)
				}
			}
		}
	}
	return text.String(), done
}

func TestStreamFinalText_OpenAISendsTheTailPastTheLastCallback(t *testing.T) {
	stub := &sseStub{model: "m", texts: []string{"ab"}, resp: sseResponse("abcd", "stop")}
	got, done := sseText(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if got != "abcd" || !done {
		t.Errorf("text %q done %v, want abcd then [DONE]", got, done)
	}
}

func TestStreamFinalText_OpenAIAFinalTextThatDoesNotExtendTheStreamFinishes(t *testing.T) {
	// A final text that is not an extension (a provider that trims it) adds
	// nothing and is not a restart: the reply ends normally.
	stub := &sseStub{model: "m", texts: []string{"hello "}, resp: sseResponse("hello", "stop")}
	got, done := sseText(t, postStream(context.Background(), t, NewServer(WithChatProvider(stub)), streamBody).Body.String())
	if got != "hello " || !done {
		t.Errorf("text %q done %v, want what was streamed then [DONE]", got, done)
	}
}

func TestStreamFinalText_OllamaSendsTheTail(t *testing.T) {
	for path, body := range map[string]string{"/api/chat": ollamaChatBody, "/api/generate": ollamaGenBody} {
		for name, texts := range map[string][]string{"after a callback": {"ab"}, "with no callback": nil} {
			t.Run(path+" "+name, func(t *testing.T) {
				stub := &sseStub{model: "m", texts: texts, resp: sseResponse("abcd", "stop")}
				lines := ndjsonLines(t, ollamaStream(context.Background(), t, NewServer(WithChatProvider(stub)), path, body).Body.String())
				if got := sentText(lines); got != "abcd" {
					t.Errorf("text %q, want abcd", got)
				}
				if d, _ := lines[len(lines)-1]["done"].(bool); !d {
					t.Errorf("last line %v, want done", lines[len(lines)-1])
				}
			})
		}
	}
}
