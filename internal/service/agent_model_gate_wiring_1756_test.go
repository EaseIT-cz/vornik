package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1756: the chat proxy reads an agent's running step from the
// executor. A node that runs agents has one when its API server is built. A
// node that runs none (profile ui) has no executor, and its server then
// checks an agent's model against the project's roles (internal/api
// TestAgentUsesOnlyTheModelsOfItsRole_1756, "a node without an executor").
func TestANodeThatRunsAgentsHasAnExecutor_1756(t *testing.T) {
	for profile, want := range map[string]bool{"": true, "ui": false} {
		cfg := newComposerWiringTestConfig(t)
		cfg.Node.Profile = profile
		c, err := newUnitTestContainer(t, cfg, isolatedConfigPath(t))
		require.NoError(t, err)
		require.Equal(t, want, c.Executor != nil, "profile %q", profile)
		require.NotNil(t, c.HTTPServer, "profile %q", profile)
	}
}
