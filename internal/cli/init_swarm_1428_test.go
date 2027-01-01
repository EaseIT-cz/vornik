package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1428: `vornikctl init swarm` copies a preset as text, so each
// explicit false in it denies in the new swarm.
func TestSwarmPresets1428_ExplicitFalseDenies(t *testing.T) {
	total := 0
	for _, name := range []string{"basic", "dev", "research", "companion-ingest"} {
		body, err := readPreset(name)
		require.NoError(t, err)
		sw, err := registry.ParseSwarmMarkdown([]byte(strings.Replace(body, "__TEMPLATE__", "mine", 1)), "mine.md")
		require.NoError(t, err)
		denied := 0
		for _, r := range sw.Roles {
			if r.Permissions.DelegationDenied() {
				denied++
			}
		}
		require.Equal(t, strings.Count(body, "delegationAllowed: false"), denied, name)
		total += denied
	}
	require.Positive(t, total)
}
