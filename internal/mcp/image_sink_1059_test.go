package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1059 (screenshot design §3, §4): a tools/call names its tool in
// X-Vornik-Tool, image items decode, and only a context with a sink keeps
// them.

func TestCallTool_NamesTheToolAndDecodesImages_1059(t *testing.T) {
	var mu sync.Mutex
	var gotTool string
	srv := clientCovSSEServer(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if !contains(body, "tools/call") {
			return false
		}
		mu.Lock()
		gotTool = r.Header.Get("X-Vornik-Tool")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "summary"},
			map[string]any{"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"},
		}}})
		return true
	})
	defer srv.Close()
	c, err := Connect(context.Background(), ServerConfig{Name: "scraper", Transport: "sse", URL: srv.URL}, zerolog.Nop())
	require.NoError(t, err)
	defer func() { _ = c.Close() }()

	res, err := c.CallTool(context.Background(), "web_screenshot", json.RawMessage(`{}`))
	require.NoError(t, err)
	mu.Lock()
	assert.Equal(t, "web_screenshot", gotTool)
	mu.Unlock()
	assert.Equal(t, "summary", res.Text(), "image items stay out of the text")
	require.Len(t, res.Content, 2)
	assert.Equal(t, ContentItem{Type: "image", Data: "iVBORw0KGgo=", MimeType: "image/png"}, res.Content[1])
}

func TestCollectImages_OnlyIntoASink_1059(t *testing.T) {
	res := &ToolResult{Content: []ContentItem{{Type: "text", Text: "t"}, {Type: "image", Data: "a"}, {Type: "image", Data: "b"}}}
	CollectImages(context.Background(), res) // no sink: nothing happens
	s := &ImageSink{}
	CollectImages(WithImageSink(context.Background(), s), res)
	got := s.Images()
	require.Len(t, got, 2)
	assert.Equal(t, []string{"a", "b"}, []string{got[0].Data, got[1].Data})
}
