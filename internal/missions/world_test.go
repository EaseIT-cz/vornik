package missions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/autonomy"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/scheduler"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/spawn"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/taskcreate"
)

// The deciding tests of GitHub #1230 (LLD 2026-12-23-missions-design.md,
// 10.11) run on the real loops: the scheduler leases, the executor runs the
// workflow, the dispatcher runs the turn, SQLite holds the state. Scripted
// are the model, the container and the clock. A restart is a turn's goroutine
// that ends where it stands (runtime.Goexit), then a new Service.

const testProject = "p1"

// world is one daemon.
type world struct {
	t        *testing.T
	ctx      context.Context
	db       *sqlite.DB
	reg      *registry.Registry
	tasks    persistence.TaskRepository
	usage    persistence.TaskLLMUsageRepository
	missions persistence.MissionRepository
	exec     *executor.Executor
	sched    *scheduler.Scheduler
	rt       *fakeContainers
	model    *fakeModel
	provider chat.Provider // model, unless a test wraps it
	handlers *executor.SystemHandlerRegistry
	calls    *callLedger
	callMode func(string) taintlineage.Mode // of the write gate, for a returning call
	subtasks bool                           // taint_lineage.include_subtasks
	// issue is the service's Deps.Issue.
	issue  func(context.Context, *registry.Project, string, int) (*forge.ForgeJob, error)
	issues func(context.Context, *registry.Project, int) (string, forge.IssueList, error)
	draft  func(context.Context, *registry.Project, string) (forge.DraftReader, string, error)
	svc    *Service
	window int
	deps   string // the daemon's dependency cache

	mu      sync.Mutex
	offset  time.Duration
	notices []string
	// notifyErr makes every notice fail.
	notifyErr error
	// beforeTaskCreate runs in front of every task insert of the executor.
	beforeTaskCreate func(*persistence.Task)
	beforeRelease    func(taskID string) // the scheduler gives a lease back
}

// fakeContainers runs every agent step: the image name picks the result, and
// a closed gate holds the container of that image open.
type fakeContainers struct {
	mu      sync.Mutex
	n       int
	results map[string]string
	gates   map[string]chan struct{}
	images  map[string]string
	// work is what the agent does in the task's worktree, before its result is
	// read; an image it does not name does nothing.
	work map[string]func(worktree string)
	// input gets what the daemon wrote for each container to read.
	input     func(text string)
	workspace string
}

func (r *fakeContainers) StartContainer(_ context.Context, c *runtime.ContainerConfig) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	image := strings.TrimSuffix(strings.TrimPrefix(c.Image, "localhost/"), ":test")
	if r.input != nil {
		text, err := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		if err != nil {
			return "", err
		}
		r.input(string(text))
	}
	if work := r.work[image]; work != nil {
		work(filepath.Join(r.workspace, c.ProjectID, ".worktrees", c.TaskID))
	}
	result := r.results[image]
	if result == "" {
		result = `{"status":"COMPLETED","message":"outcome of ` + image + `"}`
	}
	if err := os.MkdirAll(c.OutputDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(c.OutputDir, "result.json"), []byte(result), 0o644); err != nil {
		return "", err
	}
	id := fmt.Sprintf("c%d", r.n)
	r.images[id] = image
	return id, nil
}

func (r *fakeContainers) WaitForExit(ctx context.Context, id string, _ time.Duration) (int, error) {
	r.mu.Lock()
	gate := r.gates[r.images[id]]
	r.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return 1, ctx.Err()
		}
	}
	return 0, nil
}

// holdSlow keeps every container of the image "slow" running until release.
func (r *fakeContainers) holdSlow() (release func()) {
	gate := make(chan struct{})
	r.mu.Lock()
	r.gates["slow"] = gate
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		delete(r.gates, "slow")
		r.mu.Unlock()
		close(gate)
	})
}

