package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
	"vornik.io/vornik/internal/spawn"
	"vornik.io/vornik/internal/storage"
	"vornik.io/vornik/internal/taskkeys"
)

// A workflow preview: one run of a define_workflow change that waits for
// approval, on the person's data, that leaves nothing behind (GitHub #992).
//
// The suppression is an allow-list. The run gets its own database, its own
// executor and its own API server, each built here with only what a preview may
// use, so an effect added to the daemon later is absent from a preview until
// someone adds it to this file. What does last: one agent_workflow_previews
// row, one usage row per model call, one revoked key hash.
// see LLD § https://docs.vornik.io, "Correction 2026-12-25 (#992)"

const (
	previewDirName    = "vornik-previews"
	previewResultKept = 24 * time.Hour
	previewStopWait   = 45 * time.Second
)

// workflowPreviews holds the previews of this process, by request ID.
type workflowPreviews struct {
	c *Container
	// runtime starts the containers; nil means the daemon's own. A test seam.
	runtime executor.RuntimeManager
	// deadline is how long a run may take; a test shortens it.
	deadline time.Duration

	mu     sync.Mutex
	byID   map[string]*previewRun
	closed bool
	wg     sync.WaitGroup
}

// workflowPreviews returns the one set of previews of this daemon.
func (c *Container) workflowPreviews() *workflowPreviews {
	c.previewsOnce.Do(func() {
		c.previews = &workflowPreviews{c: c, deadline: config.PreviewDeadline, byID: map[string]*previewRun{}}
		c.previews.sweep()
	})
	return c.previews
}

func previewRefused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", approverdevice.ErrPreviewRefused, fmt.Sprintf(format, args...))
}

// preparedPreview is a request that may be previewed now.
type preparedPreview struct {
	*agentadmin.Preview
	Project      *registry.Project
	Swarm        *registry.Swarm
	Models       []string // resolved: never ""
	Destinations []string
}

// prepare renders the request's change again on the state of now and checks
// everything a start needs. known is false when the request is no workflow
// definition at all; a refusal is an ErrPreviewRefused.
func (w *workflowPreviews) prepare(ctx context.Context, r persistence.AgentApprovalRequestRow) (pp *preparedPreview, known bool, err error) {
	var pl approvalPayload
	var doc struct {
		Verb  string          `json:"verb"`
		Input json.RawMessage `json:"input"`
	}
	if r.Kind != persistence.ApprovalKindWideningChange || json.Unmarshal(r.Rendered, &pl) != nil ||
		json.Unmarshal(pl.Change, &doc) != nil || doc.Verb != agentadmin.VerbDefineWorkflow {
		return nil, false, nil
	}
	c := w.c
	switch {
	case c.executorConfig == nil || (w.runtime == nil && c.runtimeManager == nil) || c.ChatClient == nil || c.repos.WorkflowPreviews == nil:
		return nil, true, previewRefused("this Vornik does not run agents itself")
	case !c.Config.API.AuthEnabled:
		// Without keys the daemon cannot tell a preview's container from any
		// other caller, so it could not confine one.
		return nil, true, previewRefused("it needs api.auth_enabled, which is off")
	}
	s := c.agentAdmin()
	if s == nil {
		return nil, true, previewRefused("agent administration is not available")
	}
	pv, why, err := s.previewOf(ctx, r, pl, doc.Input)
	if err != nil {
		return nil, true, err
	}
	if why != "" {
		return nil, true, previewRefused("%s", why)
	}
	pp = &preparedPreview{Preview: pv, Project: c.Registry.GetProject(pv.ProjectID)}
	if pp.Project != nil {
		pp.Swarm = c.Registry.GetSwarm(pp.Project.SwarmID)
	}
	if pp.Project == nil || pp.Swarm == nil {
		return nil, true, previewRefused("the project is not loaded")
	}
	sig, err := agentadmin.SignatureOf(pp.Project, pp.Swarm, pv.Workflow)
	if err != nil {
		return nil, true, err
	}
	if err := matchReach(sig, pv.ReachHash); err != nil {
		return nil, true, err
	}
	if why := c.missingCredential(ctx, pp.Project, sig); why != "" {
		return nil, true, previewRefused("%s", why)
	}
	for _, m := range pv.Models {
		if m == "" {
			m = c.executorConfig.AgentLLMEnv["VORNIK_LLM_MODEL"]
		}
		if m == "" {
			return nil, true, previewRefused("no model is configured for its roles")
		}
		if !slices.Contains(pp.Models, m) {
			pp.Models = append(pp.Models, m)
		}
		rt, ok := c.modelRoute(m)
		dest := "the configured model service"
		if d, why := agentadmin.DestinationOf(rt, ok); why == "" {
			dest = d.String()
		}
		if !slices.Contains(pp.Destinations, dest) {
			pp.Destinations = append(pp.Destinations, dest)
		}
	}
	slices.Sort(pp.Destinations)
	return pp, true, nil
}

