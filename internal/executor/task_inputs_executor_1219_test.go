package executor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1219 at the executor level (design 09 §15; found at production):
// a task created with {"topic": …} on a workflow declaring context_inputs
// [topic] reaches the agent's task.json prompt through the real step path.
func TestTaskInputsReachTheContainer_1219(t *testing.T) {
	const topic = "TOPIC-1219-SENTINEL pgvector release notes"
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{`{"status":"COMPLETED","message":"done"}`}
	var mu sync.Mutex
	var prompts []string
	rt.onStart = func(c *runtime.ContainerConfig) {
		raw, err := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		if err != nil {
			return
		}
		var in struct {
			Context struct {
				Prompt string `json:"prompt"`
			} `json:"context"`
		}
		if json.Unmarshal(raw, &in) == nil {
			mu.Lock()
			prompts = append(prompts, in.Context.Prompt)
			mu.Unlock()
		}
	}
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, NewMockExecRepo(), &stubArtifactRepo{}, tr, nil)
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "analyst", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}},
		}}},
		workflows: map[string]*registry.Workflow{"wf1": {
			ID: "wf1", Entrypoint: "gather", ContextInputs: []string{"topic", "constraints"},
			Steps:     map[string]registry.WorkflowStep{"gather": {Type: "agent", Role: "analyst", Prompt: "Read the task inputs.", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
		}},
	})
	tr.AddTask(&persistence.Task{
		ID: "t-1219", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload:   []byte(`{"taskType":"research","context":{"topic":"` + topic + `"}}`),
		CreatedAt: time.Now(),
	})
	require.NoError(t, e.Execute("t-1219"))
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(prompts) > 0 }, 10*time.Second, 20*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, prompts[0], topic, "the topic did not reach the agent")
	require.Contains(t, prompts[0], "constraints: (not given)")
	require.False(t, strings.Contains(prompts[0], "\nresearch\n"), "the task type stood in for the topic")
}
