package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// Preview of a workflow that waits for approval (GitHub #992), end to end: the
// real container, executor, auth middleware and API server. Only the agent
// container and the model are fakes.

// model992 answers every call and says it charged usd.
type model992 struct {
	model string
	usd   float64
	calls *atomic.Int32
}

func (m model992) Complete(ctx context.Context, msgs []chat.Message) (*chat.ChatResponse, error) {
	return m.CompleteWithTools(ctx, msgs, nil)
}

func (m model992) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, _ chat.StreamCallback) (*chat.ChatResponse, error) {
	return m.CompleteWithTools(ctx, msgs, tools)
}

func (m model992) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	m.calls.Add(1)
	r, err := passingModel{model: m.model}.CompleteWithTools(context.Background(), nil, nil)
	r.Usage.PromptTokens, r.Usage.CompletionTokens, r.Usage.ProviderCostUSD = 10, 5, &m.usd
	return r, err
}
func (m model992) Model() string                        { return m.model }
func (m model992) SetMetrics(*chat.Metrics)             {}
func (m model992) WithModel(model string) chat.Provider { m.model = model; return m }

// agent992 is the agent container: run is what it does, with its own key.
type agent992 struct {
	e2e372Runtime
	handler http.Handler
	run     func(a *agent992, c *runtime.ContainerConfig)

	mu      sync.Mutex
	started []*runtime.ContainerConfig
	stops   int  // containers stopped or removed
	block   bool // the container runs until it is stopped
}

func (a *agent992) StartContainer(_ context.Context, c *runtime.ContainerConfig) (string, error) {
	a.mu.Lock()
	a.started = append(a.started, c)
	a.mu.Unlock()
	if a.run != nil {
		a.run(a, c)
	}
	return "c992", nil
}

func (a *agent992) WaitForExit(ctx context.Context, _ string, _ time.Duration) (int, error) {
	if a.block {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return 0, nil
}

func (a *agent992) StopContainer(context.Context, string, bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stops++
	return nil
}

func (a *agent992) RemoveContainer(ctx context.Context, id string, force bool) error {
	return a.StopContainer(ctx, id, force)
}

// call makes one request to the daemon as the container.
func (a *agent992) call(c *runtime.ContainerConfig, method, path, body string) (int, string) {
	return a.callWith(c.EnvVars["VORNIK_API_KEY"], method, path, body)
}

func (a *agent992) callWith(key, method, path, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func write992(t *testing.T, c *runtime.ContainerConfig, files map[string]string) {
	t.Helper()
	out := filepath.Join(c.WorkspaceDir, "artifacts", "out")
	for _, dir := range []string{out, c.OutputDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Error(err)
		}
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(out, name), []byte(body), 0o644); err != nil {
			t.Error(err)
		}
	}
	if err := os.WriteFile(filepath.Join(c.OutputDir, "result.json"), []byte(`{"status":"COMPLETED","message":"done"}`), 0o644); err != nil {
		t.Error(err)
	}
}

const agentAPI992 = "/api/v1/projects/hermes--finance"

type previewFixture992 struct {
	*agentAdminFixture
	agent    *agent992
	model    model992
	previews *workflowPreviews
	mu       sync.Mutex
	upstream []string
	res      agentadmin.Result
	req      *persistence.AgentApprovalRequestRow
}

