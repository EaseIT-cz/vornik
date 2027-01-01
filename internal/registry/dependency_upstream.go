package registry

import (
	"strings"

	"vornik.io/vornik/internal/projectdeps"
)

// DependencyUpstream is the branch of origin that the project's tasks may start
// from, for reading its lock files (GitHub #1324). A task of a forge or a
// mission starts from origin on its own; workspace.refresh_before_work asks for
// it for scheduled work.
func (p *Project) DependencyUpstream() projectdeps.Upstream {
	_, forged := p.ResolveForge()
	return projectdeps.Upstream{
		Tracked: p.Workspace.RefreshBeforeWork || forged,
		Branch:  strings.TrimSpace(p.Workspace.RefreshBranch),
	}
}
