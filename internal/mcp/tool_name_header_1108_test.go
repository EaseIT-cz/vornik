package mcp

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// GitHub #1108 item 9 (2026.12.3 audit, review of #1059): X-Vornik-Tool
// carried a server-advertised tool name of any length and any bytes. The
// header is now set only for a name of 1-128 characters from the MCP
// tool-name alphabet (A-Z a-z 0-9 _ - .); any other name sends no header,
// and the receiver applies its default body limit.
func TestSetToolNameHeader_OnlySafeNames_1108Item9(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"web_screenshot", "web_screenshot"},
		{"scraper.web-screenshot_2", "scraper.web-screenshot_2"},
		{strings.Repeat("a", 128), strings.Repeat("a", 128)},
		{strings.Repeat("a", 129), ""},
		{"", ""},
		{"bad name", ""},
		{"bad\r\nX-Other: 1", ""},
		{"naïve", ""},
	}
	for _, tc := range cases {
		req, _ := http.NewRequest(http.MethodPost, "http://example.invalid", nil)
		ctx := context.WithValue(context.Background(), toolNameHeaderKey{}, tc.name)
		setToolNameHeader(ctx, req)
		assert.Equal(t, tc.want, req.Header.Get("X-Vornik-Tool"), "name %q", tc.name)
	}
}
