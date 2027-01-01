package executor

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1428: permissions.delegationAllowed: false was written into the
// agent's task.json and read by nothing, so a role that may not delegate still
// got its child tasks. These drive the real executor loop with a mock runtime.
// Design: https://docs.vornik.io, amendment 2026-12-26.

const (
	plan1428     = `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"do a part"}]}`
	answer1428   = `{"status":"COMPLETED","message":"did it here"}`
	prose1428    = "{\"status\":\"COMPLETED\",\"message\":\"Plan:\\n```json\\n{\\\"delegatedTasks\\\":[{\\\"prompt\\\":\\\"do a part\\\"}]}\\n```\"}"
	noPrompt1428 = `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"ok"},{"prompt":"  "}]}`
)

type run1428 struct {
	task     *persistence.Task
	children []*persistence.Task
	prompts  []string // the prompt each agent run was given
	refused  []*persistence.AdminAuditEntry
}

// drive1428 runs a one-step workflow whose role holds the given setting
// ("" leaves it out), and waits until the task ends or waits for children.
func drive1428(t *testing.T, setting string, step registry.WorkflowStep, outputs ...string) run1428 {
	t.Helper()
	line := ""
	if setting != "" {
		line = "    permissions:\n      delegationAllowed: " + setting + "\n"
	}
	swarm, err := registry.ParseSwarmMarkdown([]byte("---\nswarmId: s1\nroles:\n  - name: worker\n    runtime:\n      image: test-image:latest\n"+line+"---\n"), "s1.md")
	require.NoError(t, err)

	mock := NewMockRuntime()
	mock.outputJSON = outputs[len(outputs)-1]
	mock.outputJSONSequence = outputs
	rt := &capturingRuntime{MockRuntime: mock}
	audit := &stubAdminAuditRepo{}
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil, WithAdminAuditRepository(audit))
	e.config.RetryDelay = 0

	step.Type, step.Role, step.Prompt = "agent", "worker", "Work."
	step.OnSuccess, step.OnFail = "done", "recovered"
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
		swarms:   map[string]*registry.Swarm{"s1": swarm},
		workflows: map[string]*registry.Workflow{"wf1": {
			ID: "wf1", Entrypoint: "work",
			Steps: map[string]registry.WorkflowStep{"work": step},
			Terminals: map[string]registry.WorkflowTerminal{
				"done": {Status: "COMPLETED"}, "recovered": {Status: "FAILED"},
			},
		}},
	})
	tr.AddTask(&persistence.Task{
		ID: "t-1428", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"a job"}}`), CreatedAt: time.Now(),
	})
	require.NoError(t, e.Execute("t-1428"))

	var out run1428
	require.Eventually(t, func() bool {
		out.task, err = tr.Get(context.Background(), "t-1428")
		if err != nil {
			return false
		}
		switch out.task.Status {
		case persistence.TaskStatusCompleted, persistence.TaskStatusFailed, persistence.TaskStatusWaitingForChildren:
			return true
		}
		return false
	}, 20*time.Second, 20*time.Millisecond, "the task never ended")
	out.children, err = tr.GetChildren(context.Background(), "t-1428")
	require.NoError(t, err)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, raw := range rt.captured {
		var in struct {
			Context struct {
				Prompt string `json:"prompt"`
			} `json:"context"`
		}
		require.NoError(t, json.Unmarshal(raw, &in))
		out.prompts = append(out.prompts, in.Context.Prompt)
	}
	out.refused = audit.byAction("delegation.refused")
	return out
}

func TestDelegationDenied1428_CreatesNoChildAndTheModelIsToldWhy(t *testing.T) {
	for name, first := range map[string]string{"structured": plan1428, "in prose": prose1428} {
		t.Run(name, func(t *testing.T) {
			got := drive1428(t, "false", registry.WorkflowStep{}, first, answer1428)
			assert.Empty(t, got.children, "a role that may not delegate created a job")
			assert.Equal(t, persistence.TaskStatusCompleted, got.task.Status, "the corrected answer ends the step")
			require.Len(t, got.prompts, 2, "one corrective run")
			assert.NotContains(t, got.prompts[0], "may not delegate")
			assert.Contains(t, got.prompts[1], `role "worker" may not delegate`)
			require.Len(t, got.refused, 1)
			assert.Equal(t, "t-1428", got.refused[0].Target)
			assert.Contains(t, got.refused[0].After, `"reason":"not_allowed"`)
			assert.NotContains(t, got.refused[0].After, "do a part", "the row holds no model text")
		})
	}
}

func TestDelegationDenied1428_RepeatedTakesOnFail(t *testing.T) {
	got := drive1428(t, "false", registry.WorkflowStep{}, plan1428)
	assert.Empty(t, got.children)
	assert.Equal(t, persistence.TaskStatusFailed, got.task.Status)
	assert.Len(t, got.refused, 2, "each refused answer has its row")
}

// No regression: a swarm that leaves the setting out keeps delegating.
func TestDelegation1428_LeftOutAndTrueStillDelegate(t *testing.T) {
	for _, setting := range []string{"", "true"} {
		t.Run("setting="+setting, func(t *testing.T) {
			got := drive1428(t, setting, registry.WorkflowStep{}, plan1428)
			assert.Len(t, got.children, 1)
			assert.Equal(t, persistence.TaskStatusWaitingForChildren, got.task.Status)
			assert.Empty(t, got.refused)
		})
	}
}

// A step that names delegated_workflow is the operator's own permission, for
// that workflow only.
func TestDelegationDenied1428_APinnedStepMayStartItsWorkflowOnly(t *testing.T) {
	pinned := registry.WorkflowStep{DelegatedWorkflow: "part"}
	for name, plan := range map[string]string{
		"names none": plan1428,
		"names it":   `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"x","workflow":"part"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := drive1428(t, "false", pinned, plan)
			require.Len(t, got.children, 1)
			assert.Equal(t, "part", *got.children[0].WorkflowID)
		})
	}
	other := `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"x"},{"prompt":"y","workflow":"publish"}]}`
	got := drive1428(t, "false", pinned, other)
	assert.Empty(t, got.children, "another workflow is refused, and the batch with it")
	assert.Len(t, drive1428(t, "", pinned, other).children, 2, "left out: as today")
}

