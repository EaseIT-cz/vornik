package service

// GitHub #1268: a companion review whose readability measurement failed ended
// COMPLETED with a message that says so, and nobody could read it.
//
// Found at: review. A user sees it in the answer of `result`, so this runs the
// SHIPPED workflow file through the real Execute loop over SQLite and reads
// the task back through the real API router (companion MCP and REST), the task
// page and the completion notice. Design: swarm-recovery-design.md, "Change
// 2026-12-24: a completed end's message reaches the reader".

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/ui"
)

const (
	adminKey1268 = "sk-admin-1268"
	missing1268  = "Architectural review completed; the readability measurement failed, so readability.md is missing"
)

type measure1268 struct{ err error }

func (measure1268) Name() string { return "text.readability" }
func (m measure1268) Execute(context.Context, executor.SystemStepInput) (executor.SystemStepResult, error) {
	return executor.SystemStepResult{Result: json.RawMessage(`{"message":"measured"}`)}, m.err
}

type notices1268 struct {
	mu   sync.Mutex
	said []string
}

func (n *notices1268) NotifyTaskCompleted(_ context.Context, _ *persistence.Task, _ bool, message string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.said = append(n.said, message)
}

func TestEndMessage_1268_AReviewSaysWhatIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		measure error
		want    string
		notice  string
	}{
		{"the measurement failed", errors.New("store down"), missing1268, missing1268 + "\n\nVerdict: GREEN"},
		{"the measurement worked", nil, "", "Verdict: GREEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			const wf = "companion-architectural-review"
			shipped, err := os.ReadFile(filepath.Join("..", "..", "configs", "workflows", wf+".md"))
			require.NoError(t, err)
			// The fake agent writes result.json only.
			body := strings.Replace(string(shipped), `    require_output_glob: "artifacts/out/review.md"`+"\n", "", 1)
			require.NotEqual(t, string(shipped), body)
			root := t.TempDir()
			for name, text := range map[string]string{
				"projects/p1.yaml":        "projectId: p1\ndisplayName: P\nswarmId: s1\ndefaultWorkflowId: " + wf + "\n",
				"swarms/s1.md":            "---\nswarmId: s1\nroles:\n  - name: reviewer\n    runtime:\n      image: localhost/vornik-agent:test\n---\n",
				"workflows/" + wf + ".md": body,
			} {
				p := filepath.Join(root, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte(text), 0o644))
			}
			reg := registry.New()
			require.NoError(t, reg.Load(root))

			db := sqlitetest.File(t, "end1268.db")
			tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
			handlers := executor.NewSystemHandlerRegistry()
			handlers.Register(measure1268{tc.measure})
			notices := &notices1268{}
			cfg := executor.DefaultConfig()
			cfg.RetryDelay = 0
			cfg.ProjectWorkspacePath = t.TempDir()
			e := executor.NewWithOptions(&e2e372Runtime{result: `{"status":"COMPLETED","message":"Verdict: GREEN"}`},
				execs, sqlite.NewArtifactRepository(db.DB), tasks, cfg,
				executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(reg),
				executor.WithSystemHandlers(handlers), executor.WithCompletionNotifier(notices))
			t.Cleanup(func() { _ = e.Stop(ctx) })
			now, wfID := time.Now().UTC(), wf
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", WorkflowID: &wfID,
				Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
				Payload: []byte(`{"context":{"prompt":"review it"}}`), CreatedAt: now, UpdatedAt: now}))
			require.NoError(t, e.Execute("t1"))
			require.Eventually(t, func() bool { return !e.IsExecuting("t1") }, 20*time.Second, 5*time.Millisecond)

			// The file is edited after the run: an old task keeps its words.
			p := filepath.Join(root, "workflows", wf+".md")
			require.NoError(t, os.WriteFile(p, []byte(strings.ReplaceAll(body, missing1268, "EDITED SINCE")), 0o644))
			require.NoError(t, reg.Load(root))

			keys := sqlite.NewAPIKeyRepository(db.DB)
			key, err := apikey.Generate("p1")
			require.NoError(t, err)
			require.NoError(t, keys.Create(ctx, &persistence.APIKey{ID: "k1", ProjectID: "p1", Name: "s", KeyHash: apikey.Hash(key),
				KeyPrefix: apikey.DisplayPrefix(key), ClientKind: "claude-code", SessionLabel: "test", CreatedAt: now}))
			srv := api.NewServer(api.WithLogger(zerolog.Nop()), api.WithTaskRepository(tasks), api.WithExecutionRepository(execs),
				api.WithAPIKeyRepository(keys), api.WithProjectRegistry(reg), api.WithMetricsRegistry(prometheus.NewRegistry()),
				api.WithAdminClassKeys(config.AdminConfig{Enabled: true, AllowedKeys: []string{adminKey1268}}))
			apiCfg := &config.Config{}
			apiCfg.API.AuthEnabled = true
			apiCfg.API.APIKeys = []string{adminKey1268}
			router := api.NewRouter(srv, apiCfg).Handler()
			call := func(method, path, bearer, body string) string {
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+bearer)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				return rec.Body.String()
			}

			var rpc struct {
				Result struct {
					Content []struct{ Text string }
				}
			}
			require.NoError(t, json.Unmarshal([]byte(call(http.MethodPost, "/api/v1/mcp/companion", key,
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"result","arguments":{"task_id":"t1"}}}`)), &rpc))
			require.Len(t, rpc.Result.Content, 1)
			requireField1268(t, rpc.Result.Content[0].Text, "end_message", tc.want)
			requireField1268(t, call(http.MethodGet, "/api/v1/projects/p1/tasks/t1", adminKey1268, ""), "endMessage", tc.want)

			page := httptest.NewRecorder()
			ui.NewServer(ui.WithTaskRepository(tasks), ui.WithExecutionRepository(execs)).Handler().
				ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/tasks/t1", nil))
			require.Equal(t, http.StatusOK, page.Code)
			require.Equal(t, tc.want != "", strings.Contains(page.Body.String(), "How it ended"))

			notices.mu.Lock()
			defer notices.mu.Unlock()
			require.Equal(t, []string{tc.notice}, notices.said)
		})
	}
}

// requireField1268 reads a COMPLETED task's answer; no message means no key.
func requireField1268(t *testing.T, body, key, want string) {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &out), body)
	require.Equal(t, "COMPLETED", out["status"], body)
	got, present := out[key]
	require.Equal(t, want != "", present, body)
	if present {
		require.Equal(t, want, got)
	}
}

// GitHub #1268, review of 0db19a676: a delegating first step whose child
// failed moved to its on_fail end without a checkpoint, and a workflow whose
// entrypoint is an end was never checkpointed, so the run kept the wrong
// current step and the end's message was lost.
func TestEndMessage_1268_EveryWayToAnEndIsCheckpointed(t *testing.T) {
	const missing = "The child task failed, so its part is missing"
	for _, tc := range []struct{ name, graph string }{
		{"a delegated child failed", "entrypoint: decompose\nresume_after_children: true\nsteps:\n  decompose:\n    type: agent\n    role: lead\n" +
			"    prompt: \"split it\"\n    on_success: done\n    on_fail: partial\nterminals:\n  done:\n    status: COMPLETED\n"},
		// companion-rag-ingest has this shape: the daemon ingests, no step runs.
		{"the entrypoint is an end", "entrypoint: partial\ningest_input_artifacts: true\nsteps: {}\nterminals:\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			for name, text := range map[string]string{
				"projects/p1.yaml": "projectId: p1\ndisplayName: P\nswarmId: s1\ndefaultWorkflowId: wf1\n",
				"swarms/s1.md":     "---\nswarmId: s1\nroles:\n  - name: lead\n    runtime:\n      image: localhost/vornik-agent:test\n---\n",
				"workflows/wf1.md": "---\nworkflowId: wf1\n" + tc.graph + "  partial:\n    status: COMPLETED\n    recovery: true\n    message: \"" + missing + "\"\n---\n",
			} {
				p := filepath.Join(root, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte(text), 0o644))
			}
			reg := registry.New()
			require.NoError(t, reg.Load(root))
			db := sqlitetest.File(t, "ends1268.db")
			tasks, execs := sqlite.NewTaskRepository(db.DB), sqlite.NewExecutionRepository(db.DB)
			notices := &notices1268{}
			cfg := executor.DefaultConfig()
			cfg.RetryDelay = 0
			cfg.ProjectWorkspacePath = t.TempDir()
			e := executor.NewWithOptions(&e2e372Runtime{result: `{"message":"split"}`}, execs, sqlite.NewArtifactRepository(db.DB), tasks, cfg,
				executor.WithLogger(zerolog.Nop()), executor.WithWorkflowResolver(reg), executor.WithCompletionNotifier(notices))
			t.Cleanup(func() { _ = e.Stop(ctx) })

			now, wf, parent := time.Now().UTC(), "wf1", "t1"
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", WorkflowID: &wf, Status: persistence.TaskStatusLeased,
				Attempt: 1, MaxAttempts: 1, Payload: []byte(`{"context":{"prompt":"go"}}`), CreatedAt: now, UpdatedAt: now}))
			require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "child", ProjectID: "p1", WorkflowID: &wf, ParentTaskID: &parent,
				Status: persistence.TaskStatusFailed, Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
			require.NoError(t, e.Execute("t1"))
			require.Eventually(t, func() bool { return !e.IsExecuting("t1") }, 20*time.Second, 5*time.Millisecond)

			task, err := tasks.Get(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, persistence.TaskStatusCompleted, task.Status)
			run, err := execs.GetByTaskID(ctx, "t1")
			require.NoError(t, err)
			require.Equal(t, missing, registry.EndMessage(task, run))
			notices.mu.Lock()
			defer notices.mu.Unlock()
			require.Equal(t, []string{missing}, notices.said)
		})
	}
}