func matchReach(sig agentadmin.ReachSignature, want string) error {
	if sig.Hash() != want {
		return previewRefused("what it may reach changed since your assistant asked")
	}
	return nil
}

// previewOf is agentadmin's preview of the request's change, refused when the
// change now renders to another workflow or another reach than the ones filed.
func (s *agentAdminService) previewOf(ctx context.Context, r persistence.AgentApprovalRequestRow, pl approvalPayload, input json.RawMessage) (*agentadmin.Preview, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadStateExcluding(ctx, r.Namespace, agentns.ID(r.Namespace, "home"), r.ID)
	if err != nil {
		return nil, "", err
	}
	pv, why, err := s.rend().PreviewOf(st, input)
	if err != nil || why != "" {
		return nil, why, err
	}
	p, err := s.proposals.GetByID(ctx, pl.ProposalID)
	if err != nil {
		return nil, "", err
	}
	filed, err := s.changeOf(p)
	if err != nil {
		return nil, "", err
	}
	const changed = "the project changed since your assistant asked"
	if pl.Grant.Workflows[pv.Workflow.ID] != pv.ReachHash || len(filed.Ops) != len(pv.Change.Ops) {
		return nil, changed, nil
	}
	for i, op := range filed.Ops {
		if op.Path != pv.Change.Ops[i].Path || !bytes.Equal([]byte(op.Content), []byte(pv.Change.Ops[i].Content)) {
			return nil, changed, nil
		}
	}
	return pv, "", nil
}

