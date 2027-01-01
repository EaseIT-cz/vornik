package api

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// SetClusterNodeRepository wires the cluster's heartbeats for
// project_folders_shared. Nil: one daemon.
func (h *DoctorHandlers) SetClusterNodeRepository(repo persistence.ClusterNodeRepository) {
	if h != nil {
		h.clusterNodes = repo
	}
}

// checkProjectFoldersShared warns when several live nodes run tasks and nobody
// has said that they share the project folders: each then keeps a copy of a
// project's repository, and a task does not see what another node's task wrote
// (GitHub #1543). It cannot see another node's disk, so it asks the operator.
func (h *DoctorHandlers) checkProjectFoldersShared(ctx context.Context) DoctorCheck {
	c := DoctorCheck{Name: "project_folders_shared", Status: "OK"}
	if h == nil || h.clusterNodes == nil {
		c.Status, c.Message = "SKIPPED", "not a cluster"
		return c
	}
	nodes, err := h.clusterNodes.List(ctx)
	if err != nil {
		c.Status, c.Message = "WARNING", "the cluster's nodes could not be read: "+err.Error()
		return c
	}
	var workers []string
	for _, n := range nodes {
		if n.Capabilities["RunWorkers"] && !n.StaleAfter(time.Now(), clusterNodeStale) {
			workers = append(workers, n.InstanceID)
		}
	}
	switch {
	case len(workers) < 2:
		c.Message = fmt.Sprintf("%d live node(s) run tasks, of %d registered", len(workers), len(nodes))
	case h.workspacesRoot == "":
		c.Message = fmt.Sprintf("%d nodes run tasks; no project folders are configured", len(workers))
	case h.workspacesShared:
		c.Message = fmt.Sprintf("%d nodes run tasks, and runtime.project_workspace_shared says that they share the project folders; this is not checked", len(workers))
	default:
		c.Status = "WARNING"
		c.Message = fmt.Sprintf("%d nodes run tasks. Unless they share %s, each keeps its own copy of a project's files, and a task does not see what a task on another node wrote. "+
			"Run one worker, or mount one folder there on every worker and set runtime.project_workspace_shared: true", len(workers), h.workspacesRoot)
		c.Items = workers
	}
	return c
}
