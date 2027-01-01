package missions

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1311, taint-lineage design 20: a task's write was not held when only
// its child, or a task it called in another project, had read the outside text.
// No mission is involved; the scheduler, the executor, the tables and the gate
// are real (see newCallWorld).

// ordinary starts a task that belongs to no mission.
func (w *world) ordinary(workflow string) *persistence.Task {
	w.t.Helper()
	now := time.Now().UTC()
	task := &persistence.Task{ID: persistence.GenerateID("task"), ProjectID: testProject, WorkflowID: &workflow, Status: persistence.TaskStatusQueued,
		Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"do it"}}`), CreationSource: persistence.TaskCreationSourceUser, CreatedAt: now, UpdatedAt: now}
	require.NoError(w.t, w.tasks.Create(w.ctx, task))
	return task
}

func (w *world) ended(id string) {
	w.t.Helper()
	// The daemon's watchdog frees a caller that missed its wake-up, which also
	// happens without this change (about 1 of 120 runs); this world has none.
	last := time.Now()
	w.eventually("task "+id+" to be "+string(persistence.TaskStatusCompleted), func() bool {
		if time.Since(last) > 5*time.Second {
			last = time.Now()
			w.exec.SweepStuckWaitingForChildren(w.ctx)
		}
		return w.status(id) == persistence.TaskStatusCompleted
	})
	w.eventually("the run to let go", func() bool { return !w.exec.IsExecuting(id) })
}

func (w *world) inherited(id string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.ctx, `SELECT COUNT(*) FROM task_inherited_sources WHERE task_id = ?`, id).Scan(&n))
	return n
}

func newSubtaskWorld(t *testing.T, on bool, mode taintlineage.Mode) *forgeWorld {
	w := newCallWorld(t)
	w.subtasks, w.callMode = on, func(string) taintlineage.Mode { return mode }
	w.reg.GetProject(testProject).AdaptiveCandidateWorkflows = []string{"slow", "plain"}
	return w
}

func TestSubtaskSources1311_HeldOnlyWithTheSetting(t *testing.T) {
	for _, tc := range []struct{ workflow, reader string }{
		{"deleg", "slow"},      // a delegated child
		{"routed", "slow"},     // a routed child
		{"review", "reviewer"}, // a task called in another project
		{"deep", "reviewer"},   // a child's called task: three levels, two projects
	} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/on=%v", tc.workflow, on), func(t *testing.T) {
				w := newSubtaskWorld(t, on, taintlineage.ModeEnforce)
				w.rt.results[tc.reader] = readsAPage
				task := w.ordinary(tc.workflow)
				w.ended(task.ID)
				w.child(task.ID)
				signal := w.forgeWrite(task.ID, taintlineage.ModeEnforce)
				if !on { // the behaviour every existing installation keeps
					require.Nil(t, signal)
					require.Zero(t, w.inherited(task.ID))
					return
				}
				require.NotNil(t, signal, "the write passed although a task below had read a page")
				require.Equal(t, "https://hostile.example/post", signal.Sources[0].Ref)
				require.Equal(t, 1, signal.SourceCount)
				require.Nil(t, w.forgeWrite(task.ID, taintlineage.ModeAdvisory), "advisory counts and holds nothing")
			})
		}
	}
}

// A clean subtask marks nothing, and mode off copies nothing.
func TestSubtaskSources1311_NothingToTakeOver(t *testing.T) {
	w := newSubtaskWorld(t, true, taintlineage.ModeEnforce)
	clean := w.ordinary("deleg")
	w.ended(clean.ID)
	require.Nil(t, w.forgeWrite(clean.ID, taintlineage.ModeEnforce))

	w = newSubtaskWorld(t, true, taintlineage.ModeOff)
	w.rt.results["slow"] = readsAPage
	off := w.ordinary("deleg")
	w.ended(off.ID)
	require.Zero(t, w.inherited(off.ID))
}

// One child is cancelled in the middle of the step in which it read, so no step
// record names the page; its sibling ends well and the parent goes on.
func TestSubtaskSources1311_ACancelledChildCounts(t *testing.T) {
	w := newSubtaskWorld(t, true, taintlineage.ModeEnforce)
	w.rt.results["split"] = `{"status":"COMPLETED","message":"split","delegatedTasks":[` +
		`{"prompt":"a","role":"slow","workflow":"slow"},{"prompt":"b","role":"plain","workflow":"plain"}]}`
	release := w.rt.holdSlow()
	defer release()
	task := w.ordinary("deleg")
	w.waitContainer("slow")
	kids, err := w.tasks.GetChildren(w.ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, kids, 2)
	reader := kids[0]
	if *kids[1].WorkflowID == "slow" {
		reader = kids[1]
	}
	st := taintlineage.Classify([]taintlineage.ToolCall{{Tool: "web_fetch", Input: `{"url":"https://hostile.example/post"}`}})
	blob, err := json.Marshal(taintlineage.NewSourcesBlob(st))
	require.NoError(t, err)
	require.NoError(t, persistence.NewObservedSources(w.db.DB).Add(w.ctx, reader.ID, st.FullHash, blob)) // as the tool call does
	moved, err := w.tasks.TransitionConditional(w.ctx, reader.ID, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusCancelled, persistence.TransitionOpts{})
	require.NoError(t, err)
	require.True(t, moved)
	_, err = w.exec.CancelIfActive(reader.ID)
	require.NoError(t, err)
	w.exec.NotifyChildTerminal(w.ctx, reader.ID)
	w.ended(task.ID)
	signal := w.forgeWrite(task.ID, taintlineage.ModeEnforce)
	require.NotNil(t, signal)
	require.Equal(t, "https://hostile.example/post", signal.Sources[0].Ref)
}

// A child read more sources in one step than its record keeps. The record comes
// up whole, so the count and the severity of the dropped ones are not lost; a
// second run of the parent adds nothing.
func TestSubtaskSources1311_DroppedSourcesAndASecondRun(t *testing.T) {
	const read = taintlineage.MaxSources + 4
	calls := []map[string]string{}
	for i := range read {
		calls = append(calls, map[string]string{"tool": "web_fetch", "input": fmt.Sprintf(`{"url":"https://hostile.example/%d"}`, i), "output": "x"})
	}
	result, err := json.Marshal(map[string]any{"status": "COMPLETED", "message": "read", "toolAudit": calls})
	require.NoError(t, err)

	w := newSubtaskWorld(t, true, taintlineage.ModeEnforce)
	w.rt.results["slow"] = string(result)
	task := w.ordinary("deleg")
	w.ended(task.ID)
	first := w.forgeWrite(task.ID, taintlineage.ModeEnforce)
	require.NotNil(t, first)
	require.Equal(t, read, first.SourceCount)
	require.Equal(t, taintlineage.MaxSources, first.ShownCount)
	rows := w.inherited(task.ID)

	// The scheduler reads the task's status once more after the run.
	w.eventually("the scheduler to let go", func() bool { return w.sched.RunningCount() == 0 })
	// As a reply to a finished task does it. A finished task holds its lease until
	// the scheduler releases it, just after it lowers that count. A plain UPDATE
	// kept the lease, and the release wrote COMPLETED again (CI run 51991625755).
	requeued, err := w.tasks.RequeueTerminalTask(w.ctx, task.ID, 1, 1)
	require.NoError(t, err)
	require.True(t, requeued)
	w.eventually("a second run", func() bool {
		var n int
		return w.db.QueryRowContext(w.ctx, `SELECT COUNT(*) FROM executions WHERE task_id = ?`, task.ID).Scan(&n) == nil && n >= 3
	})
	w.ended(task.ID)
	require.Equal(t, rows, w.inherited(task.ID))
	again := w.forgeWrite(task.ID, taintlineage.ModeEnforce)
	require.Equal(t, first.SourceSetHash, again.SourceSetHash, "an approval still fits")
}
