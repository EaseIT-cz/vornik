package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1384, design 06 §9.9. Found at: executor-e2e, by the journeys that
// kill a real daemon (test/e2e/journeys: TestWorkOfEarlierStepsSurvives,
// TestKilledWhileAToolRuns), which are the regression tests at that level.
// These fix the rules one by one.
type continueHarness struct {
	e          *Executor
	rt         *MockRuntime
	er         *MockExecRepo
	projectDir string
	wt         string
	exec       *persistence.Execution
	saw        bool // the started container found the earlier step's file
}

// newContinueHarness is an execution interrupted in its second step. The
// first one left colour.txt in the task's worktree.
func newContinueHarness(t *testing.T, status persistence.ExecutionStatus, state executionState) *continueHarness {
	t.Helper()
	s6DaemonGitHome(t, "")
	root := newGitWorkspaceForProject(t, "p")
	e, rt, er, _, tr := setup()
	e.config.RetryDelay = 0
	e.config.ProjectWorkspacePath = root
	agent := registry.WorkflowStep{Type: "agent", Role: "worker", OnSuccess: "done"}
	first := agent
	first.OnSuccess = "second"
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"p": {ID: "p", SwarmID: "s", DefaultWorkflowID: "wf"}},
		swarms: map[string]*registry.Swarm{"s": {ID: "s", Roles: []registry.SwarmRole{
			{Name: "worker", Runtime: registry.SwarmRoleRuntime{Image: "img"}}}}},
		workflows: map[string]*registry.Workflow{"wf": {ID: "wf", Entrypoint: "first",
			Steps:     map[string]registry.WorkflowStep{"first": first, "second": agent},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}},
	})
	h := &continueHarness{e: e, rt: rt, er: er, projectDir: filepath.Join(root, "p")}
	var err error
	h.wt, err = createWorktree(context.Background(), h.projectDir, "t1", zerolog.Nop())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(h.wt, "colour.txt"), []byte("blue"), 0o644))
	rt.outputJSON = `{"status":"COMPLETED","message":"painted"}`
	rt.onStart = func(*runtime.ContainerConfig) {
		_, err := os.Stat(filepath.Join(h.wt, "colour.txt"))
		h.saw = err == nil
	}

	state.CurrentStepID, state.CompletedSteps = "second", []string{"first"}
	snap, err := json.Marshal(state)
	require.NoError(t, err)
	step := "second"
	h.exec = &persistence.Execution{ID: "x1", TaskID: "t1", ProjectID: "p", WorkflowID: "wf", Status: status,
		StateSnapshot: snap, CurrentStepID: &step, CompletedSteps: []string{"first"}}
	require.NoError(t, er.Create(context.Background(), h.exec))
	tr.AddTask(&persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusRunning, MaxAttempts: 3, CreatedAt: time.Now()})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.Stop(ctx)
	})
	return h
}

func (h *continueHarness) finish(t *testing.T) persistence.ExecutionStatus {
	t.Helper()
	require.Eventually(t, func() bool { return !h.e.IsExecuting("t1") }, 30*time.Second, 10*time.Millisecond)
	return h.er.snapshotStatus("x1")
}

func TestContinue1384_InterruptedRunKeepsItsWorktree(t *testing.T) {
	for name, c := range map[string]struct {
		status persistence.ExecutionStatus
		state  executionState
		start  func(*continueHarness) error
	}{
		"killed": {persistence.ExecutionStatusRunning, executionState{}, func(h *continueHarness) error {
			return h.e.Recover(context.Background())
		}},
		"stopped": {persistence.ExecutionStatusPaused, executionState{PausedReason: PauseReasonShutdown}, func(h *continueHarness) error {
			return h.e.Recover(context.Background())
		}},
		"paused by an operator": {persistence.ExecutionStatusPaused, executionState{PausedReason: PauseReasonOperator}, func(h *continueHarness) error {
			require.NoError(t, h.e.taskRepo.UpdateStatus(context.Background(), "t1", persistence.TaskStatusPending))
			_, err := h.e.Resume("t1")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newContinueHarness(t, c.status, c.state)
			require.NoError(t, c.start(h))
			require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
			require.True(t, h.saw, "the second step works in the worktree the first one left")
			b, err := os.ReadFile(filepath.Join(h.projectDir, "colour.txt"))
			require.NoError(t, err, "the first step's file is merged at the end")
			require.Equal(t, "blue", string(b))
		})
	}
}