// Start implements approverdevice.PreviewPages.
func (w *workflowPreviews) Start(ctx context.Context, r persistence.AgentApprovalRequestRow, deviceID string) error {
	cfg := w.c.Config.AgentAdmin
	if !cfg.PreviewsOn() {
		return previewRefused("previews are turned off here")
	}
	pp, known, err := w.prepare(ctx, r)
	if err != nil {
		return err
	}
	if !known {
		return previewRefused("this request is not a workflow")
	}
	d, err := budget.Check(ctx, w.c.repos.LLMUsage, pp.Project, time.Now())
	if err != nil {
		return err
	}
	if d.Blocked {
		return previewRefused("the project's budget is used up (%s)", d.Reason)
	}
	run := &previewRun{w: w, pp: pp, capUSD: cfg.EffectivePreviewUSD(), requestID: r.ID, sha256: r.RenderedSHA256,
		id: persistence.PreviewTaskIDPrefix + persistence.GenerateID("run"), startedAt: time.Now().UTC(), state: persistence.WorkflowPreviewRunning}
	err = w.c.repos.WorkflowPreviews.Start(ctx, persistence.WorkflowPreview{
		ID: run.id, RequestID: r.ID, RenderedSHA256: r.RenderedSHA256, Namespace: r.Namespace, ProjectID: pp.ProjectID,
		WorkflowID: pp.Workflow.ID, DeviceID: deviceID, StartedAt: run.startedAt,
	}, cfg.EffectivePreviewsPerDay())
	switch {
	case errors.Is(err, persistence.ErrWorkflowPreviewExists):
		return previewRefused("this request already had its preview")
	case errors.Is(err, persistence.ErrWorkflowPreviewRunning):
		return previewRefused("another preview is running; wait for it to end")
	case errors.Is(err, persistence.ErrWorkflowPreviewLimit):
		return previewRefused("all %d previews of the last 24 hours are used", cfg.EffectivePreviewsPerDay())
	case err != nil:
		return err
	}
	runCtx, cancelCause := context.WithCancelCause(context.Background())
	run.expire = func() { cancelCause(errPreviewDeadline) }
	timer := time.AfterFunc(w.deadline, run.expire)
	cancel := func() {
		timer.Stop()
		cancelCause(nil)
	}
	run.cancel = func(why string) {
		run.stop(why)
		cancel()
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		cancel()
		w.finish(run, persistence.WorkflowPreviewStopped)
		return previewRefused("Vornik is stopping")
	}
	w.byID[r.ID] = run
	w.wg.Add(1)
	w.mu.Unlock()
	time.AfterFunc(previewResultKept, func() { w.forget(run) })
	go func() {
		defer w.wg.Done()
		defer cancel()
		w.finish(run, run.do(runCtx))
	}()
	// The request may have been decided between the page's read and here; its
	// observer found no run to stop.
	if now, err := w.c.repos.ApproverDevices.GetRequest(ctx, r.ID); err != nil || now.Status != persistence.ApprovalPending {
		w.requestEnded(ctx, r, "")
	}
	return nil
}

func (w *workflowPreviews) finish(run *previewRun, state string) {
	run.mu.Lock()
	if run.why != "" && state != persistence.WorkflowPreviewCompleted {
		state = persistence.WorkflowPreviewStopped
	}
	run.state = state
	cost := run.costUSD
	run.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.c.repos.WorkflowPreviews.Finish(ctx, run.id, state, cost, time.Now().UTC()); err != nil {
		w.c.Logger.Warn().Err(err).Str("preview_id", run.id).Msg("workflow preview: its end was not recorded")
	}
	w.c.Logger.Info().Str("preview_id", run.id).Str("workflow", run.pp.Workflow.ID).Str("state", state).
		Float64("cost_usd", cost).Msg("workflow preview ended")
}

func (w *workflowPreviews) forget(run *previewRun) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.byID[run.requestID] == run {
		delete(w.byID, run.requestID)
	}
}

// requestEnded stops the request's preview and drops its result: the request
// was decided, withdrawn or expired.
func (w *workflowPreviews) requestEnded(_ context.Context, r persistence.AgentApprovalRequestRow, _ string) {
	w.mu.Lock()
	run := w.byID[r.ID]
	delete(w.byID, r.ID)
	w.mu.Unlock()
	if run != nil {
		run.cancel("the request was decided or ended")
	}
}

// handler is a running preview's API, for the auth middleware.
func (w *workflowPreviews) handler(taskID string) http.Handler {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, run := range w.byID {
		if run.id == taskID {
			run.mu.Lock()
			defer run.mu.Unlock()
			if run.api == nil || run.why != "" {
				return nil
			}
			return run.api
		}
	}
	return nil
}

// stopAll ends every run and refuses new ones: the daemon is stopping. wait
// returns when they have ended.
func (w *workflowPreviews) stopAll() {
	w.mu.Lock()
	w.closed = true
	for _, run := range w.byID {
		run.cancel("Vornik stopped")
	}
	w.mu.Unlock()
}