func TestDelegation1428_AnEntryWithoutAPromptIsRefused(t *testing.T) {
	got := drive1428(t, "true", registry.WorkflowStep{}, noPrompt1428, plan1428)
	assert.Len(t, got.children, 1, "only the corrected plan creates a job")
	require.Len(t, got.prompts, 2)
	assert.Contains(t, got.prompts[1], "entry 2 of delegatedTasks has no prompt")
	require.Len(t, got.refused, 1)
	assert.Contains(t, got.refused[0].After, `"reason":"no_prompt"`)
}

// The last check before a child is stored does not rely on the step's check.
func TestHandleDelegatedTasks1428_RefusesOnItsOwn(t *testing.T) {
	e, _, er, _, tr := setup()
	audit := &stubAdminAuditRepo{}
	WithAdminAuditRepository(audit)(e)
	parent := &persistence.Task{ID: "parent-1", ProjectID: "p1", Status: persistence.TaskStatusRunning}
	tr.AddTask(parent)
	exec := &persistence.Execution{ID: "exec-1", TaskID: parent.ID}
	require.NoError(t, er.Create(context.Background(), exec))
	role := &registry.SwarmRole{Name: "worker", Permissions: registry.SwarmRolePermissions{DelegationAllowed: new(bool)}}
	fired, err := e.handleDelegatedTasks(context.Background(), parent, exec, "work", registry.WorkflowStep{}, role,
		&agentStepResult{DelegatedTasks: []delegatedTaskSpec{{Prompt: "x"}}}, &executionState{}, nil)
	assert.True(t, fired)
	var guard *delegationGuardError
	require.ErrorAs(t, err, &guard)
	kids, kidsErr := tr.GetChildren(context.Background(), parent.ID)
	require.NoError(t, kidsErr)
	assert.Empty(t, kids)
	assert.Len(t, audit.byAction("delegation.refused"), 1)
}

// A denied role is told that it is denied, not to add the missing prompt.
func TestDelegationRefusal1428_DenialBeforeTheMissingPrompt(t *testing.T) {
	role := &registry.SwarmRole{Name: "worker", Permissions: registry.SwarmRolePermissions{DelegationAllowed: new(bool)}}
	reason, _ := delegationRefusal(registry.WorkflowStep{}, role, []delegatedTaskSpec{{}})
	assert.Equal(t, "not_allowed", reason)
	reason, _ = delegationRefusal(registry.WorkflowStep{DelegatedWorkflow: "part"}, role, []delegatedTaskSpec{{}})
	assert.Equal(t, "no_prompt", reason, "the pin permits the workflow, not an empty job")
}

// The engine never acted on a plan role's delegatedTasks, so one that returns
// them is not refused for it.
func TestDelegation1428_APlanRoleIsNotJudged(t *testing.T) {
	role := &registry.SwarmRole{Name: "worker", Permissions: registry.SwarmRolePermissions{DelegationAllowed: new(bool)}}
	e, _, _, _, _ := setup()
	so := endedAgent{contractRole: role, opts: &agentInputOpts{}, task: &persistence.Task{ID: "t"}}
	assert.Empty(t, e.refuseDelegation(context.Background(), &so, []byte(plan1428)))
	so.opts.JudgeDelegation = true
	assert.NotEmpty(t, e.refuseDelegation(context.Background(), &so, []byte(plan1428)))
}
