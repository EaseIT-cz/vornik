package registry

// #1118: config.WalkLeaves moved onto the shared walker (walkFields) with a
// new path guard. registry.Project is the second type its callers walk
// (config_skew, key_provenance); the golden file was written by WalkLeaves
// before the refactor, and the keys and their order must not change.

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

func TestWalkLeaves_ProjectGoldenKeysUnchanged_1118(t *testing.T) {
	raw, err := os.ReadFile("testdata/walkleaves-project.txt")
	require.NoError(t, err)
	want := strings.Fields(string(raw))
	var got []string
	config.WalkLeaves(reflect.ValueOf(Project{}), func(k string, _ reflect.StructField, _ reflect.Value) {
		got = append(got, k)
	})
	assert.Equal(t, want, got)
	assert.Len(t, got, 247) // 233 at #1118; trading.rules.recovery_trial (#1158); the sleeve and trading.hold_refresh (#1160); forge.gitlab.{base_url,token_env,allowed_cidrs} (#1133); forge.issues.{customer_lines_enabled,max_customer_lines_per_run} (#1180)
}