func (w *workflowPreviews) wait(ctx context.Context) {
	done := make(chan struct{})
	go func() { w.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// View implements approverdevice.PreviewPages.
func (w *workflowPreviews) View(ctx context.Context, r persistence.AgentApprovalRequestRow) *approverdevice.PreviewView {
	cfg := w.c.Config.AgentAdmin
	if !cfg.PreviewsOn() || w.c.repos.WorkflowPreviews == nil || r.Kind != persistence.ApprovalKindWideningChange {
		return nil
	}
	row, err := w.c.repos.WorkflowPreviews.GetByRequest(ctx, r.ID)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		w.c.Logger.Warn().Err(err).Msg("workflow preview: the record could not be read")
		return &approverdevice.PreviewView{Unavailable: "its record could not be read"}
	}
	if row != nil {
		w.mu.Lock()
		run := w.byID[r.ID]
		w.mu.Unlock()
		// A result belongs to the exact request it ran for.
		if run == nil || run.sha256 != r.RenderedSHA256 || row.RenderedSHA256 != r.RenderedSHA256 {
			return &approverdevice.PreviewView{Gone: true, State: endedState(row.State)}
		}
		return run.view()
	}
	pp, known, err := w.prepare(ctx, r)
	switch {
	case !known:
		return nil
	case errors.Is(err, approverdevice.ErrPreviewRefused):
		return &approverdevice.PreviewView{Unavailable: strings.TrimPrefix(err.Error(), approverdevice.ErrPreviewRefused.Error()+": ")}
	case err != nil:
		w.c.Logger.Warn().Err(err).Str("request_id", r.ID).Msg("workflow preview: could not be prepared")
		return &approverdevice.PreviewView{Unavailable: "it could not be prepared"}
	}
	return &approverdevice.PreviewView{Offer: true, Destinations: pp.Destinations,
		CapUSD: fmt.Sprintf("%.2f", cfg.EffectivePreviewUSD()), Minutes: int(config.PreviewDeadline.Minutes())}
}

// endedState is a record's state for a run this process does not hold: one that
// still says running belonged to a daemon that stopped.
func endedState(state string) string {
	if state == persistence.WorkflowPreviewRunning {
		return persistence.WorkflowPreviewStopped
	}
	return state
}

// previewRoot is the directory of all previews' scratch data, beside the
// artifact store and so outside a backup of it.
func (w *workflowPreviews) root() (string, error) {
	store := ""
	if w.c.Config != nil {
		store = strings.TrimSpace(w.c.Config.Storage.ArtifactsPath)
	}
	if store == "" {
		return "", errors.New("storage.artifacts_path is not set")
	}
	abs, err := filepath.Abs(store)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(abs), previewDirName), nil
}

// sweep removes what a killed daemon left of its previews: a run's own cleanup
// did not happen. Call it before the first start.
func (w *workflowPreviews) sweep() {
	root, err := w.root()
	if err != nil {
		return
	}
	left, _ := filepath.Glob(filepath.Join(root, persistence.PreviewTaskIDPrefix+"*"))
	for _, dir := range left {
		if err := os.RemoveAll(dir); err != nil {
			w.c.Logger.Warn().Err(err).Str("dir", dir).Msg("workflow preview: a leftover directory could not be removed")
		}
	}
}

var errPreviewDeadline = errors.New("the preview's time is up")

// previewRun is one run and, after it, its result. Nothing of it is stored.
type previewRun struct {
	w                     *workflowPreviews
	pp                    *preparedPreview
	id, requestID, sha256 string
	capUSD                float64
	startedAt             time.Time
	cancel                func(why string)
	expire                func() // the time is up

	mu        sync.Mutex
	api       http.Handler
	state     string
	why       string // why it was stopped, "" when it was not
	costUSD   float64
	reads     []approverdevice.PreviewRead
	moreReads int
	steps     []approverdevice.PreviewStep
	answer    string
	noAnswer  string
	proposals []approverdevice.PreviewProposal
}

func (p *previewRun) stop(why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.why == "" {
		p.why = why
	}
}

