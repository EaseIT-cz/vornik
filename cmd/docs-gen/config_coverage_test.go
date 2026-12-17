package main

// #1118 step 3: the coverage gate (docs-publishing-design.md, Amendment
// 2026-12-14, "The change" §2 and §4). Every key has exactly one decision:
// a doc tag, an internal tag with a reason, or (during the transition) a
// line in its surface's baseline. The gate prints its denominator.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type covSection struct {
	Doc      string `yaml:"doc" doc:"Documented."`
	Internal string `yaml:"internal" internal:"test seam for the fixture"`
	Pending  string `yaml:"pending"`
}

type covTrading struct {
	Size int `yaml:"size"`
}

type covCfg struct {
	Sec     covSection `yaml:"sec" doc:"A section."`
	Trading covTrading `yaml:"trading"`
}

func withheldTrading(key string) bool { return strings.HasPrefix(key, "trading.") }

func TestCoverSurface_ExactlyOneDecisionPerKey_1118(t *testing.T) {
	v := reflect.ValueOf(covCfg{})

	// Clean: the two undecided keys are in the baseline.
	r := coverSurface("config", v, []string{"sec.pending", "trading.size"}, withheldTrading)
	assert.Empty(t, r.errs)
	assert.Equal(t, "config coverage: examined 4 (withheld 1: trading), documented 1, internal 1, baseline 2", r.line())
	r.rendered = 2
	assert.Equal(t, "config coverage: examined 4 (withheld 1: trading), documented 1, rendered 2, internal 1, baseline 2", r.line())

	// An undecided key outside the baseline fails, trading included: the
	// withholding applies only to the page.
	r = coverSurface("config", v, []string{"sec.pending"}, withheldTrading)
	require.Len(t, r.errs, 1)
	assert.Contains(t, r.errs[0], "trading.size")
	assert.Contains(t, r.errs[0], "neither a doc nor an internal tag")
}

func TestCoverSurface_StaleBaselineLines_1118(t *testing.T) {
	v := reflect.ValueOf(covCfg{})
	r := coverSurface("config", v, []string{"sec.pending", "trading.size", "sec.doc", "sec.gone"}, withheldTrading)
	require.Len(t, r.errs, 2)
	assert.Contains(t, r.errs[0], "sec.doc")
	assert.Contains(t, r.errs[0], "now has a tag; delete the line")
	assert.Contains(t, r.errs[1], "sec.gone")
	assert.Contains(t, r.errs[1], "no longer a key; delete the line")
}

type covBoth struct {
	X string `yaml:"x" doc:"Documented." internal:"and internal"`
	Y string `yaml:"y" internal:" "`
}

func TestCoverSurface_BothTagsAndEmptyReasonFail_1118(t *testing.T) {
	r := coverSurface("config", reflect.ValueOf(covBoth{}), nil, nil)
	require.Len(t, r.errs, 2)
	assert.Contains(t, r.errs[0], "x: both a doc and an internal tag")
	assert.Contains(t, r.errs[1], "y: internal tag with an empty reason")
}

func TestBaselines_WriteOnlyMissingAndReleaseRefusesLines_1118(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.txt")

	require.NoError(t, writeBaseline(path, []string{"b.key", "a.key"}))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "a.key\nb.key\n", string(raw), "sorted, one key per line")

	err = writeBaseline(path, []string{"c.key"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exists; shorten it by hand")
	raw2, _ := os.ReadFile(path)
	assert.Equal(t, raw, raw2, "an existing baseline is left unchanged")

	lines, err := readBaseline(path)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.key", "b.key"}, lines)
	assert.Error(t, releaseCheck(map[string][]string{"config": lines}))
	assert.NoError(t, releaseCheck(map[string][]string{"config": nil}))

	missing, err := readBaseline(filepath.Join(dir, "absent.txt"))
	require.NoError(t, err, "a missing baseline file is an empty baseline")
	assert.Empty(t, missing)
}
