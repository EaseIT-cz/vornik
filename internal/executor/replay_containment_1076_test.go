package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1076 (autonomy black box design, amendment 2026-12-11): a
// counterfactual replay never acts outside itself.

const replayBlock = `"counterfactual":{"provenance":{"original_task_id":"orig","variable":"model","label":"x"},"original_tools":[]}`

func replayTask(id string) *persistence.Task {
	return &persistence.Task{ID: id, ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		GoalOrigin: persistence.TaskGoalOriginCounterfactual,
		Payload:    []byte(`{"context":{"prompt":"x",` + replayBlock + `}}`), CreatedAt: time.Now()}
}

func plainTask(id string) *persistence.Task {
	return &persistence.Task{ID: id, ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		GoalOrigin: persistence.TaskGoalOriginREST, Payload: []byte(`{"context":{"prompt":"x"}}`), CreatedAt: time.Now()}
}

// A replay runs a replay-safe system handler and refuses any other one (one
// with external effects, or one not classified), through the handler error
// path: the refused step takes its on_fail route. An ordinary task runs them.
func TestReplay_RefusesSystemStepsOutsideTheAllowlist_1076(t *testing.T) {
	run := func(task *persistence.Task) (map[string]json.RawMessage, *persistence.Task, *Metrics) {
		ran := map[string]json.RawMessage{}
		mu := &sync.Mutex{}
		reg := NewSystemHandlerRegistry()
		for _, n := range []string{"forge.post_review", "custom.unclassified", "text.readability"} {
			reg.Register(&captureHandler{name: n, mu: mu, got: ran})
		}
		tr := NewMockTaskRepo()
		e := NewWithOptions(NewMockRuntime(), NewMockExecRepo(), NewMockArtifactRepo(), tr, nil, WithSystemHandlers(reg))
		e.config.RetryDelay = 0
		e.metrics = NewMetrics(prometheus.NewRegistry())
		e.SetWorkflowResolver(&MockWorkflowResolver{
			projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf"}},
			swarms:   map[string]*registry.Swarm{"s1": {ID: "s1"}},
			workflows: map[string]*registry.Workflow{"wf": {ID: "wf", Entrypoint: "post", MaxIterations: 10, MaxStepVisits: 10,
				Steps: map[string]registry.WorkflowStep{
					"post":    {Type: "system", Handler: "forge.post_review", OnSuccess: "custom", OnFail: "custom"},
					"custom":  {Type: "system", Handler: "custom.unclassified", OnSuccess: "measure", OnFail: "measure"},
					"measure": {Type: "system", Handler: "text.readability", OnSuccess: "done"},
				},
				Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
		})
		t.Cleanup(func() { _ = e.Stop(context.Background()) })
		tr.AddTask(task)
		require.NoError(t, e.Execute(task.ID))
		require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
		got, _ := tr.Get(context.Background(), task.ID)
		mu.Lock()
		defer mu.Unlock()
		out := map[string]json.RawMessage{}
		for k, v := range ran {
			out[k] = v
		}
		return out, got, e.metrics
	}
	ran, got, m := run(replayTask("r1"))
	assert.NotContains(t, ran, "post", "a replay must not post a review")
	assert.NotContains(t, ran, "custom", "an unclassified handler is refused in a replay")
	assert.Contains(t, ran, "measure", "a replay-safe handler runs")
	assert.Equal(t, persistence.TaskStatusCompleted, got.Status, "refused steps took their on_fail routes")
	assert.Equal(t, 2.0, testutil.ToFloat64(m.ReplaySideEffectRefusedTotal.WithLabelValues("system")))

	ran, _, m = run(plainTask("p1t"))
	assert.Contains(t, ran, "post", "an ordinary task posts")
	assert.Contains(t, ran, "custom")
	assert.Equal(t, 0.0, testutil.ToFloat64(m.ReplaySideEffectRefusedTotal.WithLabelValues("system")))
}

// A forged block (another goal origin) restricts its own task too.
func TestReplay_AForgedBlockAlsoRefuses_1076(t *testing.T) {
	forged := replayTask("f1")
	forged.GoalOrigin = persistence.TaskGoalOriginREST
	assert.True(t, isReplayTask(forged), "the raw block restricts, whatever the origin")
	assert.True(t, counterfactual.ForTask(forged.Payload, forged.GoalOrigin).Untrusted, "while its overrides are ignored (#1073)")
}

// call_project, spawn_project and approval steps are refused in a replay,
// before anything is created.
func TestReplay_RefusesCrossProjectAndApprovalSteps_1076(t *testing.T) {
	e, _, _, _, tr := setup()
	e.metrics = NewMetrics(prometheus.NewRegistry())
	task := replayTask("r2")
	step := &registry.WorkflowStep{Type: "call_project", TargetProject: "p2", TargetWorkflow: "w"}
	_, err := e.handleCallProjectStep(context.Background(), task, &persistence.Execution{ID: "x"}, "call", step, nil, nil)
	assert.True(t, errors.Is(err, errReplayRefused), "call_project: %v", err)
	_, err = e.handleSpawnProjectStep(context.Background(), task, &persistence.Execution{ID: "x"}, "spawn", &registry.WorkflowStep{Type: "spawn_project"}, nil)
	assert.True(t, errors.Is(err, errReplayRefused), "spawn_project: %v", err)
	_, _, err = e.runApprovalStep(context.Background(), task, &persistence.Execution{ID: "x"}, "approve", registry.WorkflowStep{Type: "approval", OnSuccess: "done"}, nil, &executionState{})
	assert.True(t, errors.Is(err, errReplayRefused), "approval: %v", err)
	tr.mu.Lock()
	assert.Empty(t, tr.tasks, "nothing was created")
	tr.mu.Unlock()
	for _, k := range []string{"call_project", "spawn_project", "approval"} {
		assert.Equal(t, 1.0, testutil.ToFloat64(e.metrics.ReplaySideEffectRefusedTotal.WithLabelValues(k)), k)
	}
}

type notifySpy struct {
	mu sync.Mutex
	n  int
}

func (s *notifySpy) NotifyTaskCompleted(context.Context, *persistence.Task, bool, string) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
}

// With real git through the executor loop: a replay that succeeds is not
// merged into the project and notifies no one; an ordinary task is merged
// and notifies.
func TestReplay_IsNotMergedAndNotifiesNoOne_1076(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	projectDir := filepath.Join(root, "p1")
	commitIn(t, projectDir, "calc.txt", "base\n")
	run := func(task *persistence.Task, file string) int {
		e, rt, _, _, tr := setup()
		e.config.ProjectWorkspacePath = root
		e.config.RetryDelay = 0
		e.apiKeyMinter = &stubAPIKeyMinter{mintKey: "sk-vornik-test"}
		spy := &notifySpy{}
		e.notifier = spy
		e.SetWorkflowResolver(s6OneStepResolver())
		rt.outputJSON = `{"status":"COMPLETED","message":"done"}`
		rt.mu.Lock()
		rt.onStart = func(c *runtime.ContainerConfig) {
			_ = os.WriteFile(filepath.Join(c.ProjectDir, file), []byte("change\n"), 0o644)
		}
		rt.mu.Unlock()
		t.Cleanup(func() { _ = e.Stop(context.Background()) })
		tr.AddTask(task)
		require.NoError(t, e.Execute(task.ID))
		require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
		got, _ := tr.Get(context.Background(), task.ID)
		require.Equal(t, persistence.TaskStatusCompleted, got.Status)
		spy.mu.Lock()
		defer spy.mu.Unlock()
		return spy.n
	}
	notified := run(replayTask("r3"), "replay.txt")
	_, err := os.Stat(filepath.Join(projectDir, "replay.txt"))
	assert.True(t, os.IsNotExist(err), "a replay's change must not reach the project")
	assert.Equal(t, 0, notified, "a replay notifies no one")
	assert.Empty(t, gitIn(t, projectDir, "status", "--porcelain"))

	notified = run(plainTask("p3"), "plain.txt")
	_, err = os.Stat(filepath.Join(projectDir, "plain.txt"))
	assert.NoError(t, err, "an ordinary task merges as before")
	assert.Equal(t, 1, notified)
}

// A replay's children are replays: the block is copied, and the goal origin
// when the parent's block is trusted; an ordinary task's children are left
// alone. Through createDelegatedTasks, the delegation path.
func TestReplay_ChildrenAreReplays_1076(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parent     *persistence.Task
		wantBlock  bool
		wantOrigin string
	}{
		{"trusted replay", replayTask("par-1"), true, persistence.TaskGoalOriginCounterfactual},
		{"forged block", func() *persistence.Task {
			p := replayTask("par-2")
			p.GoalOrigin = persistence.TaskGoalOriginREST
			return p
		}(), true, persistence.TaskGoalOriginDelegation},
		{"ordinary", plainTask("par-3"), false, persistence.TaskGoalOriginDelegation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, _, _, tr := setup()
			require.NoError(t, e.createDelegatedTasks(context.Background(), tc.parent, []delegatedTaskSpec{{Prompt: "child"}}, persistence.DelegationModeParallel))
			tr.mu.Lock()
			defer tr.mu.Unlock()
			require.Len(t, tr.tasks, 1)
			for _, c := range tr.tasks {
				assert.Equal(t, tc.wantBlock, isReplayTask(c), "child is a replay")
				assert.Equal(t, tc.wantOrigin, c.GoalOrigin)
				var p struct {
					Context map[string]any `json:"context"`
				}
				require.NoError(t, json.Unmarshal(c.Payload, &p))
				assert.Equal(t, "child", p.Context["prompt"], "the child's own prompt is kept")
			}
		})
	}
}