// do runs the preview to its end and returns its state. The scratch directory
// is gone when it returns.
func (p *previewRun) do(ctx context.Context) (state string) {
	// Whatever step the deadline met, the page names it (found by CI run
	// 51738866150, where it passed before the run had its database).
	runCtx := ctx
	defer func() {
		if errors.Is(context.Cause(runCtx), errPreviewDeadline) {
			p.stop(fmt.Sprintf("it was not done after %s", p.w.deadline))
		}
	}()
	c := p.w.c
	fail := func(what string, err error) string {
		c.Logger.Warn().Err(err).Str("preview_id", p.id).Msg("workflow preview: " + what)
		p.mu.Lock()
		p.noAnswer = "it could not run"
		p.mu.Unlock()
		return persistence.WorkflowPreviewFailed
	}
	root, err := p.w.root()
	if err != nil {
		return fail("no scratch directory", err)
	}
	dir := filepath.Join(root, p.id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail("no scratch directory", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			c.Logger.Error().Err(err).Str("dir", dir).Msg("workflow preview: its scratch directory could not be removed")
		}
	}()
	// Git may run under the scratch workspaces (process-spawn law).
	if err := spawn.RegisterWorkspaceRoot(root); err != nil {
		return fail("the scratch directory was refused", err)
	}
	store, err := storage.Open(ctx, config.DatabaseConfig{Driver: "sqlite", Path: filepath.Join(dir, "preview.db")})
	if err != nil {
		return fail("no scratch database", err)
	}
	defer func() { _ = store.Close() }()

	wf := *p.pp.Workflow
	if d, err := time.ParseDuration(wf.MaxWallClock); err != nil || d <= 0 || d > p.w.deadline {
		wf.MaxWallClock = p.w.deadline.String()
	}
	reg := registry.Fixed(p.pp.Project, p.pp.Swarm, &wf)
	files, err := artifacts.New(artifacts.WithBasePath(filepath.Join(dir, "artifacts")), artifacts.WithRepository(store.Repos.Artifacts))
	if err != nil {
		return fail("no scratch artifact store", err)
	}
	payload, err := api.BrokerTaskPayload(&wf, p.pp.Inputs)
	if err != nil {
		return fail("its inputs were refused", err)
	}
	now := time.Now().UTC()
	task := &persistence.Task{ID: p.id, ProjectID: p.pp.ProjectID, WorkflowID: &wf.ID, CreationSource: persistence.TaskCreationSourcePreview, GoalOrigin: persistence.TaskGoalOriginBroker,
		Status: persistence.TaskStatusLeased, Priority: 50, Payload: payload, Attempt: 1, MaxAttempts: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.Repos.Tasks.Create(ctx, task); err != nil {
		return fail("no scratch task", err)
	}
	server := p.server(store.Repos, reg)
	p.mu.Lock()
	p.api = server.PreviewRoutes()
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.api = nil
		p.mu.Unlock()
	}()

	e := p.executor(store.Repos, reg, files, dir)
	if err := e.ExecuteWithContext(ctx, task.ID); err != nil {
		return fail("it did not start", err)
	}
	p.wait(ctx, e, task.ID)

	// The run is over; its own database is read whatever stopped it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.collect(ctx, store.Repos, server, task, &wf)
}

// wait returns when the execution ended, or was ended because ctx did.
func (p *previewRun) wait(ctx context.Context, e *executor.Executor, taskID string) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil && e.IsExecuting(taskID) {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	if e.IsExecuting(taskID) {
		_ = e.Cancel(taskID)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), previewStopWait)
	defer cancel()
	if err := e.Stop(stopCtx); err != nil {
		p.w.c.Logger.Warn().Err(err).Str("preview_id", p.id).Msg("workflow preview: its executor did not stop in time")
	}
}

