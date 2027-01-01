package missions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/replay"
	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1308 and #1312, design 10.20: a mission's task has part of its work
// done in another project, as a companion review of its diff. The scheduler,
// the executor, git and the tasks' tables are real. The table of calls is not:
// it exists on PostgreSQL only, and callLedger stands for it.

type callLedger struct {
	persistence.CrossProjectCallRepository
	mu   sync.Mutex
	rows map[string]*persistence.CrossProjectCall
	// before and after a method, by name; the test of #1338 orders two goroutines.
	at func(point, callee string)
}

func (l *callLedger) reach(point, callee string) {
	if l.at != nil {
		l.at(point, callee)
	}
}

func (l *callLedger) Create(_ context.Context, c *persistence.CrossProjectCall) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c.ID == "" {
		c.ID = persistence.GenerateID("ccp")
	}
	if c.Status == "" {
		c.Status = persistence.CPCStatusPending
	}
	row := *c
	l.rows[c.ID] = &row
	return nil
}

func (l *callLedger) Get(_ context.Context, id string) (*persistence.CrossProjectCall, error) {
	l.mu.Lock()
	row := l.rows[id]
	if row == nil {
		l.mu.Unlock()
		return nil, persistence.ErrNotFound
	}
	c := *row
	l.mu.Unlock()
	l.reach("read", "")
	return &c, nil
}

func (l *callLedger) GetByCalleeTaskID(_ context.Context, id string) (*persistence.CrossProjectCall, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, row := range l.rows {
		if row.CalleeTaskID != nil && *row.CalleeTaskID == id {
			c := *row
			return &c, nil
		}
	}
	return nil, persistence.ErrNotFound
}

func (l *callLedger) set(id string, change func(*persistence.CrossProjectCall)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	row := l.rows[id]
	if row == nil {
		return persistence.ErrNotFound
	}
	change(row)
	return nil
}

func (l *callLedger) SetCalleeTaskID(_ context.Context, id, task string) error {
	defer l.reach("dispatched", task)
	return l.set(id, func(c *persistence.CrossProjectCall) { c.CalleeTaskID = &task })
}
func (l *callLedger) MarkRunning(_ context.Context, id string) error {
	return l.set(id, func(c *persistence.CrossProjectCall) { c.Status = persistence.CPCStatusRunning })
}
func (l *callLedger) MarkCompleted(_ context.Context, id string, result []byte) error {
	l.reach("closing", "")
	return l.set(id, func(c *persistence.CrossProjectCall) {
		c.Status, c.ResultEnvelope = persistence.CPCStatusCompleted, result
	})
}
func (l *callLedger) MarkFailed(_ context.Context, id, why string) error {
	return l.set(id, func(c *persistence.CrossProjectCall) { c.Status, c.ErrorMessage = persistence.CPCStatusFailed, &why })
}
func (l *callLedger) MarkRejected(_ context.Context, id, why string) error {
	return l.set(id, func(c *persistence.CrossProjectCall) { c.Status, c.ErrorMessage = persistence.CPCStatusRejected, &why })
}

// newCallWorld is a world where missions of p1 may call p2 and p2 agrees. Its
// coder writes the change and the diff.
func newCallWorld(t *testing.T) *forgeWorld {
	t.Setenv("VORNIK_INTER_PROJECT_ENABLED", "1")
	w := newForgeWorld(t)
	w.reg.GetProject(testProject).Missions.CallProjects = []string{"p2"}
	w.reg.GetProject("p2").AcceptCallsFrom = []string{testProject}
	w.rt.work["coder"] = func(tree string) {
		write(t, tree, "tap.txt", filepath.Base(tree))
		write(t, tree, "artifacts/out/change.diff", "-drips\n+tight")
	}
	w.rt.results["reviewer"] = `{"status":"COMPLETED","message":"GREEN: the tap is tight"}`
	return w
}

// inputs collects what the daemon wrote for each container to read.
func (w *forgeWorld) inputs() func() []string {
	var mu sync.Mutex
	var all []string
	w.rt.mu.Lock()
	defer w.rt.mu.Unlock()
	w.rt.input = func(text string) {
		mu.Lock()
		defer mu.Unlock()
		all = append(all, text)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), all...)
	}
}

// callLedger says "no such call" as the real repository does.
func TestCallLedger_MissContract(t *testing.T) {
	l := &callLedger{}
	repotest.AssertMissRepo(t, "CrossProjectCallRepository.Get", l.Get)
	repotest.AssertMissRepo(t, "CrossProjectCallRepository.GetByCalleeTaskID", l.GetByCalleeTaskID)
}

func TestMissionCall_AReviewInAnotherProject_1308(t *testing.T) {
	w := newCallWorld(t)
	read := w.inputs()
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	called := w.child(own.ID)
	require.Equal(t, "p2", called.ProjectID)
	require.Equal(t, m.ID, *called.MissionID, "its use and its stop belong to the mission")
	w.waitStatus(own.ID, persistence.TaskStatusCompleted)
	require.Equal(t, persistence.TaskStatusCompleted, w.status(called.ID))

	texts := read()
	require.Len(t, texts, 3, "coder, reviewer, and the step that uses the answer")
	require.Contains(t, texts[1], "Review the change.")
	require.Contains(t, texts[1], "change.diff")
	require.Contains(t, texts[2], "GREEN: the tap is tight")
}

