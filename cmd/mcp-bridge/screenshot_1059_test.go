package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1059 (screenshot design §3, §4, §8): the bridge packs a page's
// files from inside the workspace only, names screenshot files without ever
// overwriting, and refuses a daemon answer over its read limit.

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(root, p)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(c), 0o644))
	}
}

func TestPrepareScreenshotArgs_BundlesThePageDirectory_1059(t *testing.T) {
	ws := t.TempDir()
	writeTree(t, ws, map[string]string{
		"out/site/index.html":   "<html></html>",
		"out/site/css/a.css":    "body{}",
		"out/other/secret.txt":  "not part of the page",
		"outside-the-page.html": "x",
	})
	outside := filepath.Join(t.TempDir(), "host-secret")
	require.NoError(t, os.WriteFile(outside, []byte("host"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(ws, "out/site/leak.txt")))

	got, err := prepareScreenshotArgs(`{"path":"out/site/index.html","mode":"full_page"}`, ws)
	require.NoError(t, err)
	var m struct {
		Path   *string      `json:"path"`
		Entry  string       `json:"entry"`
		Mode   string       `json:"mode"`
		Bundle []bundleFile `json:"bundle"`
	}
	require.NoError(t, json.Unmarshal([]byte(got), &m))
	assert.Nil(t, m.Path, "path is replaced by the bundle")
	assert.Equal(t, "index.html", m.Entry)
	assert.Equal(t, "full_page", m.Mode)
	paths := map[string]string{}
	for _, f := range m.Bundle {
		b, err := base64.StdEncoding.DecodeString(f.Data)
		require.NoError(t, err)
		paths[f.Path] = string(b)
	}
	assert.Equal(t, map[string]string{"index.html": "<html></html>", "css/a.css": "body{}"}, paths, "the symlink and other directories stay out")
}

func TestPrepareScreenshotArgs_RefusesOutsideAndOverBounds_1059(t *testing.T) {
	ws := t.TempDir()
	writeTree(t, ws, map[string]string{"p/index.html": "x"})
	for _, p := range []string{"../x.html", "/etc/passwd", "p/missing.html", "p"} {
		_, err := prepareScreenshotArgs(`{"path":"`+p+`"}`, ws)
		assert.Error(t, err, "path %q", p)
	}

	many := t.TempDir()
	files := map[string]string{"index.html": "x"}
	for i := 0; i < 50; i++ {
		files[filepath.Join("f", strings.Repeat("a", i+1)+".txt")] = "y"
	}
	writeTree(t, many, files)
	_, err := prepareScreenshotArgs(`{"path":"index.html"}`, many)
	assert.ErrorContains(t, err, "more than 50 files")

	big := t.TempDir()
	writeTree(t, big, map[string]string{"index.html": strings.Repeat("z", bundleMaxBytes+1)})
	_, err = prepareScreenshotArgs(`{"path":"index.html"}`, big)
	assert.ErrorContains(t, err, "over 4194304 bytes")

	// A call without path is untouched.
	got, err := prepareScreenshotArgs(`{"url":"https://e.com/"}`, ws)
	require.NoError(t, err)
	assert.Equal(t, `{"url":"https://e.com/"}`, got)
}

func TestWriteScreenshotFiles_NamesWithoutOverwriting_1059(t *testing.T) {
	ws := t.TempDir()
	writeTree(t, ws, map[string]string{"artifacts/out/screenshot-1.png": "agent's own"})
	data := base64.StdEncoding.EncodeToString([]byte("PNGDATA"))
	lines, err := writeScreenshotFiles(ws, []screenshotFile{{Index: 1, Stem: "screenshot", Format: "png", Data: data}, {Index: 2, Stem: "screenshot", Format: "png", Data: data}})
	require.NoError(t, err)
	assert.Equal(t, []string{"image 1: artifacts/out/screenshot-2.png", "image 2: artifacts/out/screenshot-3.png"}, lines)
	own, _ := os.ReadFile(filepath.Join(ws, "artifacts/out/screenshot-1.png"))
	assert.Equal(t, "agent's own", string(own))
	for _, l := range lines {
		_, rel, ok := strings.Cut(l, ": ")
		require.True(t, ok, l)
		got, err := os.ReadFile(filepath.Join(ws, rel))
		require.NoError(t, err)
		assert.Equal(t, "PNGDATA", string(got), "the printed path is the file on disk")
	}
	for _, bad := range []screenshotFile{{Stem: "../x", Format: "png", Data: data}, {Stem: "Shot", Format: "png", Data: data}, {Stem: "ok", Format: "gif", Data: data}} {
		_, err := writeScreenshotFiles(ws, []screenshotFile{bad})
		assert.Error(t, err, "%+v", bad)
	}
}

func TestReadDaemonAnswer_RefusesOneBytePastTheLimit_1059(t *testing.T) {
	ok := bytes.Repeat([]byte("a"), bridgeReadLimit)
	got, err := readDaemonAnswer(bytes.NewReader(ok))
	require.NoError(t, err)
	assert.Len(t, got, bridgeReadLimit)
	_, err = readDaemonAnswer(bytes.NewReader(append(ok, 'b')))
	assert.ErrorContains(t, err, "over 33554432 bytes")
}

func TestScreenshotText_NamesAnOldDaemon_1059(t *testing.T) {
	summary := `{"images":[{"index":1}]}`
	out, err := screenshotText(summary, nil, t.TempDir())
	require.NoError(t, err)
	assert.Contains(t, out, "too old to deliver screenshots")
	blocked, err := screenshotText("blocked: http_403; no screenshot was taken", nil, t.TempDir())
	require.NoError(t, err)
	assert.NotContains(t, blocked, "too old", "an error text is not mistaken for an old daemon")
}

// Review 201e: when a later file fails, the error names the files already
// saved (they stay and are harvested).
func TestScreenshotText_NamesFilesSavedBeforeAFailure_1059(t *testing.T) {
	ws := t.TempDir()
	good := base64.StdEncoding.EncodeToString([]byte("PNG"))
	files := []screenshotFile{{Index: 1, Stem: "shot", Format: "png", Data: good}, {Index: 2, Stem: "shot", Format: "png", Data: "%%%"}}
	_, err := screenshotText(`{"images":[{},{}]}`, &files, ws)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already saved:\nimage 1: artifacts/out/shot-1.png")
}
