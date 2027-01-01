package executor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1275 (found at review, 2026-12-24): the project's list never reached
// the container. Through the executor's own run: the task.json an agent starts
// with lists only what both the role and the project allow.
func TestProjectToolListReachesTheContainer_1275(t *testing.T) {
	for _, tc := range []struct {
		name             string
		role, project    []string
		want             []string
		mcpUnrestricted  bool
		grantInstruction bool
	}{
		{"no project list", []string{"file_read", "run_shell", grantStepToolsName}, nil,
			[]string{"file_read", "run_shell", grantStepToolsName, "memory_search", "skill_fetch"}, false, true},
		{"the project takes the shell away", []string{"file_read", "run_shell", grantStepToolsName}, []string{"file_read", "grep"},
			[]string{"file_read", "memory_search", "skill_fetch"}, false, false},
		{"a role with no list", nil, []string{"file_read"},
			[]string{"file_read", "current_time", "memory_search", "skill_fetch"}, false, false},
		{"no list at all", nil, nil,
			[]string{"file_read", "file_write", "run_shell", "current_time", "memory_search", "skill_fetch"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := strictAdaptiveResolver(nil)
			resolver.projects["p1"].DefaultWorkflowID = "one"
			resolver.projects["p1"].Permissions.AllowedTools = tc.project
			resolver.swarms["s1"].Roles[0].Permissions = registry.SwarmRolePermissions{AllowedTools: tc.role}
			resolver.workflows["one"] = &registry.Workflow{ID: "one", Entrypoint: "work",
				Steps:     map[string]registry.WorkflowStep{"work": {Type: "agent", Role: "lead", Prompt: "Work.", OnSuccess: "done", OnFail: "done"}},
				Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}
			rt := &capturingRuntime{MockRuntime: NewMockRuntime()}
			tr := NewMockTaskRepo()
			e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil)
			e.toolGrantsWired = true
			e.SetWorkflowResolver(resolver)
			tr.AddTask(&persistence.Task{ID: "t", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
				Payload: []byte(`{"context":{"prompt":"x"}}`), CreatedAt: time.Now()})
			require.NoError(t, e.Execute("t"))
			require.Eventually(t, func() bool {
				task, _ := tr.Get(context.Background(), "t")
				return rt.latestCapture() != nil && task != nil && task.Status != persistence.TaskStatusLeased && task.Status != persistence.TaskStatusRunning
			}, 10*time.Second, 10*time.Millisecond)

			var in struct {
				Context struct {
					SystemPrompt string `json:"systemPrompt"`
				} `json:"context"`
				Config struct {
					Permissions struct {
						AllowedTools    []string `json:"allowedTools"`
						MCPUnrestricted bool     `json:"mcpUnrestricted"`
					} `json:"permissions"`
				} `json:"config"`
			}
			require.NoError(t, json.Unmarshal(rt.latestCapture(), &in))
			require.Equal(t, tc.want, in.Config.Permissions.AllowedTools)
			require.Equal(t, tc.mcpUnrestricted, in.Config.Permissions.MCPUnrestricted)
			if tc.grantInstruction {
				require.Contains(t, in.Context.SystemPrompt, grantStepToolsName)
			} else {
				require.NotContains(t, in.Context.SystemPrompt, grantStepToolsName, "the prompt names a tool the call gate refuses")
			}
		})
	}
}

// Staging asks the same two lists as /mcp/call: a role that the project keeps
// from the document tools gets the raw file.
func TestInputStagingFollowsTheProjectList_1275(t *testing.T) {
	sw := stagingSwarm(registry.SwarmRole{Name: "r", Permissions: registry.SwarmRolePermissions{AllowedTools: []string{"grep", "mcp__vornik__*"}}})
	plan := &executionPlan{swarm: sw, project: &registry.Project{}}
	if able, _ := extractionAccess(plan, "r"); !able || !hasFileReader(plan, "r") {
		t.Fatal("without a project list the role's own list decides")
	}
	plan.project.Permissions.AllowedTools = []string{docToolOutline}
	if able, cause := extractionAccess(plan, "r"); able || cause != causeReadSectionMissing {
		t.Fatalf("able=%v cause=%s, want %s", able, cause, causeReadSectionMissing)
	}
	if hasFileReader(plan, "r") {
		t.Fatal("the project's list has no file reader")
	}
}
