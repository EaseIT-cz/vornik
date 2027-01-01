package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

type nodes1543 struct {
	persistence.ClusterNodeRepository
	list []*persistence.ClusterNode
	err  error
}

func (n nodes1543) List(context.Context) ([]*persistence.ClusterNode, error) { return n.list, n.err }

// GitHub #1543: two workers with a disk each split a project, and nobody was told.
func TestDoctorProjectFoldersShared1543(t *testing.T) {
	node := func(id string, worker bool, age time.Duration) *persistence.ClusterNode {
		return &persistence.ClusterNode{InstanceID: id, Capabilities: map[string]bool{"RunWorkers": worker}, LastSeen: time.Now().Add(-age)}
	}
	two := []*persistence.ClusterNode{node("a", true, 0), node("b", true, time.Second), node("ui", false, 0)}
	for _, c := range []struct {
		name   string
		repo   persistence.ClusterNodeRepository
		shared bool
		want   string
	}{
		{"one daemon", nil, false, "SKIPPED"},
		{"two workers", nodes1543{list: two}, false, "WARNING"},
		{"two workers, the operator shares the folder", nodes1543{list: two}, true, "OK"},
		{"one worker and a ui node", nodes1543{list: []*persistence.ClusterNode{two[0], two[2]}}, false, "OK"},
		{"the second worker is gone", nodes1543{list: []*persistence.ClusterNode{two[0], node("b", true, time.Hour)}}, false, "OK"},
		{"the nodes cannot be read", nodes1543{err: errors.New("away")}, false, "WARNING"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &DoctorHandlers{}
			cfg := &config.Config{}
			cfg.Runtime.ProjectWorkspacePath, cfg.Runtime.ProjectWorkspaceShared = "/srv/projects", c.shared
			h.SetServerConfig(cfg)
			h.SetClusterNodeRepository(c.repo)
			got := h.checkProjectFoldersShared(context.Background())
			require.Equal(t, c.want, got.Status, got.Message)
			if c.name == "two workers" {
				require.Equal(t, []string{"a", "b"}, got.Items)
			}
		})
	}
}