// The project lists nobody: refused as before, and p2 gets no task.
func TestMissionCall_WithoutTheListItIsRefused_1308(t *testing.T) {
	w := newCallWorld(t)
	w.reg.GetProject(testProject).Missions.CallProjects = nil
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	w.waitStatus(own.ID, persistence.TaskStatusFailed)
	got, err := w.tasks.Get(w.ctx, own.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LastError)
	require.Contains(t, *got.LastError, "MISSION_REFUSED")
	require.Contains(t, *got.LastError, "missions.call_projects")
	w.only(m.ID)
}

func TestMissionCall_AStopReachesTheCalledTask_1308(t *testing.T) {
	w := newCallWorld(t)
	gate := make(chan struct{})
	w.rt.mu.Lock()
	w.rt.gates["reviewer"] = gate // newWorld's cleanup opens it
	w.rt.mu.Unlock()
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	called := w.child(own.ID)
	w.waitStatus(called.ID, persistence.TaskStatusRunning)
	changed, err := w.svc.Stop(w.ctx, m.ID)
	require.NoError(t, err)
	require.True(t, changed)
	w.eventually("both to be cancelled", func() bool {
		w.svc.Tick(w.ctx)
		return w.status(own.ID) == persistence.TaskStatusCancelled && w.status(called.ID) == persistence.TaskStatusCancelled
	})
}

// The work done before the call is lost while the caller waits: the attempt
// fails and says so, and the task's next attempt does the work and calls again.
// It must not go on in an empty worktree (GitHub #1314).
func TestMissionCall_ALostWorktreeIsNotIgnored_1314(t *testing.T) {
	w := newCallWorld(t)
	gate := make(chan struct{})
	w.rt.mu.Lock()
	w.rt.gates["reviewer"] = gate
	w.rt.mu.Unlock()
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	first := w.child(own.ID)
	w.waitStatus(first.ID, persistence.TaskStatusRunning)
	w.waitStatus(own.ID, persistence.TaskStatusWaitingForChildren)
	require.NoError(t, os.RemoveAll(filepath.Join(w.clone, ".worktrees", own.ID)))
	w.rt.mu.Lock()
	delete(w.rt.gates, "reviewer")
	w.rt.mu.Unlock()
	close(gate)
	w.waitStatus(own.ID, persistence.TaskStatusCompleted)
	require.Len(t, w.tasksOf(m.ID), 3, "the caller and one called task an attempt")
	got, err := w.tasks.Get(w.ctx, own.ID)
	require.NoError(t, err)
	require.Equal(t, 2, got.Attempt)
}

// What the called task read outside counts for the caller's own draft: held in
// enforce, open in advisory.
// A task that an operator runs again from a chosen step (a fork) carries that
// step in its payload. When it waits at a call, it goes on after the call; the
// chosen step made the call again, without end.
func TestMissionCall_AForkGoesOnAfterItsCall_1314(t *testing.T) {
	w := newCallWorld(t)
	gate := make(chan struct{})
	w.rt.mu.Lock()
	w.rt.gates["reviewer"] = gate
	w.rt.mu.Unlock()
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	first := w.child(own.ID)
	w.waitStatus(first.ID, persistence.TaskStatusRunning)
	w.waitStatus(own.ID, persistence.TaskStatusWaitingForChildren)
	waiting, err := sqlite.NewExecutionRepository(w.db.DB).GetByTaskID(w.ctx, own.ID)
	require.NoError(t, err)
	// The scheduler gives the lease back after the status is written. Update
	// writes the whole row: a copy read before that would bring the lease back,
	// and the woken task would stay queued (CI run 51743130294).
	var got *persistence.Task
	w.eventually("the waiting task to hold no lease", func() bool {
		got, err = w.tasks.Get(w.ctx, own.ID)
		return err == nil && got.LeaseID == nil
	})
	var payload map[string]any
	require.NoError(t, json.Unmarshal(got.Payload, &payload))
	payload[replay.ForkTargetPayloadKey] = replay.ForkTarget{SourceExecutionID: waiting.ID, StepID: *waiting.CurrentStepID}
	got.Payload, err = json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, w.tasks.Update(w.ctx, got))
	w.rt.mu.Lock()
	delete(w.rt.gates, "reviewer")
	w.rt.mu.Unlock()
	close(gate)
	w.waitStatus(own.ID, persistence.TaskStatusCompleted)
	require.Len(t, w.tasksOf(m.ID), 2, "the caller and the one task it called")
}

func TestMissionCall_WhatTheReviewerReadHoldsTheDraft_1308(t *testing.T) {
	for _, mode := range []taintlineage.Mode{taintlineage.ModeEnforce, taintlineage.ModeAdvisory} {
		t.Run(string(mode), func(t *testing.T) {
			w := newCallWorld(t)
			w.mode, w.callMode = mode, func(string) taintlineage.Mode { return mode }
			w.rt.results["reviewer"] = readsAPage
			m := w.start(StartParams{})
			w.model.then(call(toolCreateTask, map[string]any{"type": "fix", "prompt": "repair it", "workflow_id": "reviewed", "issue": 7}))
			w.scan()
			own := w.only(m.ID)
			if mode == taintlineage.ModeEnforce {
				require.Contains(t, w.parkedWith(own.ID), "text from outside")
				require.Empty(t, w.branches())
				signal := w.forgeWrite(own.ID, mode)
				require.NotNil(t, signal)
				require.Equal(t, "https://hostile.example/post", signal.Sources[0].Ref)
				return
			}
			w.waitStatus(own.ID, persistence.TaskStatusCompleted)
			require.Len(t, w.drafts(), 1)
		})
	}
}
