package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/mediahandles"
)

// GitHub #1059 (design 2026-12-10-scraper-web-screenshot §3, §4, §8): the
// MCP proxy checks web_screenshot's images on the write path and hands them
// to a bridge that can write files, under a header-chosen body limit.

const shotTool = "mcp__scraper__web_screenshot"

func pngOf(t *testing.T, h int) string {
	t.Helper()
	const w = 40
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, 0, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// shotExecutor answers like the scraper through the manager: a text summary,
// with its image items collected into the call's sink.
type shotExecutor struct {
	text   string
	images []mcp.ContentItem
	args   string
}

func (e *shotExecutor) Tools(string) []chat.Tool { return nil }

func (e *shotExecutor) Execute(ctx context.Context, _, _ string, args string) (string, error) {
	e.args = args
	mcp.CollectImages(ctx, &mcp.ToolResult{Content: append([]mcp.ContentItem{{Type: "text", Text: e.text}}, e.images...)})
	return e.text, nil
}

func summaryFor(dims ...[2]int) string {
	parts := make([]string, len(dims))
	for i, d := range dims {
		parts[i] = fmt.Sprintf(`{"index":%d,"width":%d,"height":%d,"format":"png"}`, i+1, d[0], d[1])
	}
	return `{"final_url":"https://example.com/","images":[` + strings.Join(parts, ",") + `]}`
}

func shotCall(t *testing.T, s *Server, args string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"name":"` + shotTool + `","arguments":` + args + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/assistant/mcp/tools/call", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.CallMCPTool(rec, req)
	return rec
}

func TestScreenshot_FilesForABridgeThatCanWrite_1059(t *testing.T) {
	e := &shotExecutor{text: summaryFor([2]int{40, 30}, [2]int{40, 20})}
	e.images = []mcp.ContentItem{{Type: "image", Data: pngOf(t, 30), MimeType: "image/png"}, {Type: "image", Data: pngOf(t, 20), MimeType: "image/png"}}
	s := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(e))
	rec := shotCall(t, s, `{"url":"https://example.com/","name":"hero"}`, map[string]string{bridgeFilesHeader: "1", "X-Vornik-Tool": shotTool})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp CallMCPToolResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Files, 2)
	assert.Equal(t, BridgeFile{Index: 1, Stem: "hero", Format: "png", Data: e.images[0].Data}, resp.Files[0])
	assert.NotContains(t, resp.Text, e.images[0].Data, "image bytes never reach the text")
	// The ceilings ride on the call so the scraper captures within them.
	assert.Contains(t, e.args, `"ceilings":{"max_bytes":5242880,"max_edge_px":4096,"max_tiles":8,"max_total_bytes":16777216}`)
}

func TestScreenshot_OldBridgeGetsNoFilesAndANote_1059(t *testing.T) {
	e := &shotExecutor{text: summaryFor([2]int{40, 30})}
	e.images = []mcp.ContentItem{{Type: "image", Data: pngOf(t, 30)}}
	s := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(e))
	rec := shotCall(t, s, `{"url":"https://example.com/"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var resp CallMCPToolResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.Files)
	assert.Contains(t, resp.Text, "too old to receive screenshots")
}

func TestScreenshot_TheHeaderOnAnotherToolChangesNothing_1059(t *testing.T) {
	f := &fakeMCPExecutor{executeRet: "plain"}
	s := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(f))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/assistant/mcp/tools/call", strings.NewReader(`{"name":"mcp__scraper__web_fetch","arguments":{"url":"https://example.com/"}}`))
	req.Header.Set(bridgeFilesHeader, "1")
	rec := httptest.NewRecorder()
	s.CallMCPTool(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"text":"plain"}`, rec.Body.String())
	assert.NotContains(t, f.lastArgsJSON, "ceilings")
}

func TestScreenshot_TheProxyRefusesImagesThatDisagree_1059(t *testing.T) {
	c := config.ScreenshotCeilingsConfig{}.Effective()
	good := pngOf(t, 30)
	cases := map[string]struct {
		text   string
		images []mcp.ContentItem
		want   string
	}{
		"count":      {summaryFor([2]int{40, 30}, [2]int{40, 30}), []mcp.ContentItem{{Type: "image", Data: good}}, "described 2 images and sent 1"},
		"dimensions": {summaryFor([2]int{41, 30}), []mcp.ContentItem{{Type: "image", Data: good}}, "described as 41x30"},
		"not image":  {summaryFor([2]int{40, 30}), []mcp.ContentItem{{Type: "image", Data: base64.StdEncoding.EncodeToString([]byte("GIF89a not really"))}}, "does not decode"},
		"not base64": {summaryFor([2]int{40, 30}), []mcp.ContentItem{{Type: "image", Data: "%%%"}}, "not base64"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := screenshotFiles(tc.text, tc.images, "screenshot", c)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	low := c
	low.MaxBytes = 10
	_, err := screenshotFiles(summaryFor([2]int{40, 30}), []mcp.ContentItem{{Type: "image", Data: good}}, "screenshot", low)
	require.ErrorContains(t, err, "over the ceiling")
	total := c
	total.MaxTotalBytes = 10
	_, err = screenshotFiles(summaryFor([2]int{40, 30}), []mcp.ContentItem{{Type: "image", Data: good}}, "screenshot", total)
	require.ErrorContains(t, err, "per-call total")
}

func TestScreenshot_ArgumentsAboveACeilingOrABadStemAreRefused_1059(t *testing.T) {
	c := config.ScreenshotCeilingsConfig{MaxBytes: 2 << 20}.Effective()
	_, _, err := prepareScreenshotArgs(`{"url":"https://e.com/","max_bytes":10485760}`, c)
	require.ErrorContains(t, err, "ceiling of 2 MiB")
	for _, stem := range []string{"../x", "Shot", strings.Repeat("a", 41), ""} {
		_, _, err := prepareScreenshotArgs(`{"url":"https://e.com/","name":`+fmt.Sprintf("%q", stem)+`}`, c)
		require.Error(t, err, "stem %q", stem)
	}
	args, stem, err := prepareScreenshotArgs(`{"url":"https://e.com/","name":"hero-2"}`, c)
	require.NoError(t, err)
	assert.Equal(t, "hero-2", stem)
	assert.Contains(t, args, `"max_bytes":2097152`)
}

func TestScreenshot_BodyLimitIsChosenByTheHeader_1059(t *testing.T) {
	big := strings.Repeat("A", 5<<20)
	e := &shotExecutor{text: summaryFor()}
	s := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(e))
	bundle := `{"entry":"index.html","bundle":[{"path":"index.html","data":"` + big + `"}]}`
	rec := shotCall(t, s, bundle, map[string]string{"X-Vornik-Tool": shotTool})
	assert.Equal(t, http.StatusOK, rec.Code, "a 5 MiB body naming web_screenshot is read")
	rec = shotCall(t, s, bundle, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "without the header the 1 MiB limit holds")

	f := &fakeMCPExecutor{executeRet: "x"}
	s2 := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(f))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/assistant/mcp/tools/call", strings.NewReader(`{"name":"mcp__scraper__web_fetch","arguments":{"pad":"`+big+`"}}`))
	req.Header.Set("X-Vornik-Tool", shotTool)
	rec = httptest.NewRecorder()
	s2.CallMCPTool(rec, req)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "a large body for another tool is refused")
	assert.Empty(t, f.lastTool, "and never reaches the executor")
}

// The media-handle extractor leaves a web_screenshot result alone: it is not
// a source, even when its text quotes a data URI copied from the page.
func TestScreenshot_MediaHandleExtractorLeavesItAlone_1059(t *testing.T) {
	text := `{"title":"data:image/png;base64,QUFBQUFBQUFBQUFB","images":[{"index":1,"width":40,"height":30,"format":"png"}]}`
	e := &shotExecutor{text: text, images: []mcp.ContentItem{{Type: "image", Data: pngOf(t, 30)}}}
	store := mediahandles.New(mediahandles.Options{Sources: []string{"mcp__scraper__encode_image"}})
	s := NewServer(WithLogger(zerolog.Nop()), WithMCPExecutor(e), WithMediaHandles(store))
	rec := shotCall(t, s, `{"url":"https://example.com/"}`, map[string]string{bridgeFilesHeader: "1"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp CallMCPToolResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, text, resp.Text)
	assert.Len(t, resp.Files, 1)
}

// Review 201e: a huge number is refused, not converted past the check.
func TestScreenshot_AHugeNumberIsRefused_1059(t *testing.T) {
	_, _, err := prepareScreenshotArgs(`{"url":"https://e.com/","max_bytes":1e30}`, config.ScreenshotCeilingsConfig{}.Effective())
	require.ErrorContains(t, err, "above this Vornik's ceiling")
}