// executor is the run's own: what is not given here, a preview does not do.
func (p *previewRun) executor(repos *storage.Repositories, reg *registry.Registry, files *artifacts.Store, dir string) *executor.Executor {
	c := p.w.c
	live := c.executorConfig
	env := map[string]string{}
	for k, v := range live.AgentLLMEnv {
		if strings.HasPrefix(k, "VORNIK_LLM_") || k == "VORNIK_TOOL_RESULT_MAX_BYTES" {
			env[k] = v
		}
	}
	// Every call goes to the daemon with the preview's own key: never to a
	// provider, and never with the configured credential.
	callback := strings.TrimRight(config.AgentCallbackURL(c.Config.Server.Address), "/")
	env["VORNIK_LLM_ENDPOINT"], env["VORNIK_API_URL"] = callback+"/api/v1", callback
	env["VORNIK_LLM_API_KEY"], env["VORNIK_API_KEY"] = "", ""
	cfg := &executor.Config{
		PreviewOnly:           true,
		DefaultTimeout:        live.DefaultTimeout,
		DefaultMaxWallClock:   p.w.deadline,
		RuntimeImage:          live.RuntimeImage,
		AgentLLMEnv:           env,
		ManagedModelCatalogue: live.ManagedModelCatalogue,
		ModelLimits:           live.ModelLimits,
		LogLevel:              live.LogLevel,
		ToolBudget:            live.ToolBudget,
		StepSpeedFactor:       live.StepSpeedFactor,
		ArtifactStoragePath:   filepath.Join(dir, "artifacts"),
		ProjectWorkspacePath:  filepath.Join(dir, "workspaces"),
	}
	opts := []executor.Option{
		executor.WithArtifactStore(files),
		executor.WithWorkflowResolver(reg),
		executor.WithStepOutcomeRepository(repos.StepOutcomes),
		executor.WithBrokerActions(repos.BrokerActions),
		// The one repository of the daemon it holds: the container's key.
		executor.WithAPIKeyMinter(taskkeys.New(c.repos.APIKeys)),
		executor.WithPricing(c.pricingTable),
		executor.WithLogger(c.Logger.With().Str("component", "preview").Logger()),
	}
	if c.secretsDetector != nil {
		opts = append(opts, executor.WithSecrets(c.secretsDetector, c.secretsActions))
	}
	if scan := c.egressScanner(); scan != nil {
		opts = append(opts, executor.WithEgressScan(scan.Detector, nil))
	}
	var rt executor.RuntimeManager = c.runtimeManager
	if p.w.runtime != nil {
		rt = p.w.runtime
	}
	e := executor.NewWithOptions(rt, repos.Executions, repos.Artifacts, repos.Tasks, cfg, opts...)
	want := p.pp.ReachHash
	e.SetReachVerifier(func(_ context.Context, project *registry.Project, sw *registry.Swarm, wf *registry.Workflow) error {
		sig, err := agentadmin.SignatureOf(project, sw, wf)
		if err != nil {
			return err
		}
		return matchReach(sig, want)
	})
	e.SetModelReachVerifier(c.verifyAgentModel)
	return e
}

// server is the run's own API: api.Server.PreviewRoutes says which routes, and
// what is not given here has nowhere to go.
func (p *previewRun) server(repos *storage.Repositories, reg *registry.Registry) *api.Server {
	c := p.w.c
	var egress *api.EgressScan // without one every agent tool call is refused
	if scan := c.egressScanner(); scan != nil {
		egress = &api.EgressScan{Detector: scan.Detector, Policy: scan.Policy}
	}
	opts := []api.ServerOption{
		api.WithLogger(c.Logger.With().Str("component", "preview").Logger()),
		api.WithTaskRepository(repos.Tasks),
		api.WithExecutionRepository(repos.Executions),
		api.WithArtifactRepository(repos.Artifacts),
		api.WithToolAuditRepository(repos.ToolAudit),
		api.WithProjectRegistry(reg),
		api.WithAgentGrants(c.repos.AgentGrants), // read only: the approvals the tool gate checks
		api.WithAgentAPIClients(p.apiClient),
		api.WithEgressScan(egress),
		api.WithChatProvider(&previewModel{run: p, inner: c.ChatClient}),
		api.WithModelsCheckedByProvider(),
	}
	if c.mcpManager != nil {
		opts = append(opts, api.WithMCPExecutor(previewMCP{run: p, inner: &api.ComposedMCPExecutor{External: c.mcpManager, Egress: egress}}))
	}
	return api.NewServer(opts...)
}

