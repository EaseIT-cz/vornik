package executor

// GitHub #1248: handleLeadHandoffFinalization sent the "needs your input"
// notice and the live `paused / awaiting_input` event after every hand-off of
// a planning lead, also when the task waits for an outside event or proposes
// to close. The chat notice for an outside wait said the job had finished.
// Found at: review. A user observes it in the chat and in the A2A stream, so
// this drives the real Execute loop (mock runtime) over a real SQLite
// database, one run per outcome. Design:
// steering-notifications-design.md, "Change (2026-12-23)".

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

type steeringRecorder struct {
	mu     sync.Mutex
	states []string
}

func (s *steeringRecorder) NotifySteeringRequired(_ context.Context, _ *persistence.Task, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, state)
}

func TestHandoffNotice_1248_SaysWhatTheTaskWaitsFor(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		want         persistence.TaskStatus
		questions    []string // steering notices
		pausedEvents int
		chatNotice   string // "" = the chat hears nothing
	}{
		{"checkpoint", `{"outcome":"checkpoint","checkpoint":{"kind":"decision","question":"Which one?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}}`,
			persistence.TaskStatusAwaitingInput, []string{"AWAITING_INPUT"}, 1, ""}, // #1250: a question is not a completion
		{"external_wait", `{"outcome":"external_wait","external_wait":{"expected_by":"2099-01-01T00:00:00Z","reason":"vendor reply"}}`,
			persistence.TaskStatusAwaitingExternal, nil, 0, ""},
		{"closure_request", `{"outcome":"closure_request","closure_request":{"summary":"Installed and verified."}}`,
			persistence.TaskStatusCompleted, nil, 0, "Task completed; the lead recommends closing it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := sqlitetest.File(t, "handoff1248.db")
			tasks := sqlite.NewTaskRepository(db.DB)
			rt := NewMockRuntime()
			rt.outputJSON = tc.result
			steer, live := &steeringRecorder{}, &stubLivePub{}
			chat, observer := &recordingNotifier{}, &recordingNotifier{}
			e := NewWithOptions(rt, sqlite.NewExecutionRepository(db.DB), &stubArtifactRepo{}, tasks, nil,
				WithConversationalLifecycle(sqlite.NewTaskMessageRepository(db.DB), nil, tasks),
				WithSteeringNotifier(steer), WithCompletionNotifier(chat))
			e.config.RetryDelay = 0
			e.livePub = live
			e.AddCompletionObserver(observer)
			e.SetWorkflowResolver(&MockWorkflowResolver{
				projects: map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s1", DefaultWorkflowID: "wf1"}},
				swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{
					{Name: "lead", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}}}}},
				workflows: map[string]*registry.Workflow{"wf1": {
					ID: "wf1", Entrypoint: "plan",
					Steps:     map[string]registry.WorkflowStep{"plan": {Type: "plan", Role: "lead", OnSuccess: "done"}},
					Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}},
				}},
			})
			t.Cleanup(func() { _ = e.Stop(ctx) })
			now := time.Now().UTC()
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusLeased,
				Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"go"}}`), CreatedAt: now, UpdatedAt: now}))

			require.NoError(t, e.Execute("t1"))
			require.Eventually(t, func() bool { return !e.IsExecuting("t1") }, 10*time.Second, 5*time.Millisecond)

			got, err := tasks.Get(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Status)
			steer.mu.Lock()
			require.Equal(t, tc.questions, steer.states, "a question notice goes out once, and only for a question")
			steer.mu.Unlock()
			require.Len(t, live.byKind(livepubsub.KindPaused), tc.pausedEvents, "the A2A stream maps `paused` to input-required")
			if tc.chatNotice == "" {
				require.Empty(t, chat.calls, "the chat notifiers read this call as a finished job")
			} else {
				require.Len(t, chat.calls, 1)
				require.Equal(t, tc.chatNotice, chat.calls[0].message)
			}
			require.Len(t, observer.calls, 1, "a waiter on the task re-reads it after every hand-off")
		})
	}
}