func (r *fakeContainers) StopContainer(context.Context, string, bool) error { return nil }
func (r *fakeContainers) InspectContainer(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (r *fakeContainers) GetContainerByTask(context.Context, string) (*runtime.Container, error) {
	return nil, nil
}
func (r *fakeContainers) RemoveContainer(context.Context, string, bool) error { return nil }
func (r *fakeContainers) Logs(context.Context, string, int) (string, error)   { return "", nil }

// fakeModel answers each call with the next step of its script; an exhausted
// script answers with plain text, which ends the turn.
type fakeModel struct {
	chat.Provider
	name string

	mu     sync.Mutex
	script []func(ctx context.Context, msgs []chat.Message) (chat.Message, error)
	calls  int
	asked  []string // the model of each call
	last   []chat.Message
	tools  []int // how many tools each call was offered
	tokens int
}

func (m *fakeModel) Model() string { return m.name }
func (m *fakeModel) WithModel(name string) chat.Provider {
	return &pinnedModel{fakeModel: m, name: name}
}

type pinnedModel struct {
	*fakeModel
	name string
}

func (p *pinnedModel) Model() string { return p.name }
func (p *pinnedModel) CompleteWithTools(ctx context.Context, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	return p.answer(ctx, p.name, msgs, tools)
}

func (m *fakeModel) CompleteWithTools(ctx context.Context, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	return m.answer(ctx, m.name, msgs, tools)
}

func (m *fakeModel) answer(ctx context.Context, model string, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	m.mu.Lock()
	m.calls++
	m.asked = append(m.asked, model)
	m.last = msgs
	m.tools = append(m.tools, len(tools))
	step := func(context.Context, []chat.Message) (chat.Message, error) { return say("nothing to do"), nil }
	if len(m.script) > 0 {
		step, m.script = m.script[0], m.script[1:]
	}
	tokens := m.tokens
	m.mu.Unlock()
	msg, err := step(ctx, msgs)
	if err != nil {
		return nil, err
	}
	r := &chat.ChatResponse{Model: model}
	r.Usage.PromptTokens = tokens
	r.Choices = append(r.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: msg})
	return r, nil
}

// then adds steps to the script.
func (m *fakeModel) then(steps ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range steps {
		switch s := s.(type) {
		case chat.Message:
			m.script = append(m.script, func(context.Context, []chat.Message) (chat.Message, error) { return s, nil })
		case error:
			m.script = append(m.script, func(context.Context, []chat.Message) (chat.Message, error) { return chat.Message{}, s })
		case func(ctx context.Context, msgs []chat.Message) (chat.Message, error):
			m.script = append(m.script, s)
		default:
			panic(fmt.Sprintf("script step %T", s))
		}
	}
}

// seen is everything the model read in its last call.
func (m *fakeModel) seen() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, msg := range m.last {
		b.WriteString(msg.Content + "\n")
	}
	return b.String()
}

func (m *fakeModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func say(text string) chat.Message { return chat.Message{Role: "assistant", Content: text} }

var callNumber int

func call(tool string, args map[string]any) chat.Message {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	callNumber++
	return chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: fmt.Sprintf("call-%d", callNumber), Type: "function",
		Function: chat.FunctionCall{Name: tool, Arguments: string(raw)}}}}
}

func create(workflow string) chat.Message {
	return call(toolCreateTask, map[string]any{"type": "research", "prompt": "do " + workflow, "workflow_id": workflow})
}

func ask(question string) chat.Message { return call(toolAsk, map[string]any{"question": question}) }

func (w *world) waitCall(d time.Duration) chat.Message {
	return call(toolWait, map[string]any{"until": w.now().Add(d).Format(time.RFC3339), "reason": "test"})
}

// taskGate is the executor's task repository with a hook in front of inserts.
type taskGate struct {
	*sqlite.TaskRepository
	w *world
}

func (g *taskGate) Create(ctx context.Context, task *persistence.Task) error {
	g.w.mu.Lock()
	hook := g.w.beforeTaskCreate
	g.w.mu.Unlock()
	if hook != nil {
		hook(task)
	}
	return g.TaskRepository.Create(ctx, task)
}

func (g *taskGate) ReleaseLease(ctx context.Context, id, lease string, to persistence.TaskStatus, opts persistence.ReleaseOptions) error {
	g.w.mu.Lock()
	hook := g.w.beforeRelease
	g.w.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return g.TaskRepository.ReleaseLease(ctx, id, lease, to, opts)
}

