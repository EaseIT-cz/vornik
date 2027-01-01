package executor_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/scheduler"
)

// GitHub #1409, found in production on 2026-12-25: a person chose "abort" on a
// failed job's question, and the job ran again. Real: the scheduler, the
// executor's loop, SQLite and the answer route. Made up: the container.
type abortWorld struct {
	t        *testing.T
	ctx      context.Context
	tasks    persistence.TaskRepository
	msgs     persistence.TaskMessageRepository
	srv      *api.Server
	question string // the lead's checkpoint
	failWork bool
	db       *sqlite.DB
	leaves   func(outputDir string) error // the worker's result file, when it is not the plain one

	mu   sync.Mutex
	runs map[string]int // containers started, by role
}

const recoveryQuestion = `{"kind":"decision","question":"The upload failed. What now?","options":[{"id":"again","label":"Try again"},{"id":"abort","label":"Abort with explanation"}]}`

func (w *abortWorld) StartContainer(_ context.Context, c *runtime.ContainerConfig) (string, error) {
	w.mu.Lock()
	w.runs[c.Role]++
	w.mu.Unlock()
	result := `{"status":"COMPLETED","message":"done"}`
	switch {
	case c.Role == "lead":
		result = `{"outcome":"checkpoint","message":"The upload failed.","checkpoint":` + w.question + `}`
	case w.failWork:
		result = `{"status":"FAILED","message":"upload failed","error":"upload failed"}`
	}
	if err := os.MkdirAll(c.OutputDir, 0o755); err != nil {
		return "", err
	}
	if w.leaves != nil && c.Role == "worker" {
		return "crashed", w.leaves(c.OutputDir)
	}
	return "c", os.WriteFile(filepath.Join(c.OutputDir, "result.json"), []byte(result), 0o644)
}
func (w *abortWorld) WaitForExit(_ context.Context, id string, _ time.Duration) (int, error) {
	if id == "crashed" {
		return 1, nil
	}
	return 0, nil
}
func (w *abortWorld) StopContainer(context.Context, string, bool) error { return nil }
func (w *abortWorld) InspectContainer(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (w *abortWorld) GetContainerByTask(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (w *abortWorld) RemoveContainer(context.Context, string, bool) error { return nil }
func (w *abortWorld) Logs(context.Context, string, int) (string, error)   { return "", nil }

// newAbortWorld is a daemon with the task t1 of the workflow, which is the
// child of a waiting parent when parent is set.
func newAbortWorld(t *testing.T, workflow, question string, parent *persistence.Task, set ...func(*abortWorld)) *abortWorld {
	t.Helper()
	db := sqlitetest.File(t, "abort.db")
	w := &abortWorld{t: t, ctx: context.Background(), tasks: sqlite.NewTaskRepository(db.DB), msgs: sqlite.NewTaskMessageRepository(db.DB),
		question: question, failWork: true, runs: map[string]int{}}
	w.db = db
	for _, f := range set {
		f(w)
	}
	root := t.TempDir()
	step := "    type: agent\n    role: worker\n    prompt: \"upload\"\n    on_success: done\n"
	plan := "    type: plan\n    role: lead\n    prompt: \"decide\"\n    on_success: done\n    on_fail: failed\n"
	ends := "terminals:\n  done:\n    status: COMPLETED\n  failed:\n    status: FAILED\n---\n"
	for name, body := range map[string]string{
		"projects/p1.yaml": "projectId: p1\ndisplayName: P1\nswarmId: s1\ndefaultWorkflowId: recovers\n",
		"swarms/s1.md": "---\nswarmId: s1\nleadRole: lead\nroles:\n  - name: lead\n    runtime:\n      image: localhost/lead:test\n" +
			"  - name: worker\n    runtime:\n      image: localhost/worker:test\n---\n",
		"workflows/recovers.md": "---\nworkflowId: recovers\nentrypoint: work\nsteps:\n  work:\n" + step + "    on_fail: recover\n  recover:\n" + plan + ends,
		"workflows/plans.md":    "---\nworkflowId: plans\nentrypoint: plan\nsteps:\n  plan:\n" + plan + ends,
	} {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))

	execs := sqlite.NewExecutionRepository(db.DB)
	store, err := artifacts.New(artifacts.WithBasePath(t.TempDir()))
	require.NoError(t, err)
	cfg := executor.DefaultConfig()
	cfg.DefaultTimeout, cfg.RetryDelay = 30*time.Second, 0
	e := executor.NewWithOptions(w, execs, sqlite.NewArtifactRepository(db.DB), w.tasks, cfg,
		executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(reg), executor.WithArtifactStore(store),
		executor.WithStepOutcomeRepository(sqlite.NewExecutionStepOutcomeRepository(db.DB)),
		executor.WithConversationalLifecycle(w.msgs, sqlite.NewTaskScratchpadRepository(db.DB), w.tasks))
	w.srv = api.NewServer(api.WithLogger(zerolog.Nop()), api.WithTaskRepository(w.tasks), api.WithExecutionRepository(execs),
		api.WithProjectRegistry(reg), api.WithTaskMessageRepository(w.msgs), api.WithExecutor(e))
	scfg := scheduler.DefaultConfig()
	scfg.PollInterval = 20 * time.Millisecond
	sched := scheduler.NewWithOptions(w.tasks, scfg, scheduler.WithRuntimeManager(w), scheduler.WithExecutionRepository(execs),
		scheduler.WithExecutor(e), scheduler.WithArtifactStore(store), scheduler.WithLogger(zerolog.Nop()))

	now := time.Now().UTC()
	task := &persistence.Task{ID: "t1", ProjectID: "p1", WorkflowID: &workflow, Status: persistence.TaskStatusQueued, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"context":{"prompt":"upload it"}}`), CreationSource: persistence.TaskCreationSourceUser, CreatedAt: now, UpdatedAt: now}
	if parent != nil {
		parent.ProjectID, parent.Payload, parent.CreatedAt, parent.UpdatedAt = "p1", []byte(`{}`), now, now
		parent.CreationSource = persistence.TaskCreationSourceUser
		require.NoError(t, w.tasks.Create(w.ctx, parent))
		task.ParentTaskID = &parent.ID
	}
	require.NoError(t, w.tasks.Create(w.ctx, task))
	require.NoError(t, sched.Start())
	t.Cleanup(func() {
		_ = sched.Stop()
		for end := time.Now().Add(10 * time.Second); e.IsExecuting("t1") && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		_ = e.Stop(context.Background())
	})
	return w
}

// waits returns the task once it has one of the statuses.
func (w *abortWorld) waits(id string, want ...persistence.TaskStatus) (task *persistence.Task) {
	w.t.Helper()
	require.Eventually(w.t, func() bool {
		var err error
		task, err = w.tasks.Get(w.ctx, id)
		require.NoError(w.t, err)
		for _, s := range want {
			if task.Status == s {
				return true
			}
		}
		return false
	}, 60*time.Second, 10*time.Millisecond, "task %s", id)
	return task
}

// answer posts an answer to the open question on the real route.
func (w *abortWorld) answer(choice, content string) map[string]any {
	w.t.Helper()
	cp, err := w.msgs.GetOpenCheckpoint(w.ctx, "t1")
	require.NoError(w.t, err)
	body, _ := json.Marshal(map[string]string{"choice": choice, "content": content})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/tasks/t1/messages/"+cp.ID+"/answer", strings.NewReader(string(body)))
	req.SetPathValue("projectId", "p1")
	req.SetPathValue("taskId", "t1")
	rec := httptest.NewRecorder()
	w.srv.AnswerCheckpoint(rec, req.WithContext(api.ContextWithAuthEnabled(w.ctx, false)))
	require.Equal(w.t, http.StatusOK, rec.Code, rec.Body.String())
	var out map[string]any
	require.NoError(w.t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func (w *abortWorld) ran(role string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.runs[role]
}

func TestAbort1409_EndsTheTaskAndItsWaitingParent(t *testing.T) {
	for name, tc := range map[string]struct{ choice, content, reason string }{
		"the button":            {"abort", "", "Stopped by a person"},
		"the button and a text": {"abort", "Wrong month, I will do it by hand.", "Stopped by a person: Wrong month, I will do it by hand."},
		"in words":              {"", "Abort: wrong month", "Stopped by a person: wrong month"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newAbortWorld(t, "recovers", recoveryQuestion, &persistence.Task{ID: "parent", Status: persistence.TaskStatusWaitingForChildren, Attempt: 1, MaxAttempts: 3})
			w.waits("t1", persistence.TaskStatusAwaitingInput)
			out := w.answer(tc.choice, tc.content)
			require.Equal(t, true, out["cancelled"], "%v", out)

			task := w.waits("t1", persistence.TaskStatusCancelled)
			require.NotNil(t, task.LastError)
			require.Equal(t, tc.reason, *task.LastError)
			parent := w.waits("parent", persistence.TaskStatusCancelled)
			require.Contains(t, *parent.LastError, "t1")

			time.Sleep(200 * time.Millisecond) // ten polls of the scheduler
			require.Equal(t, persistence.TaskStatusCancelled, w.waits("t1", persistence.TaskStatusCancelled).Status)
			require.Equal(t, 1, w.ran("worker"), "the failed step ran again")
			require.Equal(t, 1, w.ran("lead"), "the lead was asked again")
		})
	}
}

// The other options, and an option "abort" of an ordinary question, go on.
func TestAbort1409_OtherAnswersStillResume(t *testing.T) {
	for name, tc := range map[string]struct{ workflow, question, choice, content string }{
		"another option":       {"recovers", recoveryQuestion, "again", "do not abort"},
		"words about it":       {"recovers", recoveryQuestion, "", "Please do not abort, try again"},
		"an ordinary question": {"plans", `{"kind":"decision","question":"The running deploy?","options":[{"id":"abort","label":"Abort the old deploy, start the new one"},{"id":"wait","label":"Wait"}]}`, "abort", ""},
		"a lead that claims the action": {"plans", `{"kind":"decision","question":"The deploy?","options":[{"id":"stop","label":"Stop the old one","action":{"type":"abort"}},{"id":"wait","label":"Wait"}]}`,
			"stop", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newAbortWorld(t, tc.workflow, tc.question, nil)
			w.waits("t1", persistence.TaskStatusAwaitingInput)
			before := w.ran("lead")
			out := w.answer(tc.choice, tc.content)
			require.Equal(t, true, out["requeued"], "%v", out)
			require.Eventually(t, func() bool { return w.ran("lead") > before }, 60*time.Second, 10*time.Millisecond, "the task did not go on")
		})
	}
}
