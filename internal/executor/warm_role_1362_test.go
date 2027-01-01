package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// warmRoleRegistry loads a project whose only role says runtimePolicy: warm,
// from files, as the daemon does.
func warmRoleRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"swarms/s.md":     "---\nswarmId: s1\nroles:\n  - name: worker\n    runtimePolicy: warm\n    runtime:\n      image: \"test-image:latest\"\n---\n",
		"workflows/w.md":  "---\nworkflowId: w1\nentrypoint: work\nsteps:\n  work:\n    type: agent\n    role: worker\n    prompt: work\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
		"projects/p.yaml": "projectId: p1\nswarmId: s1\ndefaultWorkflowId: w1\n",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(dir))
	return reg
}

// GitHub #1362: files in /tmp and the home directory, and processes, of one
// task were still in the warm container when the next task ran (measured on a
// real one, LLD 09 §11), and such a process could write the next task's
// result. So no container serves a second task: each step of a warm role
// starts its own, named after its task, and removes it.
func TestWarmRole_EachTaskHasItsOwnContainer_1362(t *testing.T) {
	reg := warmRoleRegistry(t)
	tr, rt := NewMockTaskRepo(), NewMockRuntime()
	rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
	e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil)
	e.SetWorkflowResolver(reg)
	for i, id := range []string{"t1", "t2"} {
		tr.AddTask(&persistence.Task{ID: id, ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1, CreatedAt: time.Now()})
		require.NoError(t, e.Execute(id))
		require.Eventually(t, func() bool {
			got, _ := tr.Get(context.Background(), id)
			return got != nil && got.Status == persistence.TaskStatusCompleted
		}, 20*time.Second, 10*time.Millisecond)
		rt.mu.Lock()
		assert.Equal(t, i+1, rt.startCalls, "containers started")
		assert.Equal(t, i+1, rt.removeCalls, "containers removed")
		assert.Equal(t, id, rt.lastConfig.TaskID)
		rt.mu.Unlock()
	}
	require.NoError(t, e.Shutdown(context.Background()))
}

// After a crash of the daemon the step of a warm role is not run again: its
// own container is adopted, as for any other role.
func TestWarmRole_IsAdoptedAfterARestart_1362(t *testing.T) {
	reg := warmRoleRegistry(t)
	e, rt, er, _, _ := setup()
	root := execTempRoot(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "output"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "output", "result.json"), []byte(`{"status":"COMPLETED","message":"done"}`), 0o600))
	exec := mkExecWithState(t, executionState{InFlightStepID: "work", InFlightContainerID: "c1", InFlightTempRoot: root, InFlightBaseline: &stepBaseline{StartedAt: time.Now()}})
	rt.inspectByID = map[string]*runtime.Container{"c1": {Status: runtime.StatusExited}}
	require.NoError(t, er.Create(context.Background(), exec))
	plan := &executionPlan{project: reg.GetProject("p1"), workflow: reg.GetWorkflow("w1"), swarm: reg.GetSwarm("s1")}
	id, _, err := e.executeAgentStep(context.Background(), &persistence.Task{ID: "t1", ProjectID: "p1"}, exec, plan, "work",
		registry.WorkflowStep{Type: "agent", Role: "worker"}, time.Minute, &agentInputOpts{})
	require.NoError(t, err)
	assert.Equal(t, "c1", id)
	assert.Zero(t, rt.StartCalls(), "the step ran again")
}