// Review 7b8b, then GitHub #1108 item 10: a child of a replay whose payload
// (or payload context) is not a JSON object is refused, not inserted with a
// string-wrapped copy no reader can parse. Refusing creates nothing, so it
// still fails closed. A child of an ordinary task is never refused.
func TestInheritReplay_RefusesAnUndecodableChild_1108Item10(t *testing.T) {
	for _, payload := range []string{`not json`, `["a"]`, `{"context":"not an object"}`} {
		child := &persistence.Task{ID: "c", Payload: []byte(payload)}
		err := inheritReplay(replayTask("par"), child)
		require.Error(t, err, "payload %s", payload)
		assert.ErrorIs(t, err, errReplayRefused)
		assert.Equal(t, payload, string(child.Payload), "a refused child is left as it was")
	}
	ordinary := &persistence.Task{ID: "p", Payload: []byte(`{}`)}
	child := &persistence.Task{ID: "c", Payload: []byte(`not json`)}
	assert.NoError(t, inheritReplay(ordinary, child), "a child of an ordinary task is not inspected")
	ok := &persistence.Task{ID: "c", Payload: []byte(`{"context":{"prompt":"x"}}`)}
	require.NoError(t, inheritReplay(replayTask("par"), ok))
	assert.True(t, isReplayTask(ok))
}

