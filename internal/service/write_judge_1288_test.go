package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1288: doctor names the project whose judge would never decide.
func TestWriteJudgeProblems1288(t *testing.T) {
	c := &Container{Config: config.DefaultConfig()}
	c.Config.TaintLineage = config.TaintLineageConfig{EnforcementMode: "advisory", JudgeModel: "glm-5.3"}
	swarm := func(string) *registry.Swarm {
		return &registry.Swarm{Roles: []registry.SwarmRole{{Name: "writer", Model: "qwen4:32b"}, {Name: "critic", Model: "glm-5.2"}}}
	}
	project := func(mode, judge string) *registry.Project {
		return &registry.Project{ID: "p", TaintLineage: registry.ProjectTaintLineage{Mode: mode, JudgeModel: judge}}
	}
	state := func(p *registry.Project) (int, []string) {
		st := c.writeJudgeState([]*registry.Project{p}, swarm)
		return st.Projects, st.Problems
	}
	n, problems := state(project("", ""))
	require.Zero(t, n)
	require.Empty(t, problems)
	n, problems = state(project("judge", ""))
	require.Equal(t, 1, n)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "project p, role critic")
	_, problems = state(project("judge", "gemma-4"))
	require.Empty(t, problems)

	c.Config.TaintLineage.JudgeModel = ""
	_, problems = state(project("judge", ""))
	require.Contains(t, problems[0], "no judge model")
}
