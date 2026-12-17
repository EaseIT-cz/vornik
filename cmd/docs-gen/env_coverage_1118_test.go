package main

// #1118 step 5: environment variables (docs-publishing-design.md, Amendment
// 2026-12-14, "The change" §6). Every VORNIK_* name the code reads as a
// literal has exactly one decision: a config override, a public entry, an
// internal entry with a reason, or a baseline line.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func TestScanEnvLiterals_1118(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "internal/a/a.go"), `package a

import "os"

const held = "VORNIK_HELD"

func f(x string) {
	_ = os.Getenv("VORNIK_ALPHA")
	_ = os.Getenv(held)
	_ = "VORNIK_PREFIX_"
	_ = "VORNIK_FMT=%s"
	_ = os.Getenv("VORNIK_" + x)
	_ = os.Getenv("VORNIK_FAMILY_" + x)
	_ = os.Getenv("VORNIK_ALPHA" + x)
	_ = "VORNIK_ALPHA=" + x
	_ = "set VORNIK_ALPHA and " + x
}
`)
	writeFile(t, filepath.Join(root, "cmd/b/b_test.go"), `package b

var _ = "VORNIK_ONLY_IN_TEST"
`)
	s, err := scanEnvLiterals(root, []string{"internal", "cmd"})
	require.NoError(t, err)
	assert.Equal(t, []string{"VORNIK_ALPHA", "VORNIK_HELD"}, s.names)
	assert.Equal(t, []string{"VORNIK_FAMILY_", "VORNIK_PREFIX_"}, s.prefixes)
	// Only a concatenation onto the bare prefix or onto a whole name builds an
	// unseen name; a family prefix, an assignment and prose do not.
	require.Len(t, s.built, 2)
	assert.Contains(t, s.built[0], "internal/a/a.go:12:")
	assert.Contains(t, s.built[1], "internal/a/a.go:14:")
}

func TestCoverEnv_ExactlyOneDecisionPerName_1118(t *testing.T) {
	scan := envScan{names: []string{"VORNIK_A", "VORNIK_B", "VORNIK_C", "VORNIK_D", "VORNIK_E"}, prefixes: []string{"VORNIK_P_"}}
	tables := envTables{
		overrides: map[string]bool{"VORNIK_A": true},
		public:    map[string]string{"VORNIK_B": "A public variable."},
		internal:  map[string]string{"VORNIK_C": "a test seam", "VORNIK_X": " "},
	}
	r := coverEnv(scan, tables, []string{"VORNIK_D", "VORNIK_GONE"})
	assert.Equal(t, "env coverage: examined 5 names (1 prefixes exempt), overrides 1, public 1, internal 1, baseline 1", r.line())
	require.Len(t, r.errs, 4)
	assert.Contains(t, r.errs[0], "VORNIK_E: no decision")
	assert.Contains(t, r.errs[1], "VORNIK_X: internal tag with an empty reason")
	assert.Contains(t, r.errs[2], "VORNIK_X: listed in internalEnv but not read by the code")
	assert.Contains(t, r.errs[3], `baseline line "VORNIK_GONE": no longer read by the code; delete the line`)
	delete(tables.internal, "VORNIK_X")

	// A name in two lists fails.
	tables.public["VORNIK_A"] = "also public"
	r = coverEnv(scan, tables, []string{"VORNIK_D", "VORNIK_E"})
	require.NotEmpty(t, r.errs)
	assert.Contains(t, r.errs[0], "VORNIK_A: listed in more than one of envOverrides, publicEnv, internalEnv")

	// A built name fails.
	scan.built = []string{"internal/a/a.go:9: \"VORNIK_\" + ..."}
	delete(tables.public, "VORNIK_A")
	r = coverEnv(scan, tables, []string{"VORNIK_D", "VORNIK_E"})
	require.Len(t, r.errs, 1)
	assert.Contains(t, r.errs[0], "builds a VORNIK_ name at run time")
}

func TestRenderEnvPage_1118(t *testing.T) {
	out := renderEnvPage(map[string]string{"VORNIK_B_ADDR": "server.address", "VORNIK_A_HOST": "database.host"},
		[]envRow{{"VORNIK_DEBUG_X", "Turns on extra logging."}})
	assert.Contains(t, out, "# Environment variable reference")
	assert.Contains(t, out, "| `VORNIK_A_HOST` | `database.host` |")
	assert.Less(t, strings.Index(out, "VORNIK_A_HOST"), strings.Index(out, "VORNIK_B_ADDR"), "sorted by name")
	assert.Contains(t, out, "| `VORNIK_DEBUG_X` | Turns on extra logging. |")
	assert.Contains(t, out, "built at run time")

	empty := renderEnvPage(nil, nil)
	assert.Contains(t, empty, "No other variable is documented yet.")
}