// Review 7b8b: every place the executor inserts a task either refuses in a
// replay (call_project, spawn_project) or makes the child a replay
// (inheritReplay). A new insert site fails here until it is classified.
func TestReplay_EveryTaskInsertIsGuarded_1076(t *testing.T) {
	want := map[string]int{"call_project.go": 1, "spawn_project.go": 1, "checkpoint.go": 1, "plan.go": 2}
	guard := map[string]string{"call_project.go": "refuseInReplay(", "spawn_project.go": "refuseInReplay(",
		"checkpoint.go": "inheritReplay(parent, child)", "plan.go": "inheritReplay(parent, child)"}
	ents, err := os.ReadDir(".")
	require.NoError(t, err)
	got := map[string]int{}
	examined := 0
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || filepath.Ext(n) != ".go" || strings.HasSuffix(n, "_test.go") {
			continue
		}
		examined++
		b, err := os.ReadFile(n)
		require.NoError(t, err)
		if c := strings.Count(string(b), "taskRepo.Create("); c > 0 {
			got[n] = c
			g, ok := guard[n]
			if !ok {
				t.Errorf("%s inserts a task and is not classified: refuse it in a replay or call inheritReplay, then list it here", n)
				continue
			}
			assert.GreaterOrEqual(t, strings.Count(string(b), g), c, "%s: every insert needs its guard %s", n, g)
		}
	}
	assert.Equal(t, want, got, "the task inserts in internal/executor")
	t.Logf("examined %d non-test files; %d insert sites, all guarded", examined, 5)
}

// Review 7b8b: a replay skips the chat notifier, but the completion observers
// (in-process waiters, per-task pushes) still run.
func TestReplay_NotifierSkippedObserversRun_1076(t *testing.T) {
	e, _, _, _, _ := setup()
	notifier, observer := &notifySpy{}, &notifySpy{}
	e.notifier = notifier
	e.AddCompletionObserver(observer)
	e.notifyCompletion(context.Background(), replayTask("r5"), true, "done", true)
	assert.Equal(t, 0, notifier.n, "no chat notification for a replay")
	assert.Equal(t, 1, observer.n, "waiters are still released")
}

// Review 7b8b: a refused call_project without on_fail fails the task with the
// refusal class, through the executor loop, and creates no callee.
func TestReplay_RefusedStepWithoutOnFailFailsTheTask_1076(t *testing.T) {
	tr := NewMockTaskRepo()
	e := NewWithOptions(NewMockRuntime(), NewMockExecRepo(), NewMockArtifactRepo(), tr, nil)
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf"}},
		swarms:   map[string]*registry.Swarm{"s1": {ID: "s1"}},
		workflows: map[string]*registry.Workflow{"wf": {ID: "wf", Entrypoint: "call", MaxIterations: 10, MaxStepVisits: 10,
			Steps:     map[string]registry.WorkflowStep{"call": {Type: "call_project", TargetProject: "p2", TargetWorkflow: "w", OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	t.Cleanup(func() { _ = e.Stop(context.Background()) })
	tr.AddTask(replayTask("r6"))
	require.NoError(t, e.Execute("r6"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
	got, err := tr.Get(context.Background(), "r6")
	require.NoError(t, err)
	require.Equal(t, persistence.TaskStatusFailed, got.Status)
	require.NotNil(t, got.LastError)
	assert.Contains(t, *got.LastError, ClassReplaySideEffectRefused)
	tr.mu.Lock()
	assert.Len(t, tr.tasks, 1, "no callee task was created")
	tr.mu.Unlock()
}
