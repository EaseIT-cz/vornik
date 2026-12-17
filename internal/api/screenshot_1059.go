package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg" // registers the JPEG decoder for image.DecodeConfig
	_ "image/png"  // registers the PNG decoder for image.DecodeConfig
	"net/http"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mcp"
)

// web_screenshot in the MCP proxy (design https://docs.vornik.io
// 2026-12-10-scraper-web-screenshot-design.md §3 and §4, GitHub #1059).
//
// The proxy is the write-path guard: the agent's bridge writes what it
// returns into the step's workspace, so every image is decoded and checked
// here before it leaves, and the daemon names no files (the bridge does,
// from the validated stem).

// screenshotArgsBytes fits a 4 MiB page bundle as base64 in JSON (5.33 MiB)
// plus the other arguments (design §4). Only a call whose X-Vornik-Tool
// header names web_screenshot gets it; every other tool keeps
// maxMCPArgsBytes.
const screenshotArgsBytes = 6 << 20

// bridgeFilesHeader is the capability header a bridge that can write
// screenshot files sends on every call (design §3 step 2).
const bridgeFilesHeader = "X-Vornik-Bridge-Files"

// screenshotTooOldNote is appended when the caller's bridge cannot write files.
const screenshotTooOldNote = "\n\nNote: the agent image is too old to receive screenshots; no image was saved."

var screenshotStemRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// BridgeFile is one screenshot the bridge writes to artifacts/out/ as
// <stem>-<n>.<format>, with n chosen by the bridge.
type BridgeFile struct {
	Index  int    `json:"index"`
	Stem   string `json:"stem"`
	Format string `json:"format"` // png or jpg
	Data   string `json:"data"`   // base64
}

// isScreenshotTool reports whether a qualified (mcp__server__tool) or bare
// tool name is web_screenshot.
func isScreenshotTool(name string) bool {
	return name == "web_screenshot" || strings.HasSuffix(name, "__web_screenshot")
}

// mcpArgsLimit chooses the body limit from the X-Vornik-Tool header, read
// before the body is.
func mcpArgsLimit(r *http.Request) int64 {
	if isScreenshotTool(r.Header.Get("X-Vornik-Tool")) {
		return screenshotArgsBytes
	}
	return maxMCPArgsBytes
}

// screenshotCeilings returns the server's ceilings, the built-in ones when
// none were configured.
func (s *Server) screenshotCeilings() config.ScreenshotCeilings {
	if s.screenshotLimits.MaxEdgePx == 0 {
		return config.ScreenshotCeilingsConfig{}.Effective()
	}
	return s.screenshotLimits
}

// WithScreenshotCeilings installs the operator's web_screenshot ceilings.
func WithScreenshotCeilings(c config.ScreenshotCeilings) ServerOption {
	return func(s *Server) { s.screenshotLimits = c }
}

// prepareScreenshotArgs refuses an agent value above a ceiling, naming the
// ceiling, checks the stem, and sets the effective ceilings on the call so
// the scraper captures within them. It returns the new arguments and the
// stem.
func prepareScreenshotArgs(args string, c config.ScreenshotCeilings) (string, string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(args), &m); err != nil || m == nil {
		return "", "", fmt.Errorf("web_screenshot: the arguments are not a JSON object")
	}
	for _, k := range []struct {
		key   string
		limit int
		unit  string
	}{
		{"max_edge_px", c.MaxEdgePx, "px"},
		{"max_bytes", c.MaxBytes, "bytes"},
		{"max_tiles", c.MaxTiles, "tiles"},
	} {
		raw, present := m[k.key]
		if !present {
			continue
		}
		v, ok := raw.(float64)
		if !ok {
			// Refused here, naming the argument, rather than by the
			// scraper's schema (GitHub #1108 item 12).
			return "", "", fmt.Errorf("web_screenshot: %s must be a number (this Vornik's ceiling is %s)", k.key, humanLimit(k.limit, k.unit))
		}
		// Compared as floats: a huge JSON number does not convert to int
		// reliably (review 201e).
		if v > float64(k.limit) {
			return "", "", fmt.Errorf("web_screenshot: %s %.0f is above this Vornik's ceiling of %s", k.key, v, humanLimit(k.limit, k.unit))
		}
	}
	stem := "screenshot"
	if v, ok := m["name"]; ok {
		str, _ := v.(string)
		if !screenshotStemRE.MatchString(str) {
			return "", "", fmt.Errorf("web_screenshot: name must match [a-z0-9-]{1,40}")
		}
		stem = str
	}
	m["ceilings"] = map[string]int{
		"max_edge_px":     c.MaxEdgePx,
		"max_bytes":       c.MaxBytes,
		"max_tiles":       c.MaxTiles,
		"max_total_bytes": c.MaxTotalBytes,
	}
	out, err := json.Marshal(m)
	if err != nil {
		return "", "", err
	}
	return string(out), stem, nil
}

