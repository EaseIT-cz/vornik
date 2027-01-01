package chat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// GitHub #1381, journey 5: a server or a proxy between closed the stream in
// good order in the middle of the answer, and the person got "Yes, we" as the
// whole of it. A stream says that it is complete with a finish_reason or [DONE].
//
// Found at: e2e-lane, TestServicesTheChatStreamBreaksOff.
func TestClientStream_1381_AStreamThatJustEndsIsNotAnAnswer(t *testing.T) {
	const piece = `data: {"choices":[{"index":0,"delta":{"content":"Yes, we "}}]}` + "\n\n"
	for name, c := range map[string]struct {
		body     string
		complete bool
	}{
		"ends in the middle":     {piece, false},
		"nothing at all":         {"", false},
		"finish_reason, no DONE": {piece + `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n", true},
		"DONE, no finish_reason": {piece + "data: [DONE]\n\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			_, err := NewClient(srv.URL, "k", "m", WithHTTPClient(srv.Client())).CompleteWithToolsStream(
				context.Background(), []Message{{Role: "user", Content: "hi"}}, nil, nil)
			if c.complete && err != nil || !c.complete && !errors.Is(err, ErrRequestFailed) {
				t.Errorf("error %v; the answer is complete: %v", err, c.complete)
			}
		})
	}
}
