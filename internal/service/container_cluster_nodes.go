package service

import (
	"context"
	"time"
)

// clusterHeartbeats reads when each node of the cluster was last heard, for
// the recovery of interrupted runs (05-scheduler, amendment 2026-12-27, GitHub
// #1539). Nil on SQLite, which one process opens. A Community daemon writes no
// heartbeat, so its list is empty.
func (c *Container) clusterHeartbeats() func(ctx context.Context) (map[string]time.Time, error) {
	if c.Config == nil || c.Config.Database.Driver == "sqlite" || c.repos == nil || c.repos.ClusterNodes == nil {
		return nil
	}
	return func(ctx context.Context) (map[string]time.Time, error) {
		nodes, err := c.repos.ClusterNodes.List(ctx)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]time.Time, len(nodes))
		for _, n := range nodes {
			seen[n.InstanceID] = n.LastSeen
		}
		return seen, nil
	}
}
