package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// GitHub #1010, through the manager's real call path (Execute over the
// streamable-http transport): a connected server that stops answering is
// counted call by call, and a call that completes clears the count. The
// 2026-12-04 scraper wedge had exactly this shape (#1008).
func TestCallHealth1010_ExecuteCountsAWedgedServerAndClearsOnRecovery(t *testing.T) {
	var answering atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !answering.Load() {
			time.Sleep(time.Second) // wedged: the request never gets an answer in time
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer srv.Close()

	c := newFakeClient(ServerConfig{Name: "scraper", Transport: "streamable-http", URL: srv.URL}, []Tool{{Name: "web_fetch"}})
	c.httpClient = &http.Client{Timeout: 50 * time.Millisecond}
	m := NewManager(zerolog.Nop())
	m.mu.Lock()
	m.clients["assistant"] = map[string]*Client{"scraper": c}
	m.mu.Unlock()

	for i := 0; i < 3; i++ {
		if _, err := m.Execute(context.Background(), "assistant", "mcp__scraper__web_fetch", `{"url":"https://example.com"}`); err == nil {
			t.Fatal("a wedged server answered")
		}
	}
	got := m.CallHealth()
	if len(got) != 1 || got[0].ConsecutiveFailures != 3 || got[0].LastCause != "timeout" || !got[0].LastSuccess.IsZero() {
		t.Fatalf("after three wedged calls: %+v", got)
	}
	answering.Store(true)
	// The recovery call is about clearing the count, not timing: the 50 ms
	// bound that makes the wedged calls time out is too tight for a real
	// answer under CI load (CI run 48622434827, 2026-12-10: the recovered
	// call itself hit the 50 ms deadline).
	c.httpClient = &http.Client{Timeout: 10 * time.Second}
	if _, err := m.Execute(context.Background(), "assistant", "mcp__scraper__web_fetch", `{"url":"https://example.com"}`); err != nil {
		t.Fatalf("the recovered server failed: %v", err)
	}
	if got := m.CallHealth(); got[0].ConsecutiveFailures != 0 || got[0].LastSuccess.IsZero() {
		t.Fatalf("a completed call did not clear the count: %+v", got)
	}
}