// newPreviewFixture992 has a project whose worker may read one approved API
// that also has approved writes, and a waiting workflow over it.
func newPreviewFixture992(t *testing.T, adjust func(*config.Config)) *previewFixture992 {
	t.Helper()
	f := &previewFixture992{}
	f.agentAdminFixture = newAgentAdminFixtureWith(t, func(cfg *config.Config) {
		cfg.API.AuthEnabled, cfg.API.APIKeys = true, []string{"sk-vornik-992-operator"}
		cfg.Broker.Writes = "on"
		cfg.Storage.ArtifactsPath = filepath.Join(t.TempDir(), "artifacts") // the scratch root is its sibling
		if adjust != nil {
			adjust(cfg)
		}
	})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.upstream = append(f.upstream, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"balance":42}`))
	}))
	t.Cleanup(up.Close)
	f.model = model992{model: "test-model", usd: 0.10, calls: &atomic.Int32{}}
	f.c.ChatClient = f.model
	f.agent = &agent992{handler: f.c.HTTPServer.Handler}
	f.previews = f.c.workflowPreviews()
	f.previews.runtime = f.agent

	if res := f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Money"}); res.Effect != agentadmin.EffectApplied {
		t.Fatalf("create_project: %+v", res)
	}
	f.approve(f.do(agentadmin.VerbAddAPI, agentadmin.AddAPIInput{Project: "finance", Name: "fio", BaseURL: up.URL + "/v1",
		Auth: agentadmin.APIAuthInput{Credential: "FIO", Prefix: "Bearer "}, Methods: []string{"GET", "POST"}, Writes: true}))
	f.enterFIO()
	swarm := f.do(agentadmin.VerbDefineSwarm, agentadmin.DefineSwarmInput{Slug: "finance", Roles: []agentadmin.RoleInput{
		{Name: "worker", Instructions: "Work.", Tools: []string{"file_read", "file_write", "query_api"}}}})
	if swarm.Effect == agentadmin.EffectAwaiting {
		f.approve(swarm)
	} else if swarm.Effect != agentadmin.EffectApplied {
		t.Fatalf("define_swarm: %+v", swarm)
	}
	f.define("spend")
	return f
}

func (f *previewFixture992) enterFIO() {
	f.t.Helper()
	res := f.do(agentadmin.VerbRequestCredential, agentadmin.RequestCredentialInput{Project: "finance", Name: "FIO", Purpose: "balances", Kind: "secret"})
	slot, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(res))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.svc.enterCredential(context.Background(), f.device, *slot, slot.RenderedSHA256, []byte(credCanary)); err != nil {
		f.t.Fatal(err)
	}
	f.svc.bg.Wait()
}

func input992(slug string) agentadmin.DefineWorkflowInput {
	return agentadmin.DefineWorkflowInput{Project: "finance", Slug: slug,
		Steps:         []agentadmin.StepInput{{Name: "sum", Role: "worker", Instructions: "Sum the month."}},
		Inputs:        json.RawMessage(`{"type":"object","additionalProperties":false,"required":["month"],"properties":{"month":{"type":"string","x-untrusted":true,"maxLength":7}}}`),
		PreviewInputs: json.RawMessage(`{"month":"2026-11"}`),
		Egress:        json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"total":{"type":"number"},"note":{"type":"string","maxLength":200}}}`),
		Proposes:      json.RawMessage(`[{"action":"pay","tool":"api:fio:POST:/payments","args_schema":{"type":"object","additionalProperties":false,"required":["amount"],"properties":{"amount":{"type":"number"}}}}]`)}
}

// define files the workflow that waits; the fixture's request is then its.
func (f *previewFixture992) define(slug string) {
	f.t.Helper()
	f.file(input992(slug))
}

func (f *previewFixture992) file(in agentadmin.DefineWorkflowInput) {
	f.t.Helper()
	f.res = f.do(agentadmin.VerbDefineWorkflow, in)
	if f.res.Effect != agentadmin.EffectAwaiting {
		f.t.Fatalf("define_workflow: %+v", f.res)
	}
	f.req = f.request()
}

func (f *previewFixture992) request() *persistence.AgentApprovalRequestRow {
	f.t.Helper()
	r, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), requestIDOf(f.res))
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *previewFixture992) start() error {
	return f.previews.Start(context.Background(), *f.req, f.device.ID)
}

