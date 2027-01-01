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
	"github.com/stretchr/testify/assert"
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
	"vornik.io/vornik/internal/ui"
)

// GitHub #1439, found at review on 2026-12-26: "vornikctl task resume" ran a
// paused task again from its first step, and the page's Resume granted an
// approval that nobody had given. Real: the REST and page handlers, the
// scheduler, the executor's loop, SQLite. Made up: the container.
type resumeWorld struct {
	t     *testing.T
	ctx   context.Context
	tasks persistence.TaskRepository
	execs persistence.ExecutionRepository
	msgs  persistence.TaskMessageRepository
	exec  *executor.Executor
	api   *api.Server
	page  *ui.Server

	mu     sync.Mutex
	runs   map[string]int           // containers started, by role
	saw    map[string][]string      // the project's *.txt files a role found
	hold   map[string]chan struct{} // a role whose container runs until the channel is closed or it is stopped
	stops  map[string]chan struct{}
	linger chan struct{} // when set, a stopped container's step ends only after it is closed
	leases *slowRelease
}

// slowRelease is the scheduler's tasks. When hold is set, giving back the lease
// of a run that stopped waits until it is closed.
type slowRelease struct {
	*sqlite.TaskRepository
	mu   sync.Mutex
	hold chan struct{}
	done chan error
	read chan chan struct{} // when set, the next read of a task hands over a channel and waits until it is closed
}

func (r *slowRelease) Get(ctx context.Context, id string) (*persistence.Task, error) {
	r.mu.Lock()
	read := r.read
	r.read = nil
	r.mu.Unlock()
	if read != nil {
		goOn := make(chan struct{})
		read <- goOn
		<-goOn
	}
	return r.TaskRepository.Get(ctx, id)
}

func (r *slowRelease) ReleaseLease(ctx context.Context, id, lease string, to persistence.TaskStatus, o persistence.ReleaseOptions) error {
	r.mu.Lock()
	hold := r.hold
	r.hold = nil
	r.mu.Unlock()
	if hold == nil {
		return r.TaskRepository.ReleaseLease(ctx, id, lease, to, o)
	}
	<-hold
	err := r.TaskRepository.ReleaseLease(ctx, id, lease, to, o)
	r.done <- err
	return err
}