const previewShownBytes = 32 << 10

// shown is text for the page: secrets scrubbed, and cut.
func (p *previewRun) shown(text string) string {
	out, _ := report.ScrubLines(text, p.w.c.taskTextScrubber())
	if len(out) > previewShownBytes {
		out = strings.ToValidUTF8(out[:previewShownBytes], "") + "\n(cut here)"
	}
	return out
}

func (p *previewRun) shownJSON(v any) string {
	raw, ok := v.([]byte)
	if !ok {
		raw, _ = json.Marshal(v)
	}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return p.shown(string(raw))
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc)
	return p.shown(strings.TrimSpace(buf.String()))
}

// collect reads the result out of the scratch database.
func (p *previewRun) collect(ctx context.Context, repos *storage.Repositories, server *api.Server, task *persistence.Task, wf *registry.Workflow) string {
	state := persistence.WorkflowPreviewFailed
	if ex, err := repos.Executions.GetByTaskID(ctx, task.ID); err == nil && ex != nil && ex.Status == persistence.ExecutionStatusCompleted {
		state = persistence.WorkflowPreviewCompleted
	}
	var steps []approverdevice.PreviewStep
	outcomes, err := repos.StepOutcomes.List(ctx, persistence.ExecutionStepOutcomeFilter{TaskID: &task.ID})
	if err != nil {
		p.w.c.Logger.Warn().Err(err).Str("preview_id", p.id).Msg("workflow preview: its steps could not be read")
	}
	for _, o := range slices.Backward(outcomes) { // newest first
		steps = append(steps, approverdevice.PreviewStep{Name: o.StepID, Role: o.Role, Outcome: strings.ReplaceAll(o.Outcome, "_", " ")})
	}
	answer, noAnswer := "", "it did not finish"
	var proposals []approverdevice.PreviewProposal
	if state == persistence.WorkflowPreviewCompleted {
		var doc any
		if doc, noAnswer = server.PreviewAnswer(ctx, task, wf); noAnswer == "" {
			answer = p.shownJSON(doc)
		}
		rows, err := repos.BrokerActions.ListByTask(ctx, task.ID)
		if err != nil {
			p.w.c.Logger.Warn().Err(err).Str("preview_id", p.id).Msg("workflow preview: its proposals could not be read")
		}
		for _, a := range rows {
			proposals = append(proposals, approverdevice.PreviewProposal{Action: a.ActionKind, Args: p.shownJSON(a.ArgsJSON), Status: strings.ReplaceAll(a.Status, "_", " ")})
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps, p.answer, p.noAnswer, p.proposals = steps, answer, strings.ReplaceAll(noAnswer, "_", " "), proposals
	return state
}

func (p *previewRun) view() *approverdevice.PreviewView {
	p.mu.Lock()
	defer p.mu.Unlock()
	started := p.startedAt
	return &approverdevice.PreviewView{State: p.state, Why: p.why, StartedAt: &started, CostUSD: fmt.Sprintf("%.2f", p.costUSD),
		Inputs: p.shownJSON([]byte(p.pp.Inputs)), Steps: p.steps, Reads: slices.Clone(p.reads), MoreReads: p.moreReads,
		Answer: p.answer, NoAnswer: p.noAnswer, Proposals: p.proposals}
}
