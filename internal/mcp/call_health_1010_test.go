package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// GitHub #1010 (MCP failed-connect recovery design, amendment 2026-12-04):
// which call failures count against a connected server, and the per-server
// record the doctor reads. Incident 2026-12-04 (#1008): 35 scraper calls
// timed out over three hours and nothing reported it.

// The literal error the real HTTP client returns when a server never
// answers (review 0764 F1): this is the incident's shape.
func TestCallFailureClass1010_RealHTTPTimeoutAndRefusal(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(time.Second) }))
	defer hang.Close()
	_, err := (&http.Client{Timeout: 50 * time.Millisecond}).Post(hang.URL+"/message", "application/json", strings.NewReader("{}"))
	if got := callFailureClass(context.Background(), fmt.Errorf("sse request: %w", err)); got != "timeout" {
		t.Fatalf("an HTTP client timeout: %q, want timeout (%v)", got, err)
	}
	_, err = http.Get("http://127.0.0.1:1/")
	if got := callFailureClass(context.Background(), err); got != "connection" {
		t.Fatalf("a refused connection: %q, want connection (%v)", got, err)
	}
}

func TestCallFailureClass1010_WhatDoesNotCount(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"success", context.Background(), nil, ""},
		{"the caller cancelled", cancelled, context.Canceled, ""},
		{"the caller's own deadline ended", expired, fmt.Errorf("the call ended (%w) while MCP server %q was being dialled", context.DeadlineExceeded, "s"), ""},
		{"a refusal (the read gate)", context.Background(), errors.New("agent read gate: tool not held"), ""},
		{"a pending server's plain message", context.Background(), errors.New("MCP server \"s\" is reconnecting"), ""},
		{"a stdio server timed out", context.Background(), fmt.Errorf("mcp server s did not answer tools/call within 2m0s: %w", context.DeadlineExceeded), "timeout"},
		{"a reset connection", context.Background(), fmt.Errorf("read: %w", syscall.ECONNRESET), "connection"},
		{"an unexpected EOF", context.Background(), fmt.Errorf("decode: %w", io.ErrUnexpectedEOF), "connection"},
		{"a stdio server that could not be restarted", context.Background(), fmt.Errorf("x: %w", errServerDown), "connection"},
	}
	for _, c := range cases {
		if got := callFailureClass(c.ctx, c.err); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCallHealth1010_ConsecutiveFailuresAndReset(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 5, 0, 0, time.UTC)
	h := newCallHealth(func() time.Time { return now })
	for i := 0; i < 3; i++ {
		h.record("assistant", "scraper", "timeout", false)
	}
	got := h.snapshot()
	if len(got) != 1 || got[0].ConsecutiveFailures != 3 || got[0].LastCause != "timeout" ||
		!got[0].LastSuccess.IsZero() || !got[0].LastFailure.Equal(now) {
		t.Fatalf("after three timeouts: %+v", got)
	}
	h.record("assistant", "scraper", "", true) // a completed call (is_error included)
	if got := h.snapshot(); got[0].ConsecutiveFailures != 0 || !got[0].LastSuccess.Equal(now) {
		t.Fatalf("a success did not reset: %+v", got)
	}
	h.record("assistant", "scraper", "", false) // a failure that does not count
	if got := h.snapshot(); got[0].ConsecutiveFailures != 0 {
		t.Fatalf("an uncounted failure changed the count: %+v", got)
	}
	h.record("other", "scraper", "connection", false)
	if got := h.snapshot(); len(got) != 2 {
		t.Fatalf("projects are not kept apart: %+v", got)
	}
}
