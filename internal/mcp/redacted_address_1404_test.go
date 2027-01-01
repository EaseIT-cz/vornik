package mcp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

type brokenLine1404 struct{}

func (brokenLine1404) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

// GitHub #1404: an MCP server's address can hold a token in its path. Only the
// error of the first connection was cleaned; a later call that broke gave the
// whole address to the agent and to the log.
func TestCall_1404_AFailedCallDoesNotNameTheServersPath(t *testing.T) {
	var log bytes.Buffer
	c := &Client{
		config:     ServerConfig{Name: "ha", Transport: "streamable-http", URL: "http://ha.example:8123/private_SECRET"},
		logger:     zerolog.New(&log).Level(zerolog.DebugLevel),
		httpClient: &http.Client{Transport: brokenLine1404{}},
	}
	_, streamable := c.callStreamableHTTP(context.Background(), "tools/call", map[string]any{})
	c.config.Transport = "sse"
	_, sse := c.callSSE(context.Background(), "tools/call", map[string]any{})
	for name, err := range map[string]error{"streamable-http": streamable, "sse": sse} {
		if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "ha.example:8123") || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: error %v, want the host and the cause without the path", name, err)
		}
	}
	c.config.URL += "\n" // pasted with its line break
	_, streamable = c.callStreamableHTTP(context.Background(), "tools/call", map[string]any{})
	_, sse = c.callSSE(context.Background(), "tools/call", map[string]any{})
	c.config.Transport = "streamable-http"
	for name, err := range map[string]error{"streamable-http": streamable, "sse": sse, "notify": c.notify("n", nil)} {
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: error %v, want one without the path", name, err)
		}
	}
	c.config.URL = strings.TrimSpace(c.config.URL)
	if err := c.notify("notifications/initialized", nil); err != nil {
		t.Fatal(err)
	}
	if log.Len() == 0 || strings.Contains(log.String(), "SECRET") {
		t.Errorf("log %q, want the failure without the path", log.String())
	}
}
