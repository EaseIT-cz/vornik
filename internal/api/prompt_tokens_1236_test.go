package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
)

func cachedReply1236() *chat.ChatResponse {
	resp := &chat.ChatResponse{Model: "m"}
	resp.Usage.PromptTokens, resp.Usage.CacheReadTokens, resp.Usage.CacheCreationTokens = 150, 800, 50
	resp.Usage.CompletionTokens, resp.Usage.TotalTokens = 5, 1005
	return resp
}

// GitHub #1236: the daemon counts cached input apart; an OpenAI client expects
// it inside prompt_tokens. The reply says both, and a Vornik behind this one
// reads the same split back.
func TestPromptTokens1236_TheOpenAIReplyRoundTrips(t *testing.T) {
	resp := cachedReply1236()
	raw, err := json.Marshal(openAIChatDialect{}.bufferedBody(resp, nil))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Usage struct {
			Prompt  int `json:"prompt_tokens"`
			Fresh   int `json:"fresh_prompt_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		}
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if u := wire.Usage; u.Prompt != 1000 || u.Fresh != 150 || u.Details.Cached != 800 {
		t.Errorf("wire usage %+v", u)
	}
	if resp.Usage.PromptTokens != 150 || resp.Usage.FreshPromptTokens != nil {
		t.Error("writing the reply changed the daemon's own counts, which are recorded after it")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Replace(raw, []byte(`"choices":null`), []byte(`"choices":[{"message":{"role":"assistant","content":"ok"}}]`), 1))
	}))
	defer srv.Close()
	got, err := chat.NewClient(srv.URL, "k", "m").Complete(context.Background(), []chat.Message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if g, w := got.Usage, resp.Usage; g.PromptTokens != w.PromptTokens || g.CacheReadTokens != w.CacheReadTokens || g.CacheCreationTokens != w.CacheCreationTokens {
		t.Errorf("read back %+v, want %+v", g, w)
	}
}

// The context tier measures the whole input, whatever a cache served.
func TestPromptTokens1236_TheContextTierCountsCachedInput(t *testing.T) {
	s := &Server{chatContextBudget: 1000}
	if _, headroom, ok := s.observeContextTier("p", cachedReply1236()); !ok || headroom != 0 {
		t.Errorf("headroom %v (%v), want 0: 1000 of 1000 tokens are used", headroom, ok)
	}
}

// An agent image older than #1236 reports the whole input as prompt_tokens.
func TestPromptTokens1236_AnOlderAgentsReportIsSplit(t *testing.T) {
	for mark, want := range map[string]int64{"": 150, `"prompt_tokens_exclude_cache":true,`: 1000} {
		repo := &capturingLLMUsageRepo{}
		body := `{"usage_id":"u","project_id":"p","role":"coder","model":"m",` + mark +
			`"prompt_tokens":1000,"cache_creation_tokens":50,"cache_read_tokens":800,"completion_tokens":5}`
		rec := httptest.NewRecorder()
		NewServer(WithLogger(zerolog.Nop()), WithLLMUsageRepository(repo)).
			IngestLLMUsage(rec, httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", bytes.NewBufferString(body)))
		if rec.Code != http.StatusNoContent || repo.row == nil {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		if repo.row.PromptTokens != want {
			t.Errorf("mark %q: recorded %d fresh tokens, want %d", mark, repo.row.PromptTokens, want)
		}
	}
}
