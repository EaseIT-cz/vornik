package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1668: the engine's call to a trading service was replaced in every
// test, so what it does with a refusal, a fault or a redirect was not shown.
func TestCallMCPTool_ReturnsTheToolsText_1668(t *testing.T) {
	var got struct {
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST /message", r.Method+" "+r.URL.Path)
		assert.Equal(t, "ibkr", r.Header.Get("X-Project-ID"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"result":{"content":[{"text":"{\"last\":7}"}]}}`))
	}))
	defer srv.Close()
	text, err := callMCPTool(context.Background(), srv.URL, "ibkr", "get_quote", map[string]any{"symbol": "SPY"})
	require.NoError(t, err)
	assert.Equal(t, `{"last":7}`, text)
	assert.Equal(t, "tools/call get_quote", got.Method+" "+got.Params.Name)
	assert.Equal(t, map[string]any{"symbol": "SPY"}, got.Params.Arguments)
}

func TestCallMCPTool_AFaultIsAnError_1668(t *testing.T) {
	elsewhere := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere++
		_, _ = w.Write([]byte(`{"result":{"content":[{"text":"x"}]}}`))
	}))
	defer target.Close()
	for name, c := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request)
		want   string
	}{
		"status": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, "get_quote returned 502"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		}, "get_quote returned 307"},
		"tool error":     {say(`{"result":{"isError":true,"content":[{"text":"{\"last\":7}"}]}}`), "empty or error result"},
		"empty result":   {say(`{"result":{"content":[]}}`), "empty or error result"},
		"protocol error": {say(`{"error":{"message":"unknown tool"}}`), "unknown tool"},
		"not JSON":       {say(`<html>`), "envelope"},
		"too long":       {say(`{"result":{"content":[{"text":"` + strings.Repeat("a", engineBodyCap) + `"}]}}`), "exceeds"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(c.answer))
			defer srv.Close()
			text, err := callMCPTool(context.Background(), srv.URL, "ibkr", "get_quote", nil)
			require.ErrorContains(t, err, c.want)
			assert.Empty(t, text)
		})
	}
	assert.Zero(t, elsewhere, "a redirect was followed")

	_, err := callMCPTool(context.Background(), "http://10.255.255.1:9", "ibkr", "get_quote", nil)
	require.ErrorContains(t, err, "dial guard", "a private address that is not this host")
}

func say(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}
