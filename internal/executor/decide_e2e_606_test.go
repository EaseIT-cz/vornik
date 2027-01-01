package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #606 (collaborative-steps design §2.2, §2.3), through the real
// executor loop: a parent fans out `attempts`, its children complete, and on
// resume the decide join runs as a no-model container whose task.json carries
// the decide spec, whose environment carries no credential, and whose
// harvested decision.json is counted.
func TestDecideJoin_RunsTheDeciderOnResume_606(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	commitIn(t, filepath.Join(root, "p1"), "calc.txt", "base\n")
	storeBase := t.TempDir()
	store, err := artifacts.New(artifacts.WithBasePath(storeBase))
	require.NoError(t, err)
	rt := NewMockRuntime()
	er, tr := NewMockExecRepo(), NewMockTaskRepo()
	ar := &decideArtRepo{}
	e := NewWithOptions(rt, er, ar, tr, nil, WithArtifactStore(store))
	e.config.ArtifactStoragePath = storeBase
	e.config.ProjectWorkspacePath = root
	e.config.RetryDelay = 0
	e.metrics = NewMetrics(prometheus.NewRegistry())
	resolver := &MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "best"}},
		// The attempts' role has an output contract, as the bench's coder
		// does; the decide step runs as that role but calls no model, so the
		// contract must not apply to the decider's result (arm D pilot 5).
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "implementer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"},
				RequiredOutputKeys: []string{"implementation:object"}}}}},
		workflows: map[string]*registry.Workflow{"best": {ID: "best", Entrypoint: "attempt", ResumeAfterChildren: true,
			Steps: map[string]registry.WorkflowStep{
				"attempt": {Type: "parallel", Join: "decide", JoinPolicy: "best_effort",
					Attempts: &registry.WorkflowAttempts{Role: "implementer", Models: []string{"m-a", "m-b"}},
					Branches: []registry.WorkflowBranch{
						{ID: "attempt-1", Role: "implementer", Prompt: "fix", Model: "m-a"},
						{ID: "attempt-2", Role: "implementer", Prompt: "fix", Model: "m-b"}}},
				"decide": {Type: "decide", OnSuccess: "done",
					Decide: &registry.WorkflowDecide{Candidate: "candidate.patch", Command: "go test ./...", Timeout: "2m"}},
			},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	}
	e.SetWorkflowResolver(resolver)
	var mu sync.Mutex
	var inputs [][]byte
	var envs []map[string]string
	staged := map[string]string{} // artifacts/in/<staged name> -> its content
	rt.mu.Lock()
	rt.onStart = func(c *runtime.ContainerConfig) {
		b, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		// The staging list: the decider's artifacts/in/<name>, copied from
		// sourcePath.
		var in struct {
			Context struct {
				InputArtifacts []map[string]string `json:"inputArtifacts"`
			} `json:"context"`
		}
		_ = json.Unmarshal(b, &in)
		mu.Lock()
		inputs, envs = append(inputs, b), append(envs, c.EnvVars)
		for _, en := range in.Context.InputArtifacts {
			if body, err := os.ReadFile(en["sourcePath"]); err == nil {
				staged[path.Join("artifacts", "in", en["name"])] = string(body)
			}
		}
		mu.Unlock()
	}
	rt.mu.Unlock()
	rt.outputJSONSequence = []string{`{"status":"COMPLETED","message":"decide: attempt-2 won"}`}
	rt.artifactFilesSequence = []map[string]string{{"decision.json": `{"mode":"tests","result":"winner","winner":"attempt-2","candidates":[{"branch":"attempt-1","applied":true,"passed":false,"exit":"1"},{"branch":"attempt-2","applied":true,"passed":true,"exit":"0"}]}`}}
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	tr.AddTask(&persistence.Task{ID: "parent", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"fix the bug"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute("parent"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)

	var children []*persistence.Task
	children, err = tr.GetChildren(context.Background(), "parent")
	require.NoError(t, err)
	require.Len(t, children, 2, "the fan-out created one child per attempt")
	for i, c := range children {
		var p struct {
			BranchID string         `json:"branch_id"`
			Context  map[string]any `json:"context"`
		}
		require.NoError(t, json.Unmarshal(c.Payload, &p))
		assert.Equal(t, true, p.Context["no_merge_back"])
		assert.Contains(t, []string{"m-a", "m-b"}, p.Context["task_model"])
		c.Status = persistence.TaskStatusCompleted
		// The attempt's output as the store keeps it: under its harvested
		// name (disambiguateArtifactName), beside an unrelated output.
		execID := fmt.Sprintf("exec_attempt_%d", i)
		require.NoError(t, er.Create(context.Background(), completedExec(execID, c.ID, time.Now())))
		require.NoError(t, os.MkdirAll(filepath.Join(storeBase, "p1"), 0o755)) // the project's own store folder
		patch := filepath.Join(storeBase, "p1", fmt.Sprintf("cand%d.patch", i))
		require.NoError(t, os.WriteFile(patch, []byte("diff of "+p.BranchID), 0o600))
		other := filepath.Join(storeBase, "p1", fmt.Sprintf("other%d.patch", i))
		require.NoError(t, os.WriteFile(other, []byte("not the candidate"), 0o600))
		ar.add(artifactFor(execID, c.ID, disambiguateArtifactName("candidate.patch", execID+"ab1"+fmt.Sprint(i), time.Now()), patch))
		ar.add(artifactFor(execID, c.ID, disambiguateArtifactName("fix.patch", execID+"ab1"+fmt.Sprint(i), time.Now()), other))
	}

	parent, _ := tr.Get(context.Background(), "parent")
	require.Equal(t, persistence.TaskStatusWaitingForChildren, parent.Status)
	parent.Status = persistence.TaskStatusLeased
	require.NoError(t, e.Execute("parent"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)

	p2, _ := tr.Get(context.Background(), "parent")
	require.NotNil(t, p2)
	msg := ""
	if p2.LastError != nil {
		msg = *p2.LastError
	}
	assert.Equal(t, persistence.TaskStatusCompleted, p2.Status, "a winning decision completes the parent (err=%s)", msg)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, inputs, 1, "only the decide join starts a container in the parent")
	var in struct {
		Decide struct {
			Command    string           `json:"command"`
			Candidates []map[string]any `json:"candidates"`
		} `json:"decide"`
	}
	require.NoError(t, json.Unmarshal(inputs[0], &in))
	assert.Equal(t, "go test ./...", in.Decide.Command)
	var withBase struct {
		Decide struct {
			BaseCommit string `json:"base_commit"`
		} `json:"decide"`
	}
	require.NoError(t, json.Unmarshal(inputs[0], &withBase))
	assert.Equal(t, gitIn(t, filepath.Join(root, "p1"), "rev-parse", "HEAD"), withBase.Decide.BaseCommit, "the decider gets the fan-out's base")
	require.Len(t, in.Decide.Candidates, 2)
	// The arm D pilot (2026-12-12): every decision saw "no candidate",
	// because the path named a file the staging never wrote. Each path must
	// name a staged file holding that attempt's own patch.
	for _, c := range in.Decide.Candidates {
		p, _ := c["path"].(string)
		assert.Equal(t, "diff of "+c["branch"].(string), staged[p], "candidate %v: its path %q names the staged patch", c["branch"], p)
	}
	assert.Equal(t, "decide", envs[0]["VORNIK_STEP_MODE"])
	for _, k := range []string{"VORNIK_API_KEY", "VORNIK_LLM_API_KEY", "VORNIK_API_URL", "VORNIK_LLM_MODEL"} {
		_, has := envs[0][k]
		assert.False(t, has, "the decide container must not carry %s", k)
	}
	assert.Equal(t, 1.0, testutil.ToFloat64(e.metrics.DecideOutcomesTotal.WithLabelValues("p1", "winner")))
	assert.Equal(t, 1.0, testutil.ToFloat64(e.metrics.DecideCandidatesTotal.WithLabelValues("p1", "passed")))
	_ = er
}

// GitHub #1070 (collaborative-steps design §2.5), through the real executor
// loop: when no candidate passes, the decide step fails, routes to its
// on_fail step, and that escalation step receives decision.json and the
// losing candidates' patches the decider saved, as a successful step's
// outputs would be handed on. Before the change it received nothing.
func TestDecideJoin_NoPassingHandsTheRecordToTheEscalationStep_1070(t *testing.T) {
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p1")
	commitIn(t, filepath.Join(root, "p1"), "calc.txt", "base\n")
	storeBase := t.TempDir()
	store, err := artifacts.New(artifacts.WithBasePath(storeBase))
	require.NoError(t, err)
	rt := NewMockRuntime()
	er, tr := NewMockExecRepo(), NewMockTaskRepo()
	e := NewWithOptions(rt, er, &stubArtifactRepo{}, tr, nil, WithArtifactStore(store))
	e.config.ArtifactStoragePath = storeBase
	e.config.ProjectWorkspacePath = root
	e.config.RetryDelay = 0
	e.metrics = NewMetrics(prometheus.NewRegistry())
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "best"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "implementer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}},
			{Name: "senior", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"best": {ID: "best", Entrypoint: "attempt", ResumeAfterChildren: true,
			Steps: map[string]registry.WorkflowStep{
				"attempt": {Type: "parallel", Join: "decide", JoinPolicy: "best_effort",
					Attempts: &registry.WorkflowAttempts{Role: "implementer", Models: []string{"m-a", "m-b"}},
					Branches: []registry.WorkflowBranch{
						{ID: "attempt-1", Role: "implementer", Prompt: "fix", Model: "m-a"},
						{ID: "attempt-2", Role: "implementer", Prompt: "fix", Model: "m-b"}}},
				"decide": {Type: "decide", OnSuccess: "done", OnFail: "escalate",
					Decide: &registry.WorkflowDecide{Candidate: "candidate.patch", Command: "go test ./...", Timeout: "2m"}},
				"escalate": {Type: "agent", Role: "senior", Prompt: "the cheap attempts failed; read decision.json", OnSuccess: "done"},
			},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	var mu sync.Mutex
	var inputs [][]byte
	rt.mu.Lock()
	rt.onStart = func(c *runtime.ContainerConfig) {
		b, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		mu.Lock()
		inputs = append(inputs, b)
		mu.Unlock()
	}
	rt.mu.Unlock()
	rt.outputJSONSequence = []string{
		`{"status":"FAILED","message":"decide_no_passing_candidate: no candidate passed the tests"}`,
		`{"status":"COMPLETED","message":"fixed"}`,
	}
	rt.artifactFilesSequence = []map[string]string{
		{"decision.json": `{"mode":"tests","result":"no_passing","candidates":[{"branch":"attempt-1","passed":false,"exit":"1","patch_saved":true}]}`,
			"candidate-attempt-1.patch": "--- a/calc.txt\n+++ b/calc.txt\n"},
		{},
	}
	t.Cleanup(func() { _ = e.Stop(context.Background()) })

	tr.AddTask(&persistence.Task{ID: "parent", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"fix the bug"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute("parent"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)
	children, err := tr.GetChildren(context.Background(), "parent")
	require.NoError(t, err)
	for _, c := range children {
		c.Status = persistence.TaskStatusCompleted
	}
	parent, _ := tr.Get(context.Background(), "parent")
	require.Equal(t, persistence.TaskStatusWaitingForChildren, parent.Status)
	parent.Status = persistence.TaskStatusLeased
	require.NoError(t, e.Execute("parent"))
	require.Eventually(t, func() bool { return e.ActiveCount() == 0 }, 10*time.Second, 20*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, inputs, 2, "the decide container, then the escalation step")
	var esc struct {
		Context struct {
			InputArtifacts []map[string]string `json:"inputArtifacts"`
		} `json:"context"`
	}
	require.NoError(t, json.Unmarshal(inputs[1], &esc))
	names := map[string]string{}
	for _, a := range esc.Context.InputArtifacts {
		names[OriginalArtifactName(a["name"])] = a["class"]
	}
	assert.Equal(t, "output", names["decision.json"], "the escalation step must receive the decide record: %v", names)
	assert.Equal(t, "output", names["candidate-attempt-1.patch"], "and the losing candidate's patch: %v", names)
	if p2, _ := tr.Get(context.Background(), "parent"); p2 != nil {
		assert.Equal(t, persistence.TaskStatusCompleted, p2.Status)
	}
	// The hand-off is checkpointed, so a resume of the escalation restages it.
	execs, err := er.List(context.Background(), persistence.ExecutionFilter{TaskID: func() *string { s := "parent"; return &s }()})
	require.NoError(t, err)
	checkpointed := false
	for _, ex := range execs {
		var st struct {
			StepHandoffs map[string][]map[string]string `json:"stepHandoffs"`
		}
		if json.Unmarshal(ex.StateSnapshot, &st) == nil && len(st.StepHandoffs["decide"]) > 0 {
			checkpointed = true
		}
	}
	assert.True(t, checkpointed, "the failed decide step's hand-off must be checkpointed (%d executions)", len(execs))
}

// decideArtRepo lists artifacts by execution and task, as the store does,
// and keeps the rows the executor writes.
type decideArtRepo struct {
	mu sync.Mutex
	gatherFakeArtifactRepo
}

func (r *decideArtRepo) add(a *persistence.Artifact) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.artifacts = append(r.artifacts, a)
}

func (r *decideArtRepo) Create(_ context.Context, a *persistence.Artifact) error {
	r.add(a)
	return nil
}

func (r *decideArtRepo) GetByHash(_ context.Context, _ string) (*persistence.Artifact, error) {
	return nil, persistence.ErrNotFound
}

func (r *decideArtRepo) List(ctx context.Context, f persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gatherFakeArtifactRepo.List(ctx, f)
}