func workflow(id, body string) string {
	return "---\nworkflowId: " + id + "\nentrypoint: run\nsteps:\n" + body + "terminals:\n  done:\n    status: COMPLETED\n---\n"
}

// resuming makes a workflow go on after its first step's children.
func resuming(w string) string {
	return strings.Replace(w, "\nentrypoint:", "\nresume_after_children: true\nentrypoint:", 1)
}

func agentStep(name, role, next string) string {
	return "  " + name + ":\n    type: agent\n    role: " + role + "\n    prompt: \"do work\"\n    on_success: " + next + "\n"
}

const reviewCall = "  ask:\n    type: call_project\n    target_project: p2\n    target_workflow: look\n" +
	"    payload:\n      prompt: Review the change.\n    files: [change.diff]\n"

func testRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"projects/p1.yaml": "projectId: p1\ndisplayName: P1\nswarmId: s1\ndefaultWorkflowId: plain\ndefaultPriority: 40\n",
		"projects/p2.yaml": "projectId: p2\ndisplayName: P2\nswarmId: s1\ndefaultWorkflowId: plain\ndefaultPriority: 40\n",
		"projects/careful.yaml": "projectId: careful\ndisplayName: Careful\nswarmId: s1\ndefaultWorkflowId: plain\ndefaultPriority: 40\n" +
			"autonomy:\n  requireApproval: true\n",
		"projects/narrow.yaml": "projectId: narrow\ndisplayName: Narrow\nswarmId: s1\ndefaultWorkflowId: plain\ndefaultPriority: 40\n" +
			"missions:\n  workflows: [slow]\n  max_open_tasks: 1\n",
		// ingest names no role, so it fits every project.
		"workflows/ingest.md": workflow("ingest", "  run:\n    type: system\n    handler: memory.ingest\n    on_success: done\n"),
		"workflows/plain.md":  workflow("plain", agentStep("run", "plain", "done")),
		"workflows/slow.md":   workflow("slow", agentStep("run", "slow", "done")),
		"workflows/two.md":    workflow("two", agentStep("run", "slow", "second")+agentStep("second", "plain", "done")),
		// issue publishes what its one agent step made.
		"workflows/issue.md": workflow("issue", agentStep("run", "coder", "publish")+
			"  publish:\n    type: system\n    handler: forge.open_change_request\n    description_from: run\n    on_success: done\n"),
		// triaged asks first whether there is anything to do, and may end without
		// its publishing step.
		"workflows/triaged.md": workflow("triaged", "  run:\n    type: agent\n    role: coder\n    prompt: \"do work\"\n    gates:\n"+
			"      - condition: \"triage.fit == true\"\n        target: publish\n      - condition: \"triage.fit == false\"\n        target: done\n"+
			"  publish:\n    type: system\n    handler: forge.open_change_request\n    on_success: done\n"),
		// guarded has a step for a failed first one.
		"workflows/guarded.md": workflow("guarded", agentStep("run", "coder", "publish")+"    on_fail: rescue\n"+agentStep("rescue", "plain", "done")+
			"  publish:\n    type: system\n    handler: forge.open_change_request\n    description_from: run\n    on_success: done\n"),
		// split hands its work to a child task.
		"workflows/split.md":  workflow("split", agentStep("run", "split", "done")),
		"workflows/splitx.md": workflow("splitx", agentStep("run", "splitx", "done")),
		// review sends what its first step wrote to project p2 and goes on with
		// the answer; reviewed also opens a draft at the end.
		"workflows/review.md": workflow("review", agentStep("run", "coder", "ask")+reviewCall+"    on_success: use\n"+
			"  use:\n    type: agent\n    role: plain\n    prompt: \"The review says: ${outputs.ask.message}\"\n    on_success: done\n"),
		"workflows/reviewed.md": workflow("reviewed", agentStep("run", "coder", "ask")+reviewCall+"    on_success: publish\n"+
			"  publish:\n    type: system\n    handler: forge.open_change_request\n    description_from: run\n    on_success: done\n"),
		// deleg and routed go on after their child; deep's child calls p2.
		"workflows/deleg.md":  resuming(workflow("deleg", agentStep("run", "split", "use")+agentStep("use", "coder", "done"))),
		"workflows/routed.md": resuming(workflow("routed", agentStep("run", "router", "use")+agentStep("use", "coder", "done"))),
		"workflows/deep.md":   resuming(workflow("deep", agentStep("run", "deep", "use")+agentStep("use", "coder", "done"))),
		"workflows/look.md":   workflow("look", agentStep("run", "reviewer", "done")),
		"workflows/across.md": workflow("across", "  run:\n    type: call_project\n    target_project: p2\n    target_workflow: plain\n    expect:\n      schema: summary-v1\n    on_success: done\n"),
	}
	roles := ""
	for _, role := range []string{"plain", "slow", "split", "splitx", "coder", "reviewer", "router", "deep"} {
		roles += "  - name: " + role + "\n    permissions:\n      delegationAllowed: true\n    runtime:\n      image: localhost/" + role + ":test\n"
	}
	files["swarms/s1.md"] = "---\nswarmId: s1\nroles:\n" + roles + "---\n"
	for name, body := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	require.NotNil(t, reg.GetProject(testProject))
	return reg
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := sqlitetest.File(t, "missions.db")
	w := &world{
		t: t, ctx: context.Background(), db: db, reg: testRegistry(t), window: 100_000,
		usage: sqlite.NewTaskLLMUsageRepository(db.DB), missions: sqlite.NewMissionRepository(db.DB),
		rt: &fakeContainers{gates: map[string]chan struct{}{}, images: map[string]string{}, results: map[string]string{
			"split":  `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"the child","role":"slow","workflow":"slow"}]}`,
			"router": `{"status":"COMPLETED","message":"routed","selected_workflow":"slow","reason":"it fits"}`,
			"deep":   `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"the child","role":"coder","workflow":"review"}]}`,
			"splitx": `{"status":"COMPLETED","message":"split","delegatedTasks":[{"prompt":"the child","role":"plain","workflow":"across"}]}`,
		}},
		model: &fakeModel{name: "chat-model", tokens: 10},
	}
	w.provider = w.model
	w.handlers = executor.NewSystemHandlerRegistry()
	w.calls = &callLedger{rows: map[string]*persistence.CrossProjectCall{}}
	w.callMode = func(string) taintlineage.Mode { return taintlineage.ModeAdvisory }
	tasks := &taskGate{TaskRepository: sqlite.NewTaskRepository(db.DB), w: w}
	w.tasks = tasks
	execRepo, artifactRepo := sqlite.NewExecutionRepository(db.DB), sqlite.NewArtifactRepository(db.DB)
	artifactDir := t.TempDir()
	store, err := artifacts.New(artifacts.WithBasePath(artifactDir), artifacts.WithRepository(artifactRepo))
	require.NoError(t, err)
	workspace := t.TempDir()
	require.NoError(t, spawn.RegisterWorkspaceRoot(workspace)) // as service.Run registers the configured one
	cfg := executor.DefaultConfig()
	cfg.DefaultTimeout, cfg.RetryDelay, cfg.ProjectWorkspacePath = 30*time.Second, 0, workspace
	cfg.ArtifactStoragePath, cfg.DependencyCacheDir = artifactDir, t.TempDir()
	w.deps = cfg.DependencyCacheDir
	w.rt.workspace = workspace
	detector, err := secrets.NewMultiDetector(secrets.Config{}) // as the daemon does
	require.NoError(t, err)
	w.exec = executor.NewWithOptions(w.rt, execRepo, artifactRepo, tasks, cfg,
		executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(w.reg), executor.WithArtifactStore(store),
		executor.WithSystemHandlers(w.handlers), executor.WithMissionLimit(w.missions), executor.WithCrossProjectCallRepository(w.calls),
		executor.WithCalledSources(w.missions, func(p string) taintlineage.Mode { return w.callMode(p) }),
		executor.WithSubtaskSources(func(string) bool { return w.subtasks }), executor.WithStepOutcomeRepository(sqlite.NewExecutionStepOutcomeRepository(db.DB)),
		executor.WithConversationalLifecycle(sqlite.NewTaskMessageRepository(db.DB), sqlite.NewTaskScratchpadRepository(db.DB), tasks),
		executor.WithSecrets(detector, nil),
	)
	scfg := scheduler.DefaultConfig()
	scfg.PollInterval, scfg.MaxConcurrency = 20*time.Millisecond, 4
	w.sched = scheduler.NewWithOptions(tasks, scfg, scheduler.WithRuntimeManager(w.rt), scheduler.WithExecutionRepository(execRepo),
		scheduler.WithExecutor(oneClock{w.exec, w}), scheduler.WithArtifactStore(store), scheduler.WithLogger(zerolog.Nop()), scheduler.WithClock(w.now))
	require.NoError(t, w.sched.Start())
	t.Cleanup(func() {
		w.rt.mu.Lock()
		for image, gate := range w.rt.gates {
			close(gate)
			delete(w.rt.gates, image)
		}
		w.rt.mu.Unlock()
		_ = w.sched.Stop()
		// A cancelled task's run still writes into the workspace, which is
		// removed next.
		if rows, err := w.tasks.List(w.ctx, persistence.TaskFilter{PageSize: 100}); err == nil {
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				if !slices.ContainsFunc(rows, func(task *persistence.Task) bool { return w.exec.IsExecuting(task.ID) }) {
					break
				}
			}
		}
		_ = w.exec.Stop(context.Background())
	})
	w.restart()
	return w
}

