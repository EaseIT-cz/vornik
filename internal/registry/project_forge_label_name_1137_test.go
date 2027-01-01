package registry

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1137 (forge-provider-design.md §10.5b): the grooming workflow says
// release:next, and a GitLab project can have it as the scoped release::next.
func TestIssueLabelName1137(t *testing.T) {
	name := func(provider, asked string, allowed ...string) string {
		p := &Project{Forge: ProjectForge{Provider: provider, Issues: ProjectForgeIssues{AllowedLabels: allowed}}}
		return p.IssueLabelName(asked)
	}
	require.Equal(t, "release::next", name("gitlab", "release:next", "release::next"))
	require.Equal(t, "release:next", name("gitlab", "release:next", "release::next", "release:next"), "an exact name wins")
	require.Equal(t, "release:next", name("gitlab", "release:next", "bug"), "a name that is not listed stays, and is refused")
	require.Equal(t, "release::next", name("gitlab", "release::next", "release:next"), "only the plain spelling is translated")
	require.Equal(t, "bug", name("gitlab", "bug", "release::next"))
	require.Equal(t, "release:next", name("github", "release:next", "release::next"), "GitHub has no scoped labels")
	require.Equal(t, "release:next", (*Project)(nil).IssueLabelName("release:next"))
}
