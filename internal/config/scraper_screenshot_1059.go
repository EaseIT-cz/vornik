package config

import "fmt"

// web_screenshot ceilings (design https://docs.vornik.io
// 2026-12-10-scraper-web-screenshot-design.md §6, GitHub #1059). The daemon
// reads them, refuses an agent value above them, passes the effective
// values to the scraper on every call, and checks the result again on the
// write path. Lower only: a value above the built-in ceiling is refused at
// load.

// Built-in screenshot ceilings. MaxTotalBytes is held at 16 MiB because the
// images travel as base64 under the agent bridge's 32 MiB read limit.
const (
	ScreenshotMaxEdgePxCeiling     = 4096
	ScreenshotMaxBytesCeiling      = 5 * 1024 * 1024
	ScreenshotMaxTilesCeiling      = 8
	ScreenshotMaxTotalBytesCeiling = 16 * 1024 * 1024
)

// ScreenshotCeilingsConfig lowers the web_screenshot ceilings. Zero keeps the
// built-in ceiling.
type ScreenshotCeilingsConfig struct {
	MaxEdgePx     int `yaml:"max_edge_px" doc:"Ceiling on web_screenshot's longest image edge in pixels. 0 means 4096; at most 4096."`
	MaxBytes      int `yaml:"max_bytes" doc:"Ceiling on one web_screenshot image's encoded size in bytes. 0 means 5 MiB; at most 5 MiB."`
	MaxTiles      int `yaml:"max_tiles" doc:"Ceiling on web_screenshot full_page tiles per call. 0 means 8; at most 8."`
	MaxTotalBytes int `yaml:"max_total_bytes" doc:"Ceiling on all of one web_screenshot call's images together, in bytes. 0 means 16 MiB; at most 16 MiB (the agent bridge's read limit)."`
}

// ScreenshotCeilings are the effective values.
type ScreenshotCeilings struct {
	MaxEdgePx, MaxBytes, MaxTiles, MaxTotalBytes int
}

// Effective resolves zero to the built-in ceiling.
func (s ScreenshotCeilingsConfig) Effective() ScreenshotCeilings {
	pick := func(v, def int) int {
		if v <= 0 {
			return def
		}
		return v
	}
	return ScreenshotCeilings{
		MaxEdgePx:     pick(s.MaxEdgePx, ScreenshotMaxEdgePxCeiling),
		MaxBytes:      pick(s.MaxBytes, ScreenshotMaxBytesCeiling),
		MaxTiles:      pick(s.MaxTiles, ScreenshotMaxTilesCeiling),
		MaxTotalBytes: pick(s.MaxTotalBytes, ScreenshotMaxTotalBytesCeiling),
	}
}

// Validate refuses a value above its built-in ceiling or below zero.
func (s ScreenshotCeilingsConfig) Validate() error {
	for _, c := range []struct {
		key      string
		v, limit int
	}{
		{"scraper.screenshot.max_edge_px", s.MaxEdgePx, ScreenshotMaxEdgePxCeiling},
		{"scraper.screenshot.max_bytes", s.MaxBytes, ScreenshotMaxBytesCeiling},
		{"scraper.screenshot.max_tiles", s.MaxTiles, ScreenshotMaxTilesCeiling},
		{"scraper.screenshot.max_total_bytes", s.MaxTotalBytes, ScreenshotMaxTotalBytesCeiling},
	} {
		if c.v < 0 || c.v > c.limit {
			return fmt.Errorf("%s must be between 0 (the default) and %d, got %d", c.key, c.limit, c.v)
		}
	}
	return nil
}