// newService is one daemon's missions service over the shared database.
func (w *world) newService() *Service {
	detector, err := secrets.NewMultiDetector(secrets.Config{EntropyDisabled: true})
	require.NoError(w.t, err)
	execRepo, artifactRepo := sqlite.NewExecutionRepository(w.db.DB), sqlite.NewArtifactRepository(w.db.DB)
	agent := dispatcher.NewAgent(w.provider, w.tasks, execRepo, artifactRepo, w.reg,
		dispatcher.WithSpend(llmspend.New(w.usage, nil, persistence.TaskLLMUsageSourceDispatcher, "dispatcher")))
	creator := taskcreate.New(taskcreate.WithTaskRepository(w.tasks), taskcreate.WithProjectRegistry(w.reg))
	return New(Deps{
		Missions: w.missions, Tasks: w.tasks, Executions: execRepo, Artifacts: artifactRepo,
		Project: w.reg.GetProject, Turn: agent.Process, CreateTask: creator.Create, CircuitOpen: autonomy.CircuitOpen,
		Teardown: w.exec, Issue: w.issue, Issues: w.issues, Draft: w.draft,
		Notify: func(_ context.Context, _, subject, body string) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.notifyErr != nil {
				return w.notifyErr
			}
			w.notices = append(w.notices, subject+"\n"+body)
			return nil
		},
		Scrub:        func(s string) string { return string(secrets.Redact([]byte(s), detector.Scan([]byte(s)))) },
		ReadOnlyTool: func(string, string) bool { return false },
		CostCap:      func(context.Context, *registry.Project, time.Time) (string, error) { return "", nil },
		ModelKnown:   func(model string) bool { return model == "local-model" },
		Window:       func(string) int { return w.window },
		Now:          w.now,
		Log:          zerolog.Nop(),
	})
}