// An operator's retry from a step begins with a clean worktree, as before.
func TestContinue1384_RetryFromStepStartsClean(t *testing.T) {
	h := newContinueHarness(t, persistence.ExecutionStatusFailed, executionState{})
	require.NoError(t, h.e.recoverExecution(context.Background(), h.exec, false))
	require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
	require.False(t, h.saw)
}

// A worktree that does not verify is replaced, and only after the container
// that works in it has ended.
func TestContinue1384_NoWorktreeIsReplacedUnderALiveContainer(t *testing.T) {
	h := newContinueHarness(t, persistence.ExecutionStatusRunning, executionState{})
	require.NoError(t, os.WriteFile(filepath.Join(h.wt, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	h.rt.registerLiveContainer("t1")
	require.NoError(t, h.e.Recover(context.Background()))
	require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
	require.False(t, h.saw)
	c, _ := h.rt.GetContainerByTask(context.Background(), "t1")
	require.Nil(t, c, "the old container was ended")
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	require.Contains(t, h.rt.removed, "container-t1")
}

type lostPodman struct{ *MockRuntime }

func (lostPodman) GetContainerByTask(context.Context, string) (*runtime.Container, error) {
	return nil, errors.New("podman does not answer")
}

func TestContinue1384_WorktreeStaysWhenPodmanDoesNotAnswer(t *testing.T) {
	h := newContinueHarness(t, persistence.ExecutionStatusFailed, executionState{})
	h.e.runtime = lostPodman{h.rt}
	require.Error(t, h.e.endContainerOnWorktree(context.Background(), h.projectDir, "t1"))
	require.NoError(t, h.e.recoverExecution(context.Background(), h.exec, false))
	require.Equal(t, persistence.ExecutionStatusFailed, h.finish(t))
	require.Zero(t, h.rt.StartCalls())
	require.FileExists(t, filepath.Join(h.wt, "colour.txt"))
}

// The runtime answers "not found" with an error; that is no failure.
func TestContinue1384_NoContainerIsNoError(t *testing.T) {
	h := newContinueHarness(t, persistence.ExecutionStatusRunning, executionState{})
	require.NoError(t, h.e.endContainerOnWorktree(context.Background(), h.projectDir, "t1"))
}

// A re-attached step's files are read where its container wrote them, and are
// judged from the time the step began, not from the re-attach.
func TestContinue1384_ReattachedStepKeepsItsFilesAndItsStart(t *testing.T) {
	root := execTempRoot(t)
	began := time.Now().Add(-10 * time.Minute)
	state := executionState{InFlightStepID: "second", InFlightContainerID: "c1", InFlightTempRoot: root,
		InFlightBaseline: &stepBaseline{StartedAt: began, Artifacts: ArtifactDirSnapshot{}}}
	h := newContinueHarness(t, persistence.ExecutionStatusRunning, state)
	out := filepath.Join(root, "workspace", "artifacts", "out")
	require.NoError(t, os.MkdirAll(out, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "output"), 0o755))
	report := filepath.Join(out, "report.md")
	require.NoError(t, os.WriteFile(report, []byte("done"), 0o644))
	require.NoError(t, os.Chtimes(report, began.Add(time.Minute), began.Add(time.Minute))) // before the crash
	require.NoError(t, os.WriteFile(filepath.Join(root, "output", "result.json"), []byte(
		`{"status":"COMPLETED","message":"painted","outputArtifacts":[{"path":"/app/workspace/artifacts/out/report.md"}]}`), 0o644))
	h.rt.inspectByID = map[string]*runtime.Container{"c1": {ID: "c1", Status: runtime.StatusRunning}}
	h.rt.registerLiveContainer("t1")

	require.NoError(t, h.e.Recover(context.Background()))
	require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
	require.Zero(t, h.rt.StartCalls(), "the step is not run again")
	require.NoDirExists(t, root, "the container's temporary folder goes with the step")
	require.FileExists(t, filepath.Join(h.projectDir, "colour.txt"))
}

// execTempRoot is a folder as the daemon makes one for an agent run.
func execTempRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", execTempPrefix+"*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

// A container whose folders or whose record are not there is ended and its
// step runs again. The daemon deletes the folder a checkpoint names, so a path
// that is no folder of an agent run is never taken, and stays.
func TestContinue1384_NoReattachWithoutFoldersOrRecord(t *testing.T) {
	baseline := &stepBaseline{StartedAt: time.Now()}
	for name, c := range map[string]struct {
		// path returns what the checkpoint names, and the folder that must
		// stay ("" for none).
		path     func(t *testing.T) (named, stays string)
		baseline *stepBaseline
	}{
		"a checkpoint of an older daemon": {func(t *testing.T) (string, string) {
			root := execTempRoot(t)
			return root, root
		}, nil},
		"the folder is gone": {func(t *testing.T) (string, string) {
			root := execTempRoot(t)
			require.NoError(t, os.RemoveAll(root))
			return root, ""
		}, baseline},
		"outside the temporary folder": {func(t *testing.T) (string, string) {
			root := filepath.Join(t.TempDir(), execTempPrefix+"1")
			return root, root
		}, baseline},
		"another folder in the temporary folder": {func(t *testing.T) (string, string) {
			root, err := os.MkdirTemp("", "another-")
			require.NoError(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(root) })
			return root, root
		}, baseline},
		"the temporary folder itself": {func(t *testing.T) (string, string) {
			tmp := filepath.Join(t.TempDir(), execTempPrefix+"tmp")
			require.NoError(t, os.MkdirAll(tmp, 0o755))
			t.Setenv("TMPDIR", tmp)
			return tmp, tmp
		}, baseline},
		"a symbolic link": {func(t *testing.T) (string, string) {
			target, link := t.TempDir(), execTempRoot(t)
			require.NoError(t, os.Remove(link))
			require.NoError(t, os.Symlink(target, link))
			return link, target
		}, baseline},
		"a path with ..": {func(t *testing.T) (string, string) {
			target := t.TempDir()
			rel, err := filepath.Rel(os.TempDir(), target)
			require.NoError(t, err)
			return execTempRoot(t) + "/../" + rel, target
		}, baseline},
		"a path that ends with ..": {func(t *testing.T) (string, string) {
			root := execTempRoot(t)
			return root + "/..", root
		}, baseline},
	} {
		t.Run(name, func(t *testing.T) {
			named, stays := c.path(t)
			keep := filepath.Join(stays, "keep.txt")
			if stays != "" {
				require.NoError(t, os.MkdirAll(stays, 0o755))
				require.NoError(t, os.WriteFile(keep, []byte("x"), 0o644))
			}
			h := newContinueHarness(t, persistence.ExecutionStatusRunning, executionState{InFlightStepID: "second",
				InFlightContainerID: "container-t1", InFlightTempRoot: named, InFlightBaseline: c.baseline})
			h.rt.registerLiveContainer("t1")
			h.rt.inspectByID = map[string]*runtime.Container{"container-t1": {ID: "container-t1", TaskID: "t1", Status: runtime.StatusRunning}}
			require.NoError(t, h.e.Recover(context.Background()))
			require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
			require.Equal(t, 1, h.rt.StartCalls(), "the step runs again")
			require.True(t, h.saw, "in the worktree the first one left")
			h.rt.mu.Lock()
			require.Contains(t, h.rt.removed, "container-t1")
			h.rt.mu.Unlock()
			if stays != "" {
				require.FileExists(t, keep)
			}
		})
	}
}

func TestContinue1384_WhoGoesOn(t *testing.T) {
	require.False(t, goesOn(executionState{PausedReason: PauseReasonRetryFromStep}))
	for _, reason := range []string{"", PauseReasonShutdown, PauseReasonOperator} {
		require.True(t, goesOn(executionState{PausedReason: reason}), reason)
	}
}

// A run whose container is gone goes on from its checkpoint, in its own
// worktree (design 06 §9.9.3).
func TestContinue1384_NoContainerGoesOnFromTheCheckpoint(t *testing.T) {
	h := newContinueHarness(t, persistence.ExecutionStatusRunning, executionState{})
	require.NoError(t, h.e.Recover(context.Background()))
	require.Equal(t, persistence.ExecutionStatusCompleted, h.finish(t))
	require.Equal(t, 1, h.rt.StartCalls(), "only the interrupted step runs")
	require.True(t, h.saw)
}
