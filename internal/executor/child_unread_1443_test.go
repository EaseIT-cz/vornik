package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1443 (found at review, 2026-12-26): the summary for the step that
// merges the subtasks' results was written before their files were read. A
// file that could not be read was left out, and the summary still counted it,
// so the report named no gap. The run is the real one over a real store; only
// the container is a stand-in.
func TestChildArtifacts1443_E2E_AnUnreadFileIsNotCounted(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	store, err := artifacts.New(artifacts.WithBasePath(base))
	require.NoError(t, err)

	tr, er := NewMockTaskRepo(), NewMockExecRepo()
	ar := &childRowsRepo{}
	parent := &persistence.Task{ID: "t-merge-1443", ProjectID: "p1", Status: persistence.TaskStatusLeased,
		Attempt: 1, MaxAttempts: 1, CreatedAt: time.Now(), Payload: []byte(`{"context":{"prompt":"merge"}}`)}
	tr.AddTask(parent)
	child := func(id string, files map[string]string) {
		tr.AddTask(&persistence.Task{ID: id, ProjectID: "p1", ParentTaskID: &parent.ID,
			Status: persistence.TaskStatusCompleted, CreatedAt: t0, DelegationMode: delegationMode(persistence.DelegationModeParallel)})
		require.NoError(t, er.Create(ctx, completedExec("exec-"+id, id, t0)))
		for name, path := range files {
			ar.artifacts = append(ar.artifacts, artifactFor("exec-"+id, id, name, path))
		}
	}
	stored := func(name string) string {
		p := filepath.Join(base, "p1", "exec", name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("text of "+name), 0o600))
		return p
	}
	child("child-whole-0001", map[string]string{"a.md": stored("a.md")})
	child("child-lost-00002", map[string]string{"b.md": filepath.Join(base, "p1", "exec", "gone.md")})
	child("child-partly-003", map[string]string{"c.md": stored("c.md"), "d.md": filepath.Join(base, "p1", "exec", "gone2.md")})
	// Its record names a place from which nothing may be staged, as after a
	// change of storage.artifacts_path.
	child("child-moved-0004", map[string]string{"e.md": filepath.Join(t.TempDir(), "e.md")})
	child("child-empty-0005", nil)

	type seen struct {
		Summary map[string]any
		Files   []string
	}
	var starts []seen
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{`{"status":"COMPLETED","message":"merged"}`}
	rt.onStart = func(c *runtime.ContainerConfig) {
		var in struct {
			Context struct {
				Summary map[string]any `json:"inputArtifactsSummary"`
			} `json:"context"`
		}
		raw, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		_ = json.Unmarshal(raw, &in)
		s := seen{Summary: in.Context.Summary}
		entries, _ := os.ReadDir(filepath.Join(c.WorkspaceDir, "artifacts", "in"))
		for _, f := range entries {
			s.Files = append(s.Files, f.Name())
		}
		starts = append(starts, s)
	}

	e := NewWithOptions(rt, er, ar, tr, nil, WithArtifactStore(store))
	e.config.RetryDelay = 0
	e.config.ArtifactStoragePath = base
	done := make(chan struct{})
	e.judgeRunner = &stubJudgeRunner{done: done}
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1",
			HallucinationJudge: registry.ProjectHallucinationJudge{Enabled: true}}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "writer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
		workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "merge",
			Steps:     map[string]registry.WorkflowStep{"merge": {Type: "agent", Role: "writer", StageChildArtifacts: true, OnSuccess: "done"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	require.NoError(t, e.Execute(parent.ID))
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}

	require.Len(t, starts, 1)
	assert.ElementsMatch(t, []string{childShortID("child-whole-0001") + "-a.md", childShortID("child-partly-003") + "-c.md"}, starts[0].Files)
	assert.Equal(t, map[string]any{
		"expected": 5.0, "staged": 2.0, "missing": []any{}, "empty": []any{"child-empty-0005"},
		"unread": []any{"child-lost-00002", "child-moved-0004", "child-partly-003"},
	}, starts[0].Summary)
}

// The step runs again with the same inputs after a failure of its container:
// the files left out the first time are no longer in the list, and the summary
// must still name them.
func TestChildArtifacts1443_ASecondAttemptSaysTheSame(t *testing.T) {
	s := &childArtifactSummary{childOf: map[string]string{"a": "c1", "b": "c2"}}
	kept := []map[string]string{{"name": "a", "path": "/app/workspace/artifacts/in/a"}}
	for range 2 {
		s.countStaged(kept)
		assert.Equal(t, 1, s.Staged)
		assert.Equal(t, []string{"c2"}, s.Unread)
	}
}

// childRowsRepo answers for the children and takes the step's own rows.
type childRowsRepo struct{ gatherFakeArtifactRepo }

func (*childRowsRepo) Create(context.Context, *persistence.Artifact) error { return nil }