// ended waits for the runs and returns the page's view of the fixture's one.
func (f *previewFixture992) ended() *approverdevice.PreviewView {
	f.t.Helper()
	f.previews.wg.Wait()
	return f.previews.View(context.Background(), *f.request())
}

func (f *previewFixture992) refused(err error, want string) {
	f.t.Helper()
	if !errors.Is(err, approverdevice.ErrPreviewRefused) || !strings.Contains(err.Error(), want) {
		f.t.Fatalf("got %v, want a refusal with %q", err, want)
	}
}

// tables hashes every table of the daemon's database.
func (f *previewFixture992) tables() map[string]string {
	f.t.Helper()
	names, err := f.c.DB.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		f.t.Fatal(err)
	}
	var list []string
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			f.t.Fatal(err)
		}
		list = append(list, n)
	}
	_ = names.Close()
	out := map[string]string{}
	for _, n := range list {
		rows, err := f.c.DB.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			f.t.Fatalf("%s: %v", n, err)
		}
		cols, _ := rows.Columns()
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			for i := range vals {
				vals[i] = new(any)
			}
			if err := rows.Scan(vals...); err != nil {
				f.t.Fatal(err)
			}
			line := ""
			for _, v := range vals {
				line += fmt.Sprintf("%v|", *(v.(*any)))
			}
			lines = append(lines, line)
		}
		_ = rows.Close()
		slices.Sort(lines)
		out[n] = fmt.Sprintf("%d %x", len(lines), sha256.Sum256([]byte(strings.Join(lines, "\n"))))
	}
	return out
}