func humanLimit(v int, unit string) string {
	if unit == "bytes" && v%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", v>>20)
	}
	return fmt.Sprintf("%d %s", v, unit)
}

// screenshotSummary is the part of the scraper's text the proxy checks.
type screenshotSummary struct {
	Images []struct {
		Index  int    `json:"index"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Format string `json:"format"`
	} `json:"images"`
}

// screenshotFiles checks each image against the scraper's own summary and
// the ceilings, and returns them for the bridge. Any failure fails the call:
// a file the bridge writes is exactly what was checked here.
func screenshotFiles(text string, images []mcp.ContentItem, stem string, c config.ScreenshotCeilings) ([]BridgeFile, error) {
	var sum screenshotSummary
	if err := json.Unmarshal([]byte(text), &sum); err != nil {
		return nil, fmt.Errorf("web_screenshot: the scraper's summary is not JSON")
	}
	if len(sum.Images) != len(images) {
		return nil, fmt.Errorf("web_screenshot: the scraper described %d images and sent %d", len(sum.Images), len(images))
	}
	if !screenshotStemRE.MatchString(stem) {
		return nil, fmt.Errorf("web_screenshot: name must match [a-z0-9-]{1,40}")
	}
	files := make([]BridgeFile, 0, len(images))
	total := 0
	for i, item := range images {
		want := sum.Images[i]
		raw, err := base64.StdEncoding.DecodeString(item.Data)
		if err != nil {
			return nil, fmt.Errorf("web_screenshot: image %d is not base64", i+1)
		}
		if len(raw) > c.MaxBytes {
			return nil, fmt.Errorf("web_screenshot: image %d is %d bytes, over the ceiling of %d", i+1, len(raw), c.MaxBytes)
		}
		total += len(raw)
		if total > c.MaxTotalBytes {
			return nil, fmt.Errorf("web_screenshot: the images are over the per-call total of %d bytes", c.MaxTotalBytes)
		}
		cfg, kind, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("web_screenshot: image %d does not decode as PNG or JPEG", i+1)
		}
		format := map[string]string{"png": "png", "jpeg": "jpg"}[kind]
		if format == "" || format != want.Format {
			return nil, fmt.Errorf("web_screenshot: image %d is %s, described as %s", i+1, kind, want.Format)
		}
		if cfg.Width != want.Width || cfg.Height != want.Height {
			return nil, fmt.Errorf("web_screenshot: image %d is %dx%d, described as %dx%d", i+1, cfg.Width, cfg.Height, want.Width, want.Height)
		}
		if cfg.Width > c.MaxEdgePx || cfg.Height > c.MaxEdgePx {
			return nil, fmt.Errorf("web_screenshot: image %d is %dx%d, over the %d px ceiling", i+1, cfg.Width, cfg.Height, c.MaxEdgePx)
		}
		files = append(files, BridgeFile{Index: i + 1, Stem: stem, Format: format, Data: item.Data})
	}
	return files, nil
}
