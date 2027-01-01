package api

// GitHub #1743 (security audit #1697): a companion key limited to named
// workflows listed, read and cancelled the tasks of every other workflow of its
// project. Only the artifact tools applied the list.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/postmortem"
)

type rig1743 struct {
	srv   *Server
	keys  *memAPIKeyRepo
	tasks *sqlite.TaskRepository
	start time.Time
}

func newRig1743(t *testing.T) *rig1743 {
	t.Helper()
	db := sqlitetest.Memory(t)
	r := &rig1743{keys: &memAPIKeyRepo{}, tasks: sqlite.NewTaskRepository(db.DB), start: time.Now().UTC().Add(-time.Hour)}
	r.srv = &Server{logger: zerolog.Nop(), apiKeyRepo: r.keys, taskRepo: r.tasks,
		executionRepo: sqlite.NewExecutionRepository(db.DB), projectRegistry: seedRegistry(t)}
	r.srv.explainRenderer = postmortem.NewRenderer(r.tasks, nil, nil, nil, nil)
	return r
}

// task stores a companion task of workflow wf, age minutes after the start.
func (r *rig1743) task(t *testing.T, id, wf string, status persistence.TaskStatus, age int, owner string) {
	t.Helper()
	at := r.start.Add(time.Duration(age) * time.Minute)
	require.NoError(t, r.tasks.Create(context.Background(), &persistence.Task{ID: id, ProjectID: "alpha", WorkflowID: &wf,
		Status: status, Payload: []byte(`{"taskType":"nightly"}`), MaxAttempts: 3, CreatedAt: at, UpdatedAt: at,
		CreationSource: persistence.TaskCreationSourceCompanion, CreatedByAPIKeyID: &owner}))
}

func (r *rig1743) statusOf(t *testing.T, id string) persistence.TaskStatus {
	t.Helper()
	got, err := r.tasks.Get(context.Background(), id)
	require.NoError(t, err)
	return got.Status
}

func TestCompanionKeyWorkflowList_BoundsEveryTaskVerb_1743(t *testing.T) {
	for _, tool := range []string{"status", "result", "cancel", "task_logs", "task_explain"} {
		t.Run(tool, func(t *testing.T) {
			r := newRig1743(t)
			r.task(t, "own", "wf-alpha", persistence.TaskStatusQueued, 1, "someone")
			r.task(t, "foreign", "wf-beta", persistence.TaskStatusQueued, 2, "someone")
			limited, _ := seedCompanionKey(t, r.keys, "alpha", []string{"wf-alpha"})
			row := r.keys.rows[0]

			text, isErr := callTool(t, r.srv, limited, tool, map[string]any{"task_id": "foreign"})
			unknown, unknownErr := callTool(t, r.srv, limited, tool, map[string]any{"task_id": "no-such"})
			require.True(t, isErr, "SECURITY: a key limited to wf-alpha used %s on a task of wf-beta: %s", tool, text)
			require.True(t, unknownErr)
			require.Equal(t, strings.ReplaceAll(unknown, "no-such", "foreign"), text, "the same answer as for no task")
			require.Equal(t, persistence.TaskStatusQueued, r.statusOf(t, "foreign"))

			text, isErr = callTool(t, r.srv, limited, tool, map[string]any{"task_id": "own"})
			require.False(t, isErr, "its own workflow works: %s", text)

			row.AllowedWorkflows = nil // a key without a list is not affected
			text, isErr = callTool(t, r.srv, limited, tool, map[string]any{"task_id": "foreign"})
			require.False(t, isErr, "a key without a list: %s", text)
		})
	}
}

func TestCompanionKeyWorkflowList_BoundsList_1743(t *testing.T) {
	r := newRig1743(t)
	limited, _ := seedCompanionKey(t, r.keys, "alpha", []string{"wf-alpha", "wf-gamma"})
	row := r.keys.rows[0]
	r.task(t, "own-old", "wf-alpha", persistence.TaskStatusCompleted, 1, row.ID)
	r.task(t, "own-new", "wf-gamma", persistence.TaskStatusCompleted, 2, row.ID)
	for i := range companionListTaskTypeMax + 5 { // newer than both, and more than a page of either kind
		r.task(t, fmt.Sprintf("foreign-%03d", i), "wf-beta", persistence.TaskStatusCompleted, 10+i, row.ID)
	}
	for name, args := range map[string]map[string]any{
		"plain": {}, "all projects": {"project": "*"}, "by task type": {"task_type": "nightly"},
	} {
		t.Run(name, func(t *testing.T) {
			text, isErr := callTool(t, r.srv, limited, "list", args)
			require.False(t, isErr, text)
			require.NotContains(t, text, "foreign-", "SECURITY: tasks of wf-beta")
			require.Contains(t, text, "own-old", "newer foreign tasks do not use up the page")
			require.Contains(t, text, "own-new")
			require.Less(t, strings.Index(text, "own-new"), strings.Index(text, "own-old"), "newest first across workflows")
		})
	}
	text, isErr := callTool(t, r.srv, limited, "list", map[string]any{"limit": 1})
	require.False(t, isErr, text)
	require.Contains(t, text, "own-new")
	require.NotContains(t, text, "own-old", "the limit holds across workflows")

	row.AllowedWorkflows = nil
	text, isErr = callTool(t, r.srv, limited, "list", map[string]any{"limit": 100})
	require.False(t, isErr, text)
	require.Contains(t, text, "foreign-", "a key without a list sees its project's tasks")
}

func TestCompanionKeyWorkflowList_BoundsTheLiveView_1743(t *testing.T) {
	h := newLiveAgentHarness(t)
	h.addExec("exec-a", "alpha", persistence.ExecutionStatusRunning) // workflow "wf"
	limited, _ := seedCompanionKey(t, h.keyRepo, "alpha", []string{"wf-other"})
	row := h.keyRepo.rows[0]
	code, body := h.plainGet(t, "exec-a", limited, "")
	unknownCode, unknownBody := h.plainGet(t, "exec-zz", limited, "")
	require.Equal(t, http.StatusNotFound, code, "SECURITY: %s", body)
	require.Equal(t, unknownCode, code)
	require.Equal(t, unknownBody, body)

	row.AllowedWorkflows = []string{"wf"}
	conn, _, err := h.dial(t, "exec-a", limited)
	require.NoError(t, err)
	_ = conn.Close(websocket.StatusNormalClosure, "")

	// A stream that is open when the list is narrowed ends at the next check.
	exec := h.execs["exec-a"]
	caller := liveCaller{key: row, rawKey: limited, view: liveViewCompanion}
	require.True(t, h.srv.liveCallerStillAuthorised(context.Background(), caller, exec, nil))
	row.AllowedWorkflows = []string{"wf-other"}
	require.False(t, h.srv.liveCallerStillAuthorised(context.Background(), caller, exec, nil))
}