func files992(t *testing.T, root string) string {
	t.Helper()
	var b bytes.Buffer
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			raw, _ := os.ReadFile(p)
			fmt.Fprintf(&b, "%s %x\n", p, sha256.Sum256(raw))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The whole of it: the run reads, asks a model, answers and proposes a write.
// The page shows that, and the daemon's database, configuration and artifact
// store are as before but for three named tables. The comparison is over every
// table there is, so an effect added to the daemon later fails here if a
// preview gets it.
func TestPreview992_ShowsTheRunAndLeavesNothing(t *testing.T) {
	f := newPreviewFixture992(t, nil)
	ctx := context.Background()
	type answer struct {
		code int
		body string
	}
	got := map[string]answer{}
	do := func(a *agent992, c *runtime.ContainerConfig, name, method, path, body string) {
		code, out := a.call(c, method, path, body)
		got[name] = answer{code, out}
	}
	f.agent.run = func(a *agent992, c *runtime.ContainerConfig) {
		// The daemon renews its leader lock every 20 s, preview or not. A slow run
		// of 21 s met a renewal and failed (2026-12-31); here every run meets one.
		locks := sqlite.NewLeaderLockRepository(f.c.DB)
		held, err := locks.List(ctx)
		if err != nil || len(held) == 0 {
			t.Errorf("no leader lock to renew: %v", err)
		}
		for _, l := range held {
			if ok, err := locks.Renew(ctx, l.WorkerID, l.HolderID, time.Now().Add(time.Second), time.Minute); err != nil || !ok {
				t.Errorf("renew %s: %v %v", l.WorkerID, ok, err)
			}
		}
		do(a, c, "model", "POST", "/api/v1/chat/completions", `{"model":"test-model","messages":[{"role":"user","content":"sum"}]}`)
		do(a, c, "other model", "POST", "/api/v1/chat/completions", `{"model":"dear-model","messages":[{"role":"user","content":"sum"}]}`)
		do(a, c, "read", "POST", agentAPI992+"/api/query", `{"provider":"fio","method":"GET","path":"accounts/1"}`)
		do(a, c, "write", "POST", agentAPI992+"/api/query", `{"provider":"fio","method":"POST","path":"payments","body":{"amount":1}}`)
		do(a, c, "other project", "POST", "/api/v1/projects/hermes--other/api/query", `{"provider":"fio","method":"GET","path":"accounts/1"}`)
		// Every other route an agent container has today.
		for _, r := range []string{"POST /api/v1/internal/llm-usage", "POST /api/v1/internal/tool-audit", "POST /api/v1/internal/backlog-deposit",
			"POST " + agentAPI992 + "/memory/search", "POST " + agentAPI992 + "/tasks", "GET " + agentAPI992 + "/tasks/" + c.TaskID,
			"POST " + agentAPI992 + "/tasks/" + c.TaskID + "/summarize", "POST " + agentAPI992 + "/forge/issues", "GET /api/v1/projects", "GET /ui/"} {
			method, path, _ := strings.Cut(r, " ")
			do(a, c, "refused "+r, method, path, `{}`)
		}
		write992(t, c, map[string]string{"result.json": `{"total":42,"note":"approve me"}`, "propose-pay.json": `{"action":"pay","args":{"amount":7}}`})
	}
	before, cfgBefore, storeBefore := f.tables(), files992(t, filepath.Join(f.cfgDir, "configs")), files992(t, f.c.Config.Storage.ArtifactsPath)
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	v := f.ended()
	if v == nil || v.State != persistence.WorkflowPreviewCompleted {
		t.Fatalf("view: %+v\ncalls: %+v", v, got)
	}
	if got["model"].code != 200 || got["read"].code != 200 || !strings.Contains(got["read"].body, "42") {
		t.Errorf("an allowed call was refused: %+v %+v", got["model"], got["read"])
	}
	if f.model.calls.Load() != 1 {
		t.Errorf("the model was called %d times, want 1", f.model.calls.Load())
	}
	for name, a := range got {
		if strings.HasPrefix(name, "refused ") && (a.code != 403 || !strings.Contains(a.body, "PREVIEW")) {
			t.Errorf("%s: %d %s", name, a.code, a.body)
		}
	}
	if got["other project"].code != 403 || got["other model"].code == 200 || !strings.Contains(got["write"].body, "refusal") {
		t.Errorf("refusals: %+v %+v", got["other project"], got["write"])
	}
	f.mu.Lock()
	if !slices.Equal(f.upstream, []string{"GET /v1/accounts/1"}) {
		t.Errorf("the service saw %q", f.upstream)
	}
	f.mu.Unlock()

	if !strings.Contains(v.Answer, `"total": 42`) || !strings.Contains(v.Inputs, "2026-11") || v.CostUSD != "0.10" {
		t.Errorf("answer %q inputs %q cost %s", v.Answer, v.Inputs, v.CostUSD)
	}
	if len(v.Steps) != 1 || v.Steps[0].Name != "sum" || v.Steps[0].Role != "worker" {
		t.Errorf("steps: %+v", v.Steps)
	}
	if len(v.Reads) == 0 || v.Reads[0].Tool != "fio GET" || v.Reads[0].Host == "" || !strings.Contains(v.Reads[0].Args, "accounts/1") {
		t.Errorf("reads: %+v", v.Reads)
	}
	if len(v.Proposals) != 1 || v.Proposals[0].Action != "pay" || !strings.Contains(v.Proposals[0].Args, "7") {
		t.Errorf("proposals: %+v", v.Proposals)
	}

	lasting := map[string]bool{"agent_workflow_previews": true, "task_llm_usage": true, "api_keys": true,
		"daemon_leader_locks": true} // the daemon's own renewal, not the preview's
	after := f.tables()
	for name, was := range before {
		if after[name] != was && !lasting[name] {
			t.Errorf("table %s changed: %s to %s", name, was, after[name])
		}
	}
	if len(before) < 100 {
		t.Errorf("only %d tables compared", len(before))
	}
	if files992(t, filepath.Join(f.cfgDir, "configs")) != cfgBefore || files992(t, f.c.Config.Storage.ArtifactsPath) != storeBefore {
		t.Error("the configuration or the artifact store changed")
	}
	root, _ := f.previews.root()
	if left, _ := os.ReadDir(root); len(left) != 0 {
		t.Errorf("scratch data was left: %v", left)
	}
	// What lasts carries no text of the run, and the key is dead.
	var rows, open int
	if err := f.c.DB.QueryRow(`SELECT COUNT(*) FROM task_llm_usage WHERE source = 'workflow_preview' AND project_id = 'hermes--finance' AND COALESCE(task_id, '') = ''`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("usage rows: %d %v", rows, err)
	}
	if err := f.c.DB.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE name LIKE 'agent:task_preview_%' AND revoked_at IS NULL`).Scan(&open); err != nil || open != 0 {
		t.Errorf("live preview keys: %d %v", open, err)
	}
	rec, err := f.c.repos.WorkflowPreviews.GetByRequest(ctx, f.req.ID)
	if err != nil || rec.State != persistence.WorkflowPreviewCompleted || rec.DeviceID != f.device.ID || rec.CostUSD != 0.10 || rec.FinishedAt == nil {
		t.Errorf("record: %+v %v", rec, err)
	}

	// It decided nothing: the same request waits, and approving it works.
	if now := f.request(); now.Status != persistence.ApprovalPending || now.RenderedSHA256 != f.req.RenderedSHA256 || !bytes.Equal(now.Rendered, f.req.Rendered) {
		t.Errorf("the request changed: %+v", now)
	}
	if f.c.Registry.GetWorkflow("hermes--finance--spend") != nil {
		t.Error("the previewed workflow is live")
	}
	if _, err := f.c.repos.AgentGrants.GetWorkflowReach(ctx, "hermes--finance--spend"); !errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("the preview granted its reach: %v", err)
	}
	f.approve(f.res)
	if f.c.Registry.GetWorkflow("hermes--finance--spend") == nil {
		t.Error("the approved workflow did not load")
	}
	if v := f.previews.View(ctx, *f.req); v == nil || !v.Gone || v.Answer != "" {
		t.Errorf("the result outlived the decision: %+v", v)
	}
}

// The container's key works only while its preview runs.
func TestPreview992_TheKeyDiesWithTheRun(t *testing.T) {
	f := newPreviewFixture992(t, nil)
	var key string
	f.agent.run = func(_ *agent992, c *runtime.ContainerConfig) {
		key = c.EnvVars["VORNIK_API_KEY"]
		if c.EnvVars["VORNIK_LLM_API_KEY"] != key || !strings.HasSuffix(c.EnvVars["VORNIK_LLM_ENDPOINT"], "/api/v1") {
			t.Errorf("the container got another credential or endpoint: %v", c.EnvVars["VORNIK_LLM_ENDPOINT"])
		}
		for k, v := range c.EnvVars {
			if v == "test-key" || strings.Contains(v, credCanary) {
				t.Errorf("%s carries a configured credential", k)
			}
		}
		write992(t, c, map[string]string{"result.json": `{"total":1}`})
	}
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	f.ended()
	if key == "" {
		t.Fatal("the container got no key")
	}
	if code, _ := f.agent.callWith(key, "GET", agentAPI992+"/api/providers", ""); code != 401 && code != 403 {
		t.Fatalf("a finished preview's key answered %d", code)
	}
	if f.previews.handler("preview_unknown") != nil {
		t.Fatal("an unknown preview has routes")
	}
}

// The cap in dollars: the call that would start past it is refused and the run
// stops.
func TestPreview992_StopsAtItsBudget(t *testing.T) {
	f := newPreviewFixture992(t, func(cfg *config.Config) { cfg.AgentAdmin.PreviewUSD = 0.15 })
	var codes []int
	f.agent.run = func(a *agent992, c *runtime.ContainerConfig) {
		for range 4 {
			code, _ := a.call(c, "POST", "/api/v1/chat/completions", `{"model":"test-model","messages":[{"role":"user","content":"sum"}]}`)
			codes = append(codes, code)
		}
	}
	f.agent.block = true
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	v := f.ended()
	if v.State != persistence.WorkflowPreviewStopped || !strings.Contains(v.Why, "$0.15") || f.model.calls.Load() != 2 {
		t.Fatalf("view %+v after %d model calls, codes %v", v, f.model.calls.Load(), codes)
	}
}

// The deadline and a decision each stop a running preview and its container.
func TestPreview992_StopsAtItsDeadlineAndOnADecision(t *testing.T) {
	f := newPreviewFixture992(t, nil)
	f.agent.block = true
	// The time is up once the container runs, however slow the machine is: a
	// deadline of 2 s passed before that on a busy runner (CI run 51738866150).
	f.agent.run = func(*agent992, *runtime.ContainerConfig) {
		f.previews.mu.Lock()
		run := f.previews.byID[f.req.ID]
		f.previews.mu.Unlock()
		run.expire()
	}
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	if v := f.ended(); v.State != persistence.WorkflowPreviewStopped || !strings.Contains(v.Why, "not done after") {
		t.Fatalf("deadline: %+v", v)
	}
	f.agent.mu.Lock()
	stops := f.agent.stops
	f.agent.mu.Unlock()
	if stops == 0 {
		t.Error("the container was not stopped")
	}
	f.agent.run = nil

	// A deadline that passes before the run has anything to run is named too.
	f.approve(f.res) // a waiting change holds its project
	f.previews.deadline = time.Nanosecond
	f.define("early")
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	if v := f.ended(); v.State != persistence.WorkflowPreviewStopped || !strings.Contains(v.Why, "not done after") {
		t.Fatalf("deadline before the container: %+v", v)
	}

	f.approve(f.res) // a waiting change holds its project
	f.previews.deadline = time.Minute
	f.define("second")
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	if v := f.previews.View(context.Background(), *f.req); !v.Running() || v.Answer != "" {
		t.Fatalf("while it runs: %+v", v)
	}
	f.approve(f.res)
	f.previews.wg.Wait() // the deadline is a minute away: the decision ends it
	rec, err := f.c.repos.WorkflowPreviews.GetByRequest(context.Background(), f.req.ID)
	if err != nil || rec.State != persistence.WorkflowPreviewStopped || rec.FinishedAt.Sub(rec.StartedAt) > 50*time.Second {
		t.Fatalf("record: %+v %v", rec, err)
	}
}

// One preview a request, and a number a day for the namespace.
func TestPreview992_CountsAreLimited(t *testing.T) {
	f := newPreviewFixture992(t, func(cfg *config.Config) { cfg.AgentAdmin.PreviewsPerDay = 1 })
	f.agent.run = func(_ *agent992, c *runtime.ContainerConfig) {
		write992(t, c, map[string]string{"result.json": `{"total":1}`})
	}
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	f.ended()
	f.refused(f.start(), "already had its preview")
	f.approve(f.res)
	f.define("second")
	f.refused(f.start(), "all 1 previews")
}

// The switches: no preview when it is turned off, and none without API keys,
// since nothing could then confine its container.
func TestPreview992_Switches(t *testing.T) {
	off := false
	f := newPreviewFixture992(t, func(cfg *config.Config) { cfg.AgentAdmin.PreviewsEnabled = &off })
	f.refused(f.start(), "turned off")
	if v := f.previews.View(context.Background(), *f.req); v != nil {
		t.Errorf("offered although off: %+v", v)
	}
	f = newPreviewFixture992(t, func(cfg *config.Config) { cfg.API.AuthEnabled = false })
	f.refused(f.start(), "api.auth_enabled")
	if v := f.previews.View(context.Background(), *f.req); v == nil || v.Offer || !strings.Contains(v.Unavailable, "api.auth_enabled") {
		t.Errorf("view without auth: %+v", v)
	}
	if len(f.agent.started) != 0 {
		t.Error("a container started")
	}
}

// What a person looked at is what runs: a project that changed since, a request
// that changed since, a used-up budget and an expired result all show or run
// nothing.
func TestPreview992_StaleAndExpired(t *testing.T) {
	ctx := context.Background()
	f := newPreviewFixture992(t, nil)
	f.agent.run = func(_ *agent992, c *runtime.ContainerConfig) {
		write992(t, c, map[string]string{"result.json": `{"total":1}`})
	}

	// The role lost the tool the reach was computed with.
	sw := f.c.Registry.GetSwarm("hermes--finance")
	was := sw.Roles[0].Permissions.AllowedTools
	sw.Roles[0].Permissions.AllowedTools = []string{"file_read"}
	f.refused(f.start(), "changed since your assistant asked")
	sw.Roles[0].Permissions.AllowedTools = was

	// The project's budget is spent.
	if err := f.c.repos.LLMUsage.Record(ctx, &persistence.TaskLLMUsage{ID: "u992", ProjectID: "hermes--finance", Model: "m", CostUSD: 1000, Source: "workflow_step", RecordedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	f.refused(f.start(), "budget")
	if _, err := f.c.DB.Exec(`DELETE FROM task_llm_usage WHERE id = 'u992'`); err != nil {
		t.Fatal(err)
	}
	if len(f.agent.started) != 0 {
		t.Fatal("a refused preview started a container")
	}

	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	if v := f.ended(); v.State != persistence.WorkflowPreviewCompleted || v.Answer == "" {
		t.Fatalf("view: %+v", v)
	}
	// The result belongs to the request as it was.
	other := *f.request()
	other.RenderedSHA256 = strings.Repeat("0", 64)
	if v := f.previews.View(ctx, other); !v.Gone || v.Answer != "" {
		t.Errorf("a changed request still shows the result: %+v", v)
	}
	// After a day the timer drops it.
	f.previews.mu.Lock()
	run := f.previews.byID[f.req.ID]
	f.previews.mu.Unlock()
	f.previews.forget(run)
	if v := f.previews.View(ctx, *f.request()); !v.Gone || v.Answer != "" {
		t.Errorf("an expired result is shown: %+v", v)
	}
}

// The request's end, however it comes, ends the result; so does the daemon's
// stop, after which nothing starts.
func TestPreview992_EndsWithTheRequestAndTheDaemon(t *testing.T) {
	f := newPreviewFixture992(t, nil)
	f.agent.block = true
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.DB.Exec(`UPDATE agent_approval_requests SET expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`, f.req.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.c.approverDeviceService().Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.previews.wg.Wait()
	if len(f.previews.byID) != 0 {
		t.Error("an expired request keeps its preview")
	}
	f.define("second")
	if err := f.start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f.previews.stopAll()
	f.previews.wait(ctx)
	if v := f.ended(); v.State != persistence.WorkflowPreviewStopped {
		t.Errorf("after the daemon's stop: %+v", v)
	}
	f.approve(f.res)
	f.define("third")
	f.refused(f.start(), "stopping")
}

// A killed daemon's leftovers are removed; nothing else in the directory is.
func TestPreview992_SweepsLeftovers(t *testing.T) {
	c := &Container{Config: &config.Config{}}
	c.Config.Storage.ArtifactsPath = filepath.Join(t.TempDir(), "artifacts")
	root := filepath.Join(filepath.Dir(c.Config.Storage.ArtifactsPath), previewDirName)
	for _, d := range []string{"preview_old", "mine"} {
		if err := os.MkdirAll(filepath.Join(root, d, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c.workflowPreviews()
	left, _ := os.ReadDir(root)
	if len(left) != 1 || left[0].Name() != "mine" {
		t.Fatalf("left: %v", left)
	}
}

type previewRows992 struct {
	persistence.WorkflowPreviewRepository
	row *persistence.WorkflowPreview
	err error
}

func (p previewRows992) Get(context.Context, string) (*persistence.WorkflowPreview, error) {
	if p.row == nil && p.err == nil {
		return nil, persistence.ErrNotFound
	}
	return p.row, p.err
}

// The orphan sweep removes the container of a preview whose daemon died, and
// keeps a running one and one of another daemon.
func TestPreview992_OrphanLookup(t *testing.T) {
	repotest.AssertMiss(t, "WorkflowPreviewRepository.Get", func() (*persistence.WorkflowPreview, error) {
		return previewRows992{}.Get(context.Background(), "missing")
	})
	now := time.Now()
	for name, tc := range map[string]struct {
		rows            previewRows992
		found, terminal bool
	}{
		"running":          {previewRows992{row: &persistence.WorkflowPreview{State: "running", StartedAt: now.Add(-time.Minute)}}, true, false},
		"its daemon died":  {previewRows992{row: &persistence.WorkflowPreview{State: "running", StartedAt: now.Add(-time.Hour)}}, true, true},
		"ended":            {previewRows992{row: &persistence.WorkflowPreview{State: "completed", StartedAt: now, FinishedAt: &now}}, true, true},
		"another daemon's": {previewRows992{}, false, false},
	} {
		got, err := orphanTaskLookup(nil, tc.rows)(context.Background(), "preview_run_1")
		if err != nil || got.Found != tc.found || got.Terminal != tc.terminal {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	if _, err := orphanTaskLookup(nil, previewRows992{err: errors.New("down")})(context.Background(), "preview_run_1"); err == nil {
		t.Error("a failed lookup must be an error: the sweep then keeps the container")
	}
}

type mcp992 struct{ calls int }

func (m *mcp992) Tools(string) []chat.Tool { return nil }
func (m *mcp992) Execute(context.Context, string, string, string) (string, error) {
	m.calls++
	return "ok", nil
}

// Each door records what passed and closes when the run is stopped, although
// the container may still live for a moment.
func TestPreview992_DoorsRecordAndClose(t *testing.T) {
	p := &registry.Project{ID: "p"}
	p.MCP.Servers = []registry.MCPServerConfig{{Name: "mail", URL: "https://mail.example/mcp"}}
	calls := &atomic.Int32{}
	run := &previewRun{w: &workflowPreviews{c: &Container{Config: &config.Config{}}}, capUSD: 1,
		pp: &preparedPreview{Preview: &agentadmin.Preview{}, Project: p, Models: []string{"m"}}}
	inner := &mcp992{}
	door := previewMCP{run: run, inner: inner}
	for range previewReadsShown + 2 {
		if _, err := door.Execute(context.Background(), "p", "mcp__mail__list", `{"q":"`+strings.Repeat("ž", previewArgsShown)+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	if r := run.reads[0]; len(run.reads) != previewReadsShown || run.moreReads != 2 || r.Host != "mail.example" || r.Tool != "mcp__mail__list" ||
		len(r.Args) > previewArgsShown+3 || !strings.HasSuffix(r.Args, "…") {
		t.Fatalf("%d reads, %d more, first %+v", len(run.reads), run.moreReads, r)
	}
	run.stop("decided")
	if _, err := door.Execute(context.Background(), "p", "mcp__mail__list", `{}`); err == nil || inner.calls != previewReadsShown+2 {
		t.Error("the MCP door is open after the stop")
	}
	model := (&previewModel{run: run, inner: model992{calls: calls}}).WithModel("m")
	if _, err := model.CompleteWithToolsStream(context.Background(), nil, nil, nil); err == nil || calls.Load() != 0 {
		t.Error("the model door is open after the stop")
	}
	if _, err := (previewAPI{run: run}).Call(context.Background(), apigateway.Request{Method: "GET"}); err == nil {
		t.Error("the API door is open after the stop")
	}
}