func (w *resumeWorld) StartContainer(_ context.Context, c *runtime.ContainerConfig) (string, error) {
	w.mu.Lock()
	w.runs[c.Role]++
	w.stops[c.Role] = make(chan struct{})
	w.mu.Unlock()
	result := `{"status":"COMPLETED","message":"done"}`
	switch c.Role {
	case "splitter":
		result = `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"part","role":"kid","workflow":"kid"}]}`
	case "lead":
		result = `{"outcome":"checkpoint","message":"Which?","checkpoint":{"kind":"decision","question":"Which one?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}}`
	}
	if c.ProjectDir != "" { // every role leaves a file with its name
		w.mu.Lock()
		w.saw[c.Role], _ = filepath.Glob(filepath.Join(c.ProjectDir, "*.txt"))
		w.mu.Unlock()
		if err := os.WriteFile(filepath.Join(c.ProjectDir, c.Role+".txt"), []byte(c.Role), 0o644); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(c.OutputDir, 0o755); err != nil {
		return "", err
	}
	return c.Role, os.WriteFile(filepath.Join(c.OutputDir, "result.json"), []byte(result), 0o644)
}

func (w *resumeWorld) WaitForExit(ctx context.Context, role string, _ time.Duration) (int, error) {
	w.mu.Lock()
	hold, stop := w.hold[role], w.stops[role]
	w.mu.Unlock()
	if hold == nil {
		return 0, nil
	}
	select {
	case <-hold:
		return 0, nil
	case <-stop:
		return 143, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func (w *resumeWorld) StopContainer(_ context.Context, role string, _ bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if stop := w.stops[role]; stop != nil {
		close(stop)
		w.stops[role] = nil
	}
	return nil
}
func (w *resumeWorld) InspectContainer(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (w *resumeWorld) GetContainerByTask(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (w *resumeWorld) RemoveContainer(context.Context, string, bool) error {
	w.mu.Lock()
	linger := w.linger
	w.mu.Unlock()
	if linger != nil {
		<-linger
	}
	return nil
}
func (w *resumeWorld) Logs(context.Context, string, int) (string, error) { return "", nil }

// pageExecutor is internal/service's uiExecutorAdapter.
type pageExecutor struct{ *executor.Executor }

func (p pageExecutor) Pause(taskID string) error {
	_, err := p.Executor.Pause(taskID)
	return err
}

func (p pageExecutor) ResumeTask(taskID string) (persistence.TaskStatus, error) {
	st, err := p.Executor.ResumeTask(taskID)
	if err != nil {
		return "", err
	}
	return st.TaskStatus, nil
}

// newResumeWorld is a daemon with the task t1 of the workflow.
func newResumeWorld(t *testing.T, workflow string, hold ...string) *resumeWorld {
	return newResumeWorldIn(t, "", workflow, hold...)
}

// newResumeWorldIn also has project folders under workspace, when it is given.
func newResumeWorldIn(t *testing.T, workspace, workflow string, hold ...string) *resumeWorld {
	t.Helper()
	db := sqlitetest.File(t, "resume.db")
	w := &resumeWorld{t: t, ctx: context.Background(), tasks: sqlite.NewTaskRepository(db.DB), execs: sqlite.NewExecutionRepository(db.DB),
		msgs: sqlite.NewTaskMessageRepository(db.DB), runs: map[string]int{}, saw: map[string][]string{}, hold: map[string]chan struct{}{}, stops: map[string]chan struct{}{}}
	for _, role := range hold {
		w.hold[role] = make(chan struct{})
	}
	root := t.TempDir()
	step := func(name, kind, role, next string) string {
		s := "  " + name + ":\n    type: " + kind + "\n    on_success: " + next + "\n"
		if role != "" {
			s += "    role: " + role + "\n    prompt: \"go\"\n"
		}
		return s
	}
	flow := func(id string, steps ...string) string {
		return "---\nworkflowId: " + id + "\nentrypoint: one\nsteps:\n" + strings.Join(steps, "") + "terminals:\n  done:\n    status: COMPLETED\n---\n"
	}
	roles := ""
	for _, r := range []string{"lead", "first", "second", "last", "splitter", "kid"} {
		roles += "  - name: " + r + "\n    runtime:\n      image: localhost/" + r + ":test\n"
	}
	for name, body := range map[string]string{
		"projects/p1.yaml":      "projectId: p1\ndisplayName: P1\nswarmId: s1\ndefaultWorkflowId: works\n",
		"swarms/s1.md":          "---\nswarmId: s1\nleadRole: lead\nroles:\n" + roles + "---\n",
		"workflows/works.md":    flow("works", step("one", "agent", "first", "two"), step("two", "agent", "second", "three"), step("three", "agent", "last", "done")),
		"workflows/approves.md": flow("approves", step("one", "agent", "first", "ask"), step("ask", "approval", "", "three"), step("three", "agent", "last", "done")),
		"workflows/splits.md":   strings.Replace(flow("splits", step("one", "agent", "splitter", "done")), "entrypoint:", "resume_after_children: true\nentrypoint:", 1),
		"workflows/splits2.md":  strings.Replace(flow("splits2", step("one", "agent", "splitter", "two"), step("two", "agent", "last", "done")), "entrypoint:", "resume_after_children: true\nentrypoint:", 1),
		"workflows/kid.md":      flow("kid", step("one", "agent", "kid", "done")),
		"workflows/asks.md":     flow("asks", step("one", "plan", "lead", "done")),
	} {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	store, err := artifacts.New(artifacts.WithBasePath(t.TempDir()))
	require.NoError(t, err)
	cfg := executor.DefaultConfig()
	cfg.DefaultTimeout, cfg.RetryDelay, cfg.ProjectWorkspacePath = 60*time.Second, 0, workspace
	w.exec = executor.NewWithOptions(w, w.execs, sqlite.NewArtifactRepository(db.DB), w.tasks, cfg,
		executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(reg), executor.WithArtifactStore(store),
		executor.WithStepOutcomeRepository(sqlite.NewExecutionStepOutcomeRepository(db.DB)),
		executor.WithConversationalLifecycle(w.msgs, sqlite.NewTaskScratchpadRepository(db.DB), w.tasks))
	w.api = api.NewServer(api.WithLogger(zerolog.Nop()), api.WithTaskRepository(w.tasks), api.WithExecutionRepository(w.execs),
		api.WithProjectRegistry(reg), api.WithTaskMessageRepository(w.msgs), api.WithExecutor(w.exec))
	w.page = ui.NewServer(ui.WithTaskRepository(w.tasks), ui.WithExecutionRepository(w.execs),
		ui.WithTaskMessageRepository(w.msgs), ui.WithExecutor(pageExecutor{w.exec}))
	scfg := scheduler.DefaultConfig()
	scfg.PollInterval = 20 * time.Millisecond
	w.leases = &slowRelease{TaskRepository: sqlite.NewTaskRepository(db.DB), done: make(chan error, 1)}
	sched := scheduler.NewWithOptions(w.leases, scfg, scheduler.WithRuntimeManager(w), scheduler.WithExecutionRepository(w.execs),
		scheduler.WithExecutor(w.exec), scheduler.WithArtifactStore(store), scheduler.WithLogger(zerolog.Nop()))

	now := time.Now().UTC()
	require.NoError(t, w.tasks.Create(w.ctx, &persistence.Task{ID: "t1", ProjectID: "p1", WorkflowID: &workflow, Status: persistence.TaskStatusQueued,
		Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"do it"}}`), CreationSource: persistence.TaskCreationSourceUser, CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, sched.Start())
	t.Cleanup(func() {
		_ = sched.Stop()
		w.mu.Lock() // a failed test leaves these behind
		if w.linger != nil {
			close(w.linger)
			w.linger = nil
		}
		w.mu.Unlock()
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.exec.Stop(stop)
	})
	return w
}

func (w *resumeWorld) status() persistence.TaskStatus {
	w.t.Helper()
	task, err := w.tasks.Get(w.ctx, "t1")
	require.NoError(w.t, err)
	return task.Status
}

// waits returns once the task has the status and none of its runs is active,
// unless it runs.
func (w *resumeWorld) waits(want persistence.TaskStatus) {
	w.t.Helper()
	// A minute: with a busy disk a write of SQLite can take ten seconds and more
	// (2026-12-26, one failure in the full suite; 112 runs passed after it).
	if !assert.Eventually(w.t, func() bool {
		return w.status() == want && (want == persistence.TaskStatusRunning || !w.exec.IsExecuting("t1"))
	}, time.Minute, 5*time.Millisecond, "want %s", want) {
		w.t.Fatalf("the task is %s, its run is active: %v, steps run: first %d, second %d, last %d", w.status(), w.exec.IsExecuting("t1"), w.ran("first"), w.ran("second"), w.ran("last"))
	}
}

func (w *resumeWorld) ran(role string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.runs[role]
}

func (w *resumeWorld) started(role string, n int) {
	w.t.Helper()
	require.Eventually(w.t, func() bool { return w.ran(role) >= n }, 20*time.Second, 5*time.Millisecond, "%s did not start", role)
}

func (w *resumeWorld) release(role string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.hold[role])
	delete(w.hold, role)
}

func (w *resumeWorld) newest() *persistence.Execution {
	w.t.Helper()
	x, err := w.execs.GetByTaskID(w.ctx, "t1")
	require.NoError(w.t, err)
	return x
}

// rest posts to the real REST route.
func (w *resumeWorld) rest(path string) (int, map[string]any) {
	w.t.Helper()
	rec := httptest.NewRecorder()
	w.api.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1"+path, nil))
	var out map[string]any
	require.NoError(w.t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return rec.Code, out
}

// resumers are the two surfaces; vornikctl task resume posts to the first.
var resumers = map[string]func(*resumeWorld){
	"rest": func(w *resumeWorld) {
		w.t.Helper()
		code, out := w.rest("/projects/p1/tasks/t1/resume")
		require.Equal(w.t, http.StatusOK, code, "%v", out)
		require.Equal(w.t, "t1", out["taskId"])
		require.Contains(w.t, out, "status")
	},
	"page": func(w *resumeWorld) {
		w.t.Helper()
		require.Equal(w.t, "/ui/tasks/t1?notice=resumed", w.pressResume())
	},
}

func (w *resumeWorld) pressResume() string {
	w.t.Helper()
	rec := httptest.NewRecorder()
	w.page.TaskConversationAction(rec, httptest.NewRequest(http.MethodPost, "/ui/tasks/t1/resume", nil))
	require.Equal(w.t, http.StatusSeeOther, rec.Code, rec.Body.String())
	return rec.Header().Get("Location")
}

func (w *resumeWorld) pause() {
	w.t.Helper()
	code, out := w.rest("/projects/p1/tasks/t1/pause")
	require.Equal(w.t, http.StatusOK, code, "%v", out)
	require.Equal(w.t, persistence.TaskStatusPaused, w.status())
}

func TestResume1439_APausedRunGoesOnWhereItStopped(t *testing.T) {
	for name, resume := range resumers {
		t.Run(name, func(t *testing.T) {
			w := newResumeWorld(t, "works", "second")
			w.started("second", 1)
			w.pause()
			before := w.newest().ID
			w.release("second")
			resume(w)
			w.waits(persistence.TaskStatusCompleted)
			require.Equal(t, 1, w.ran("first"), "the finished first step ran again")
			require.Equal(t, before, w.newest().ID, "a new execution was made")
			require.Equal(t, 2, w.ran("second"), "the interrupted step")
			require.Equal(t, 1, w.ran("last"))
		})
	}
}

// Security: resuming a task does not approve the step it waits for.
func TestResume1439_NeverGrantsAnApproval(t *testing.T) {
	for name, resume := range resumers {
		t.Run(name, func(t *testing.T) {
			w := newResumeWorld(t, "approves")
			w.waits(persistence.TaskStatusPending)
			w.pause()
			resume(w)
			require.Never(t, func() bool { return w.ran("last") > 0 }, 300*time.Millisecond, 10*time.Millisecond,
				"the step behind the approval ran, and nobody approved it")
			require.Equal(t, persistence.TaskStatusPending, w.status(), "it waits for the approval again")
			require.Equal(t, 1, w.ran("first"))

			code, out := w.rest("/executions/" + w.newest().ID + "/resume") // the approval itself
			require.Equal(t, http.StatusOK, code, "%v", out)
			w.waits(persistence.TaskStatusCompleted)
			require.Equal(t, 1, w.ran("first"))
			require.Equal(t, 1, w.ran("last"))
		})
	}
}

func TestResume1439_ATaskThatWaitsForItsSubtaskGoesBackToWaiting(t *testing.T) {
	for name, resume := range resumers {
		for order, endsWhilePaused := range map[string]bool{"the subtask still runs": false, "the subtask ended meanwhile": true} {
			t.Run(name+", "+order, func(t *testing.T) {
				w := newResumeWorld(t, "splits", "kid")
				w.waits(persistence.TaskStatusWaitingForChildren)
				w.started("kid", 1)
				w.pause()
				if endsWhilePaused {
					w.release("kid")
					kids, err := w.tasks.GetChildren(w.ctx, "t1")
					require.NoError(t, err)
					require.Len(t, kids, 1)
					require.Eventually(t, func() bool {
						kid, err := w.tasks.Get(w.ctx, kids[0].ID)
						return err == nil && kid.Status == persistence.TaskStatusCompleted
					}, 20*time.Second, 5*time.Millisecond)
				}
				resume(w)
				if !endsWhilePaused {
					require.Never(t, func() bool { return w.status() != persistence.TaskStatusWaitingForChildren }, 200*time.Millisecond, 10*time.Millisecond,
						"it went on before its subtask ended")
					w.release("kid")
				}
				w.waits(persistence.TaskStatusCompleted)
				require.Equal(t, 1, w.ran("kid"))
			})
		}
	}
}

// The question's buttons are valid again: its answer is accepted.
func TestResume1439_ATaskThatWaitsForAnAnswerGoesBackToItsQuestion(t *testing.T) {
	for name, resume := range resumers {
		t.Run(name, func(t *testing.T) {
			w := newResumeWorld(t, "asks")
			w.waits(persistence.TaskStatusAwaitingInput)
			cp, err := w.msgs.GetOpenCheckpoint(w.ctx, "t1")
			require.NoError(t, err)
			w.pause()
			resume(w)
			require.Never(t, func() bool { return w.ran("lead") > 1 }, 200*time.Millisecond, 10*time.Millisecond, "it was asked again")
			require.Equal(t, persistence.TaskStatusAwaitingInput, w.status())

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/tasks/t1/messages/"+cp.ID+"/answer", strings.NewReader(`{"choice":"a","content":"A"}`))
			w.api.Routes().ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			w.started("lead", 2)
		})
	}
}

// Without a paused run there is nothing to go on with: the task is queued.
func TestResume1439_WithoutAPausedRunItStartsAtTheFirstStep(t *testing.T) {
	for name := range resumers {
		for state, last := range map[string]persistence.ExecutionStatus{"never started": "", "its last run failed": persistence.ExecutionStatusFailed} {
			t.Run(name+", "+state, func(t *testing.T) {
				w := newResumeWorld(t, "works")
				w.waits(persistence.TaskStatusCompleted)
				id := "t2"
				wf := "works"
				now := time.Now().UTC()
				require.NoError(t, w.tasks.Create(w.ctx, &persistence.Task{ID: id, ProjectID: "p1", WorkflowID: &wf, Status: persistence.TaskStatusPaused, Attempt: 1, MaxAttempts: 2,
					Payload: []byte(`{"context":{"prompt":"do it"}}`), CreationSource: persistence.TaskCreationSourceUser, CreatedAt: now, UpdatedAt: now}))
				if last != "" {
					require.NoError(t, w.execs.Create(w.ctx, &persistence.Execution{ID: "x2", TaskID: id, ProjectID: "p1", WorkflowID: wf, WorkflowRevision: "v1", Status: last, CreatedAt: now, UpdatedAt: now}))
				}
				if name == "rest" {
					code, out := w.rest("/projects/p1/tasks/t2/resume")
					require.Equal(t, http.StatusOK, code)
					require.Equal(t, "QUEUED", out["status"])
				} else {
					rec := httptest.NewRecorder()
					w.page.TaskConversationAction(rec, httptest.NewRequest(http.MethodPost, "/ui/tasks/t2/resume", nil))
					require.Equal(t, "/ui/tasks/t2?notice=resumed", rec.Header().Get("Location"))
				}
				require.Eventually(t, func() bool {
					task, err := w.tasks.Get(w.ctx, id)
					return err == nil && task.Status == persistence.TaskStatusCompleted
				}, 20*time.Second, 5*time.Millisecond)
				require.Equal(t, 2, w.ran("first"), "one run of each task")
			})
		}
	}
}

// Ten people press Resume at once: one run.
func TestResume1439_ManyResumesMakeOneRun(t *testing.T) {
	w := newResumeWorld(t, "works", "second")
	w.started("second", 1)
	w.pause()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(page bool) {
			defer wg.Done()
			if page {
				rec := httptest.NewRecorder()
				w.page.TaskConversationAction(rec, httptest.NewRequest(http.MethodPost, "/ui/tasks/t1/resume", nil))
				return
			}
			rec := httptest.NewRecorder()
			w.api.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/tasks/t1/resume", nil))
			if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
				t.Errorf("answered %d: %s", rec.Code, rec.Body)
			}
		}(i%2 == 0)
	}
	wg.Wait()
	w.started("second", 2)
	w.release("second")
	w.waits(persistence.TaskStatusCompleted)
	list, err := w.execs.List(w.ctx, persistence.ExecutionFilter{TaskID: &[]string{"t1"}[0]})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, 1, w.ran("first"))
	require.Equal(t, 2, w.ran("second"))
	require.Equal(t, 1, w.ran("last"))
}

// The task reads PAUSED a moment before its run has ended. A resume in that
// moment used to queue the task: its checkpoint was lost.
func TestResume1439_WhileThePauseIsStillStopping(t *testing.T) {
	w := newResumeWorld(t, "works", "second")
	w.started("second", 1)
	w.mu.Lock()
	w.linger = make(chan struct{})
	w.mu.Unlock()
	paused := make(chan struct{})
	go func() {
		defer close(paused)
		_, _ = w.exec.Pause("t1")
	}()
	require.Eventually(t, func() bool { return w.status() == persistence.TaskStatusPaused }, 30*time.Second, 2*time.Millisecond)
	require.True(t, w.exec.IsExecuting("t1"), "the seam: the run must still be ending")

	code, out := w.rest("/projects/p1/tasks/t1/resume")
	require.Equal(t, http.StatusConflict, code, "%v", out)
	require.Contains(t, w.pressResume(), "resumed-stale")
	require.Equal(t, persistence.TaskStatusPaused, w.status(), "nothing was queued")

	w.mu.Lock()
	close(w.linger)
	w.linger = nil
	w.mu.Unlock()
	<-paused
	w.release("second")
	resumers["rest"](w)
	w.waits(persistence.TaskStatusCompleted)
	require.Equal(t, 1, w.ran("first"))
}

// A daemon that shuts down starts no run; the task stays paused.
func TestResume1439_DuringAShutdown(t *testing.T) {
	w := newResumeWorld(t, "works", "second")
	w.started("second", 1)
	w.mu.Lock()
	w.linger = make(chan struct{})
	w.mu.Unlock()
	down := make(chan struct{})
	go func() {
		defer close(down)
		_ = w.exec.Shutdown(context.Background())
	}()
	require.Eventually(t, func() bool { return w.status() == persistence.TaskStatusPaused }, 30*time.Second, 2*time.Millisecond)
	code, out := w.rest("/projects/p1/tasks/t1/resume")
	require.Equal(t, http.StatusConflict, code, "%v", out)
	w.mu.Lock()
	close(w.linger)
	w.linger = nil
	w.mu.Unlock()
	<-down
	// The HTTP server closes after the executor. A resume in between started a
	// run (GitHub #1495, found at review).
	code, out = w.rest("/projects/p1/tasks/t1/resume")
	require.Equal(t, http.StatusConflict, code, "%v", out)
	require.Equal(t, 1, w.ran("second"), "a run started during the shutdown")
	require.Equal(t, persistence.ExecutionStatusPaused, w.newest().Status)

	// The next start, a new executor in the daemon, takes it over. Paused by a person now, it stays paused at
	// the start after that; the shutdown's reason was kept until 2027.1.0.
	require.NoError(t, w.exec.Stop(w.ctx))
	require.NoError(t, w.exec.Recover(w.ctx))
	w.started("second", 2)
	w.waits(persistence.TaskStatusRunning)
	w.pause()
	require.NoError(t, w.exec.Recover(w.ctx))
	require.Never(t, func() bool { return w.ran("second") > 2 }, 200*time.Millisecond, 10*time.Millisecond, "a restart resumed what a person had paused")
	require.Equal(t, persistence.TaskStatusPaused, w.status())
}

// A cancel wins over a resume, also of a task that waited.
func TestResume1439_ACancelledTaskStaysCancelled(t *testing.T) {
	w := newResumeWorld(t, "approves")
	w.waits(persistence.TaskStatusPending)
	w.pause()
	ok, err := w.tasks.TransitionConditional(w.ctx, "t1", []persistence.TaskStatus{persistence.TaskStatusPaused}, persistence.TaskStatusCancelled, persistence.TransitionOpts{})
	require.NoError(t, err)
	require.True(t, ok)
	_, rerr := w.exec.Resume("t1")
	require.ErrorIs(t, rerr, executor.ErrResumeRefused)
	code, _ := w.rest("/projects/p1/tasks/t1/resume")
	require.Equal(t, http.StatusConflict, code)
	require.Contains(t, w.pressResume(), "stale")
	require.Equal(t, persistence.TaskStatusCancelled, w.status())
	require.Zero(t, w.ran("last"))
}

// GitHub #1560, one failure of TestResume1439_DuringAShutdown in CI: the task
// was resumed before the scheduler gave back the lease of the run that had
// stopped. The late write put PENDING over the new run's RUNNING, and the task
// seemed to wait until it ended.
func TestResume1560_ALateReleaseKeepsRunning(t *testing.T) {
	w := newResumeWorld(t, "works", "second")
	w.started("second", 1)
	hold := make(chan struct{})
	w.leases.mu.Lock()
	w.leases.hold = hold
	w.leases.mu.Unlock()
	w.pause()
	require.Eventually(t, func() bool { // the scheduler has read PAUSED and is about to write
		w.leases.mu.Lock()
		defer w.leases.mu.Unlock()
		return w.leases.hold == nil
	}, 30*time.Second, 5*time.Millisecond)
	resumers["rest"](w)
	w.started("second", 2)
	w.waits(persistence.TaskStatusRunning)
	close(hold)
	require.NoError(t, <-w.leases.done)
	require.Equal(t, persistence.TaskStatusRunning, w.status())
	w.release("second")
	w.waits(persistence.TaskStatusCompleted)
	require.Equal(t, 1, w.ran("first"))
}

// GitHub #1570, one failure of TestResume1439_APausedRunGoesOnWhereItStopped in
// CI: the task was resumed after its paused run had ended and before the
// scheduler read it. The scheduler took the RUNNING for a run that had died,
// and the task became FAILED while it ran.
func TestResume1570_AResumeBeforeTheSchedulerLooks(t *testing.T) {
	for name, ended := range map[string]bool{"the new run goes on": false, "the new run ended": true} {
		t.Run(name, func(t *testing.T) {
			w := newResumeWorld(t, "works", "second")
			w.started("second", 1)
			read := make(chan chan struct{})
			w.leases.mu.Lock()
			w.leases.read = read
			w.leases.mu.Unlock()
			w.pause()
			goOn := <-read // the scheduler is about to read the task
			resumers["rest"](w)
			w.started("second", 2)
			if ended {
				w.release("second")
				w.waits(persistence.TaskStatusCompleted)
				close(goOn)
			} else {
				close(goOn)
				require.Never(t, func() bool { return w.status() != persistence.TaskStatusRunning }, 500*time.Millisecond, 10*time.Millisecond,
					"the task runs")
				w.release("second")
			}
			w.waits(persistence.TaskStatusCompleted)
			require.Never(t, func() bool { return w.status() != persistence.TaskStatusCompleted }, 200*time.Millisecond, 10*time.Millisecond)
			require.Equal(t, 1, w.ran("first"))
			require.Equal(t, 1, w.ran("last"))
		})
	}
}

// GitHub #1561: a cancel that another node wrote, which this one has not
// noticed yet, was overwritten when the run stopped to wait for its subtasks.
// The task then waited, and its subtasks ran.
func TestPark1561_ACancelBeforeTheWaitStays(t *testing.T) {
	w := newResumeWorld(t, "splits", "splitter", "kid")
	w.started("splitter", 1)
	moved, err := w.tasks.TransitionConditional(w.ctx, "t1", persistence.CancellableTaskStatuses(), persistence.TaskStatusCancelled,
		persistence.TransitionOpts{ClearLease: true})
	require.NoError(t, err)
	require.True(t, moved)
	w.release("splitter")
	require.Eventually(t, func() bool { return !w.exec.IsExecuting("t1") }, 30*time.Second, 5*time.Millisecond)
	kids, err := w.tasks.GetChildren(w.ctx, "t1")
	require.NoError(t, err)
	for _, kid := range kids {
		t.Logf("subtask: %s", kid.Status)
		require.Equal(t, persistence.TaskStatusCancelled, kid.Status, "a subtask of a cancelled task is %s", kid.Status)
	}
	require.Equal(t, persistence.TaskStatusCancelled, w.status())
	require.Equal(t, persistence.ExecutionStatusCancelled, w.newest().Status)
}
