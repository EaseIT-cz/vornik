package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1108 item 12 (2026.12.3 audit, review 6255): createNext probed
// <stem>-1, -2, ... with one exclusive create each, so a workspace holding
// 10,000 screenshots made each call try 10,000 names and then fail. The next
// name is now one more than the highest number already used, read from one
// directory listing.
func TestWriteScreenshotFiles_NextNameWithoutProbing_1108Item12(t *testing.T) {
	ws := t.TempDir()
	out := filepath.Join(ws, "artifacts", "out")
	require.NoError(t, os.MkdirAll(out, 0o755))
	for n := 1; n <= 10000; n++ {
		require.NoError(t, os.WriteFile(filepath.Join(out, fmt.Sprintf("shot-%d.png", n)), nil, 0o644))
	}
	// Other stems, formats and shapes do not count.
	for _, name := range []string{"shot-99999.jpg", "other-20000.png", "shot-x.png", "shot-.png", "shot-12345.png.bak"} {
		require.NoError(t, os.WriteFile(filepath.Join(out, name), nil, 0o644))
	}
	data := base64.StdEncoding.EncodeToString([]byte("PNGDATA"))
	lines, err := writeScreenshotFiles(ws, []screenshotFile{{Index: 1, Stem: "shot", Format: "png", Data: data}, {Index: 2, Stem: "shot", Format: "png", Data: data}})
	require.NoError(t, err)
	assert.Equal(t, []string{"image 1: artifacts/out/shot-10001.png", "image 2: artifacts/out/shot-10002.png"}, lines)
}