// restart replaces the service with a new one, as a new daemon would.
func (w *world) restart() { w.svc = w.newService() }

func (w *world) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return time.Now().UTC().Add(w.offset)
}

// oneClock is the executor as the scheduler sees it, with a hold moved to the
// test's clock. The executor sets it on the real one: once pass had moved the
// scheduler's past it, no retry was held any more, and on a slow host the runs
// overtook the test (TestMissionTask1365_GivesUpAndIsNoTryAtTheIssue, full CI of
// 2026-12-25: attempt 2 after a seventh run).
type oneClock struct {
	*executor.Executor
	w *world
}

func (c oneClock) RetryNotBefore(task string) (time.Time, string, bool) {
	at, why, held := c.Executor.RetryNotBefore(task)
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	return at.Add(c.w.offset), why, held
}

func (w *world) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.offset += d
}

func (w *world) sent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.notices...)
}

// scan runs one scan and waits for the turns it started.
func (w *world) scan() {
	w.t.Helper()
	w.svc.Tick(w.ctx)
	w.svc.turns.Wait()
}

func (w *world) start(p StartParams) *persistence.Mission {
	w.t.Helper()
	if p.ProjectID == "" {
		p.ProjectID = testProject
	}
	if p.Charter == "" {
		p.Charter = "Keep the garden watered. Never use the hose at night."
	}
	m, err := w.svc.Start(w.ctx, p)
	require.NoError(w.t, err)
	return m
}

