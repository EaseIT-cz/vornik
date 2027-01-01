package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/chat"
)

// TestChatCompletions_RequestOffSwitchesCachingOff — GitHub #1333,
// found at review. A request with cache_strategy.mode "off" must be
// sent upstream with no cache strategy stamped and no
// prompt_cache_key, even when the daemon-wide prompt_cache_mode is
// on. Previously the handler fell through to the daemon default.
func TestChatCompletions_RequestOffSwitchesCachingOff(t *testing.T) {
	stub := okStub()
	s := &Server{logger: zerolog.Nop(), chatProvider: stub, promptCacheMode: chat.CacheModeAuto}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}],"cache_strategy":{"mode":"off"}}`))
	req.Header.Set("X-Vornik-Project-ID", "assistant")
	req.Header.Set("X-Vornik-Role", "researcher")
	w := httptest.NewRecorder()
	s.ChatCompletions(w, asModelCaller(req))

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body.String())
	require.NotNil(t, stub.lastCtx)
	assert.Nil(t, chat.CacheStrategyFromContext(stub.lastCtx),
		"request off must stamp no cache strategy")
	assert.Empty(t, chat.PromptCacheKeyFromContext(stub.lastCtx),
		"request off must stamp no prompt_cache_key")
}
