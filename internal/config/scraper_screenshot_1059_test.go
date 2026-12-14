package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1059: the web_screenshot ceilings default to the built-in ones and
// can only be lowered.
func TestScreenshotCeilings_1059(t *testing.T) {
	assert.Equal(t, ScreenshotCeilings{MaxEdgePx: 4096, MaxBytes: 5 << 20, MaxTiles: 8, MaxTotalBytes: 16 << 20},
		ScreenshotCeilingsConfig{}.Effective())
	assert.Equal(t, 2<<20, ScreenshotCeilingsConfig{MaxBytes: 2 << 20}.Effective().MaxBytes)
	require.NoError(t, ScreenshotCeilingsConfig{MaxEdgePx: 1568, MaxTiles: 4}.Validate())
	for _, c := range []ScreenshotCeilingsConfig{{MaxEdgePx: 5000}, {MaxBytes: 6 << 20}, {MaxTiles: 9}, {MaxTotalBytes: 17 << 20}, {MaxTiles: -1}} {
		assert.Error(t, c.Validate(), "%+v", c)
	}
}
