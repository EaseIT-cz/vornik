package api

// GitHub #959, OpenAI chat proxy design §8.2 "Writes block the provider":
// what happens when a streaming client stops reading without closing, on a
// real server with a write timeout. Measured here rather than inferred.

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
)

// floodStub calls back with ever-growing text until its context ends or n
// callbacks have run, then returns a normal response.
type floodStub struct {
	n       int
	ctxDone chan bool
}

func (f *floodStub) Complete(_ context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	return nil, nil
}
func (f *floodStub) CompleteWithTools(_ context.Context, _ []chat.Message, _ []chat.Tool) (*chat.ChatResponse, error) {
	return nil, nil
}
func (f *floodStub) CompleteWithToolsStream(ctx context.Context, _ []chat.Message, _ []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	var acc strings.Builder
	chunk := strings.Repeat("x", 64*1024)
	for i := 0; i < f.n; i++ {
		if ctx.Err() != nil {
			f.ctxDone <- true
			return nil, ctx.Err()
		}
		acc.WriteString(chunk)
		onText(acc.String())
	}
	f.ctxDone <- false
	return sseResponse(acc.String(), "stop"), nil
}
func (f *floodStub) Model() string              { return "m" }
func (f *floodStub) SetMetrics(_ *chat.Metrics) {}

func TestChatStream959_AStalledClientIsCutByTheWriteTimeout(t *testing.T) {
	stub := &floodStub{n: 400, ctxDone: make(chan bool, 1)} // 400 x 64 KiB = 25 MiB of deltas
	s := NewServer(WithChatProvider(stub))
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ChatCompletions(w, asModelCaller(r)) }), WriteTimeout: 500 * time.Millisecond}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	body := streamBody
	_, _ = conn.Write([]byte("POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n" + body))
	// Read the status line, then stop reading.
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "200") {
		t.Fatalf("status line %q, %v", line, err)
	}
	select {
	case cancelled := <-stub.ctxDone:
		if !cancelled {
			t.Fatalf("the provider ran to completion: the write timeout did not cancel the request's context")
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the provider call was still running 20 s after the client stopped reading")
	}
}
