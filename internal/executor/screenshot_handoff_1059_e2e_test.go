package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1059 (screenshot design §1, §3 step 4, §8): a screenshot the bridge
// writes flat into artifacts/out/ during a capture step is harvested and
// handed to the next step, whose input lists it, so the entrypoint turns it
// into an image block for that step's model. This is the route the design
// relies on instead of a new one.
func TestScreenshotHandoff_CaptureThenLook_1059(t *testing.T) {
	pngBytes := "\x89PNG\r\n\x1a\nSCREENSHOT-1059"
	storeBase := t.TempDir()
	store, err := artifacts.New(artifacts.WithBasePath(storeBase))
	require.NoError(t, err)

	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{
		`{"status":"COMPLETED","message":"captured"}`,
		`{"status":"COMPLETED","message":"looked"}`,
	}
	rt.artifactFilesSequence = []map[string]string{{"screenshot-1.png": pngBytes}, {}}
	var mu sync.Mutex
	var inputs [][]byte
	rt.onStart = func(c *runtime.ContainerConfig) {
		b, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		mu.Lock()
		inputs = append(inputs, b)
		mu.Unlock()
	}

	er, tr := NewMockExecRepo(), NewMockTaskRepo()
	e := NewWithOptions(rt, er, &stubArtifactRepo{}, tr, nil, WithArtifactStore(store))
	e.config.RetryDelay = 0
	e.config.ArtifactStoragePath = storeBase
	judgeDone := make(chan struct{})
	e.judgeRunner = &stubJudgeRunner{done: judgeDone}
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1",
			HallucinationJudge: registry.ProjectHallucinationJudge{Enabled: true}}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
			{Name: "designer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}},
			{Name: "reviewer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}},
		}}},
		workflows: map[string]*registry.Workflow{"wf1": {ID: "wf1", Entrypoint: "capture",
			Steps: map[string]registry.WorkflowStep{
				"capture": {Type: "agent", Role: "designer", OnSuccess: "look"},
				"look":    {Type: "agent", Role: "reviewer", OnSuccess: "done"},
			},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	const taskID = "t-1059-shot"
	tr.AddTask(&persistence.Task{ID: taskID, ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"screenshot the page, then review it"}}`), CreatedAt: time.Now()})

	require.NoError(t, e.Execute(taskID))
	select {
	case <-judgeDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the workflow did not finish")
	}
	task, err := tr.Get(context.Background(), taskID)
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskStatusCompleted, task.Status)

	staged := rt.StagedInputsSeen()
	require.Len(t, staged, 2)
	assert.Equal(t, pngBytes, staged[1]["screenshot-1.png"], "the look step's workspace holds the exact screenshot")

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, inputs, 2)
	var in struct {
		Context struct {
			InputArtifacts []map[string]string `json:"inputArtifacts"`
		} `json:"context"`
	}
	require.NoError(t, json.Unmarshal(inputs[1], &in))
	found := false
	for _, a := range in.Context.InputArtifacts {
		if strings.HasSuffix(a["path"], ".png") && strings.Contains(a["name"], "screenshot-1") {
			found = true
		}
	}
	assert.True(t, found, "the look step's input lists the PNG, which the entrypoint sends as an image block: %+v", in.Context.InputArtifacts)
}