func (w *world) get(id string) *persistence.Mission {
	w.t.Helper()
	m, err := w.missions.Get(w.ctx, id)
	require.NoError(w.t, err)
	return m
}

func (w *world) tasksOf(id string) []*persistence.Task {
	w.t.Helper()
	rows, err := w.tasks.List(w.ctx, persistence.TaskFilter{MissionID: &id, PageSize: 100})
	require.NoError(w.t, err)
	return rows
}

// only returns the one task the mission started itself. A task which that one
// calls can already be there.
func (w *world) only(id string) *persistence.Task {
	w.t.Helper()
	rows := slices.DeleteFunc(w.tasksOf(id), func(t *persistence.Task) bool { return t.ParentTaskID != nil })
	require.Len(w.t, rows, 1)
	return rows[0]
}

func (w *world) child(parent string) *persistence.Task {
	w.t.Helper()
	var child *persistence.Task
	w.eventually("a child of "+parent, func() bool {
		rows, err := w.tasks.GetChildren(w.ctx, parent)
		if err == nil && len(rows) > 0 {
			child = rows[0]
		}
		return child != nil
	})
	return child
}

func (w *world) status(id string) persistence.TaskStatus {
	task, err := w.tasks.Get(w.ctx, id)
	if err != nil || task == nil {
		return ""
	}
	return task.Status
}

// waitContainer waits until a container of the image has started, which is
// after the executor's checks in front of that step.
func (w *world) waitContainer(image string) {
	w.t.Helper()
	w.eventually("a container of "+image, func() bool {
		w.rt.mu.Lock()
		defer w.rt.mu.Unlock()
		for _, started := range w.rt.images {
			if started == image {
				return true
			}
		}
		return false
	})
}

func (w *world) waitStatus(id string, want persistence.TaskStatus) {
	w.t.Helper()
	w.eventually(fmt.Sprintf("task %s to be %s", id, want), func() bool { return w.status(id) == want })
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	rows, _ := w.tasks.List(w.ctx, persistence.TaskFilter{PageSize: 100})
	for _, task := range rows {
		reason := ""
		if task.LastError != nil {
			reason = *task.LastError
		}
		lease := "no lease"
		if task.LeaseID != nil {
			lease = "leased"
		}
		w.t.Logf("task %s %s, attempt %d, %s, still in the executor: %t: %s",
			task.ID, task.Status, task.Attempt, lease, w.exec.IsExecuting(task.ID), reason)
	}
	// Which runs there were tells a run that never began from one that was miscounted (GitHub #1517).
	var runs sql.NullString
	err := w.db.QueryRowContext(w.ctx, `SELECT GROUP_CONCAT(task_id || ' ' || id || ' ' || status || ' ' || COALESCE(started_at, '-'), '; ') FROM executions`).Scan(&runs)
	w.t.Logf("executions: %s (%v)", runs.String, err)
	w.t.Fatalf("waited in vain for %s", what)
}

func (w *world) transcript(id string) string {
	w.t.Helper()
	msgs, err := w.missions.Messages(w.ctx, id)
	require.NoError(w.t, err)
	var b strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&b, "%s: %s%s\n", m.Kind, m.Content, m.ToolCalls)
	}
	return b.String()
}

func (w *world) spend(task *persistence.Task, tokens int64) {
	w.t.Helper()
	require.NoError(w.t, w.usage.Record(w.ctx, &persistence.TaskLLMUsage{ID: persistence.GenerateID("use"), ProjectID: task.ProjectID,
		TaskID: &task.ID, StepID: "run", Role: "plain", Model: "m", PromptTokens: tokens, Source: persistence.TaskLLMUsageSourceDispatcher,
		RecordedAt: time.Now().UTC()}))
}

var errModelDown = errors.New("503 the model is not loaded")
