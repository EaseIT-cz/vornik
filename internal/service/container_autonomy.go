package service

// Autonomy + retention + memory-graph worker wiring extracted
// from container.go as part of the 2026-05-16 service-package
// split. Owns:
//   - startGraphWorker  (KG-extraction worker)
//   - initAutonomy      (autonomous-task manager)
//   - initRetention     (retention sweeper + loop)
//   - runRetentionLoop  + runRetentionOnce

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/autonomy"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/memory/graph"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// initAutonomy starts the autonomous task manager.
// The manager is always created when chat is configured so that /autopilot
// Telegram commands work even before any project has autonomy.enabled=true in YAML.
// startGraphWorker constructs the four-stage KG extraction
// pipeline + the worker that drains chunks where
// needs_graph_extraction = TRUE. Per-stage models pin to cost-
// efficient Bedrock IDs by default; operators can override via
// memory.graph.{extractor,resolver,relationship,validator}_model.
//
// Bedrock model defaults (LLD §4.4a, pricing per
// configs/pricing.yaml as of 2026-05-10):
//
//	extractor    → openai.gpt-oss-20b-1:0   ($0.08 in / $0.20 out per 1M tokens)
//	resolver     → openai.gpt-oss-20b-1:0   (same)
//	validator    → openai.gpt-oss-20b-1:0   (same)
//	relationship → openai.gpt-oss-120b-1:0  ($0.15 in / $0.60 out)
//
// Each model ID gets routed to the bedrock sub-provider via the
// router's openai.* prefix; see configs/vornik.yaml router.routes.
//
// The chat router itself implements chat.Provider; per-stage
// model pinning happens via the Extractor/Resolver/etc.'s Model
// field which the LLM helper applies through ModelOverridable
// at call time.
func (c *Container) startGraphWorker(mgr *memory.Manager) {
	// Resolve per-stage model IDs from config, applying defaults.
	cfg := c.Config.Memory.Graph
	extractorModel := cfg.ExtractorModel
	if extractorModel == "" {
		extractorModel = "openai.gpt-oss-20b-1:0"
	}
	resolverModel := cfg.ResolverModel
	if resolverModel == "" {
		resolverModel = "openai.gpt-oss-20b-1:0"
	}
	validatorModel := cfg.ValidatorModel
	if validatorModel == "" {
		validatorModel = "openai.gpt-oss-20b-1:0"
	}
	relationshipModel := cfg.RelationshipModel
	if relationshipModel == "" {
		relationshipModel = "openai.gpt-oss-120b-1:0"
	}

	entityRepo := c.repos.KnowledgeEntities
	edgeRepo := c.repos.KnowledgeEdges
	mentionRepo := c.repos.EntityMentions
	chunkRepo := c.repos.ChunkGraphExtraction

	// Embedder closure: re-use the memory manager's Embedder so we
	// don't double-pay for endpoint config and so canonical_name
	// vectors come from the same model the chunk vectors came from
	// (must match for SimilarByEmbedding to work).
	embedFn := func(ctx context.Context, projectID string, texts []string) ([][]float32, error) {
		if mgr.Embedder == nil {
			return nil, nil
		}
		return mgr.Embedder.Embed(ctx,
			memory.EmbedScope{ProjectID: projectID, CallSite: memory.EmbedCallSiteKGResolve}, texts)
	}

	extractor := graph.NewExtractor(c.ChatClient, extractorModel)
	// Phase E — KG-extract response cache shares mgr.ResponseCache.
	// Nil-safe when Memory.ResponseCacheEnabled is false; the
	// concrete *memory.responseCacheRepo satisfies graph.ResponseCache
	// via structural typing.
	if mgr.ResponseCache != nil {
		extractor.Cache = mgr.ResponseCache
	}
	pipeline := &graph.Pipeline{
		Extractor: extractor,
		Resolver:  graph.NewResolver(c.ChatClient, resolverModel, entityRepo, embedFn),
		Relations: graph.NewRelationshipExtractor(c.ChatClient, relationshipModel),
		Validator: graph.NewValidator(c.ChatClient, validatorModel),
		Entities:  entityRepo,
		Edges:     edgeRepo,
		Mentions:  mentionRepo,
		Embedder:  embedFn,
	}
	pipeline.SetSpend(c.llmSpend(persistence.TaskLLMUsageSourceKGExtraction, graph.RoleExtractor))

	wcfg := graph.WorkerConfig{
		PollInterval:         time.Duration(cfg.PollIntervalSeconds) * time.Second,
		BatchSize:            cfg.BatchSize,
		MaxParallel:          cfg.MaxParallel,
		GaugeRefreshInterval: time.Duration(cfg.GaugeRefreshSeconds) * time.Second,
	}
	c.graphWorker = graph.NewWorker(
		chunkRepo,
		pipeline,
		c.Logger.With().Str("component", "memory").Str("worker", "kg-extract").Logger(),
		wcfg,
	)
	// GitHub #459: the re-embed round screens Art 18 restrictions first.
	c.graphWorker.SetRestrictionScreen(persistence.NewSQLRestrictionScreen(c.DB))
	c.Logger.Info().
		Str("extractor_model", extractorModel).
		Str("resolver_model", resolverModel).
		Str("relationship_model", relationshipModel).
		Str("validator_model", validatorModel).
		Msg("KG extraction worker constructed")
}

func (c *Container) initAutonomy() {
	if c.ChatClient == nil || c.Registry == nil {
		return
	}
	// A leader-elected singleton (GitHub #894). The standby elector alone is
	// not enough here: the loop's initial evaluation runs before the leader
	// gate is consulted, so a ui node would still tick once per loop start.
	if c.skipNonWorker("autonomy") {
		return
	}

	// Resolve the workspace path using the same logic as the executor so the
	// autonomy manager can check for PROJECT_CONTEXT.md on the host filesystem.
	workspacePath := c.Config.Runtime.ProjectWorkspacePath
	if workspacePath == "" {
		if dataDir := os.Getenv("VORNIK_DATA_DIR"); dataDir != "" {
			workspacePath = filepath.Join(dataDir, "workspaces")
		}
	}

	taskRepo := c.repos.Tasks
	execRepo := c.repos.Executions
	auditRepo := c.repos.ToolAudit
	llmUsageRepo := c.repos.LLMUsage
	evalRepo := c.repos.AutonomyEvaluations

	autonomyOpts := []autonomy.Option{
		autonomy.WithLogger(c.Logger),
		autonomy.WithToolAuditRepository(auditRepo),
		autonomy.WithLLMUsageRepository(llmUsageRepo),
		autonomy.WithBudgetReservationRepository(c.repos.BudgetReservations),
		autonomy.WithSteeringNotifier(c.combinedSteeringNotifier()),
		autonomy.WithEvaluationRepository(evalRepo),
		autonomy.WithRateLimiter(c.rateLimiter),
		// Share the single process-wide backlogfile.Store (round-2 F2)
		// with the HTTP deposit endpoint so backlog-mode ticks and
		// operator deposits serialise on the same per-project locks.
		autonomy.WithBacklogStore(c.BacklogStore),
	}
	if c.Config.Autonomy.DefaultEvaluateTimeout != "" {
		if d, err := time.ParseDuration(c.Config.Autonomy.DefaultEvaluateTimeout); err == nil && d > 0 {
			autonomyOpts = append(autonomyOpts, autonomy.WithDefaultEvaluateTimeout(d))
		} else {
			c.Logger.Warn().
				Str("default_evaluate_timeout", c.Config.Autonomy.DefaultEvaluateTimeout).
				Msg("invalid autonomy.default_evaluate_timeout in config — using compiled default")
		}
	}
	// Budget breaches: the #1115 budget_near_cap event, then Telegram.
	if n := c.budgetNotifier(); n != nil {
		autonomyOpts = append(autonomyOpts, autonomy.WithBudgetNotifier(n))
	}
	if workspacePath != "" {
		autonomyOpts = append(autonomyOpts, autonomy.WithWorkspacePath(workspacePath))
		// Refresh each project's workspace to origin/main before every backlog
		// tick so external contributions (merged PRs) are picked up, preserving
		// local consumption marks. Only meaningful with a workspace configured.
		autonomyOpts = append(autonomyOpts, autonomy.WithGitRefresh(autonomy.ExecGitRefresh))
	}
	if c.pricingTable != nil {
		autonomyOpts = append(autonomyOpts, autonomy.WithPricing(c.pricingTable))
	}
	if globalModel := c.Config.Runtime.AgentLLM.Model; globalModel != "" {
		autonomyOpts = append(autonomyOpts, autonomy.WithDefaultModel(globalModel))
	}
	// 2026.8.0 horizontal-scaling: gate the autonomy tick on the
	// elected leader so two daemons don't double-schedule via
	// create_task. Nil-safe when the lock repo isn't wired
	// (single-process default).
	c.autonomyElector = c.initWorkerElector("autonomy_manager")
	if c.autonomyElector != nil {
		autonomyOpts = append(autonomyOpts, autonomy.WithLeaderGate(c.autonomyElector))
	}

	mgr := autonomy.New(c.ChatClient, c.Registry, taskRepo, execRepo, autonomyOpts...)
	// Constructed only: startAutonomy, called from startWork, bootstraps the
	// elector and starts the loops (GitHub #586: a held start writes no
	// leader lock and ticks nothing).
	c.autonomyManager = mgr
	c.Logger.Debug().Msg("autonomous task manager constructed")

	// Wire into Telegram bot so /autopilot commands work.
	if c.TelegramBot != nil {
		c.TelegramBot.SetAutonomyManager(mgr)
	}
}

// startAutonomy bootstraps the autonomy elector, starts the project loops
// and then the renew loop; startWork is its only caller (GitHub #586).
// The bootstrap comes before Start so a loop's first evaluation reads an
// authoritative leader bit (GitHub #903: before, a due-at-restart evaluation
// was refused by the epoch fence after it had made its LLM call). A standby
// elector (run_workers: false) stays "not leader".
func (c *Container) startAutonomy(ctx context.Context) {
	if c.autonomyManager == nil {
		return
	}
	if c.autonomyElector != nil {
		c.autonomyElector.BootstrapAcquire(ctx)
	}
	c.autonomyManager.Start()
	if c.autonomyElector != nil {
		go c.autonomyElector.Run(ctx)
	}
	if active := c.autonomyManager.ActiveLoops(); active > 0 {
		c.Logger.Info().Int("active_loops", active).Msg("autonomous task manager started")
	}
}

// initRetention plans the background retention sweeper. With
// retention.enabled it iterates projects on each tick and prunes data older
// than the resolved windows; without it, it runs only the fixed-grace
// sweeps (SweepHousekeeping, GitHub #1148), which are security bounds and
// housekeeping rather than data-retention policy.
// Touches project_memory_chunks only when MemoryChunksDays > 0 (operator
// opt-in escape hatch on top of per-class TTL).
func (c *Container) initRetention() {
	cfg := c.Config.Retention
	// A leader-elected singleton (GitHub #894): only a worker node sweeps,
	// and only a worker node's drain waits for the sweep (retentionDone).
	if c.skipNonWorker("retention") {
		return
	}
	interval, err := time.ParseDuration(cfg.Interval)
	if err != nil || interval <= 0 {
		interval = 6 * time.Hour
	}
	sweeper := retention.New(c.DB, c.Logger.With().Str("component", "retention").Logger())

	// tool_audit_log six-month floor (AI Act Art 26(6)); a configuration that
	// asks for less is reported once here, not on every tick.
	toolAuditFloor, floorWarning := retention.ResolveToolAuditFloor(cfg.ToolAuditFloorDays, cfg.ToolAuditFloorOverride, cfg.ToolAuditFloorOverrideBasis)
	if floorWarning != "" {
		c.Logger.Warn().Int("tool_audit_floor_days", toolAuditFloor).Msg(floorWarning)
	}

	defaults := retention.DefaultsFromConfig(cfg, toolAuditFloor, c.Config.Storage.ArtifactsPath)

	// retentionDone exists from construction: the retention_sweeper
	// readiness check captures it when the HTTP server is built. The loop
	// that closes it starts in startWork (GitHub #586).
	c.retentionDone = make(chan struct{})

	// Leader-gate the sweep so multi-replica deployments only
	// prune once per interval globally instead of once per
	// replica. Nil elector (SQLite branch) preserves the
	// single-process behaviour. See
	// https://docs.vornik.io §3
	// Slice 1.
	c.retentionElector = c.initWorkerElector("retention_sweeper")
	c.retentionPlan = &retentionPlan{sweeper: sweeper, defaults: defaults, interval: interval, housekeepingOnly: !cfg.Enabled}
}

// retentionPlan is the sweeper initRetention constructs and startRetention
// starts (GitHub #586).
type retentionPlan struct {
	sweeper  *retention.Sweeper
	defaults retention.Policy
	interval time.Duration
	// housekeepingOnly: retention.enabled is off, so only the fixed-grace
	// sweeps run (GitHub #1148).
	housekeepingOnly bool
}

// startRetention starts the constructed sweeper and its elector; startWork
// is its only caller (GitHub #586).
func (c *Container) startRetention() {
	p := c.retentionPlan
	if p == nil || c.retentionCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.retentionCancel = cancel
	if c.retentionElector != nil {
		c.retentionElector.BootstrapAcquire(ctx)
		go c.retentionElector.Run(ctx)
	}
	go func() {
		defer close(c.retentionDone)
		c.runRetentionLoop(ctx, p)
	}()
	c.Logger.Info().Dur("interval", p.interval).Bool("housekeeping_only", p.housekeepingOnly).Msg("retention sweeper started")
}

// runRetentionLoop runs the sweeper on the configured interval until ctx is
// cancelled. Iterates every project in the registry on each tick.
//
// Leader-gated: in a multi-instance deployment c.retentionElector
// holds the row in daemon_leader_locks; non-leaders skip the tick.
// Nil elector (single-process / SQLite branch) runs every tick.
func (c *Container) runRetentionLoop(ctx context.Context, p *retentionPlan) {
	// Initial delay so the first sweep doesn't race with startup recovery.
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if c.retentionElector == nil || c.retentionElector.IsLeader() {
				if p.housekeepingOnly {
					c.runHousekeepingOnce(ctx, p.sweeper)
				} else {
					c.runRetentionOnce(ctx, p.sweeper, p.defaults)
				}
			}
			timer.Reset(p.interval)
		}
	}
}

// runHousekeepingOnce runs the fixed-grace sweeps alone: retention.enabled
// is off (GitHub #1148).
func (c *Container) runHousekeepingOnce(ctx context.Context, sweeper *retention.Sweeper) {
	g, err := sweeper.SweepHousekeeping(ctx)
	if err != nil {
		c.Logger.Warn().Err(err).Msg("retention housekeeping sweep partially failed")
	}
	if n := g.UISessions + g.APIKeys + g.LinkCodes + g.OAuthCodes + g.OAuthDeviceCodes + g.OAuthTokens + g.OAuthClients + g.OAuthRevokedFamilies + g.A2APushConfigs + g.CompanionEvents; n > 0 {
		c.Logger.Info().
			Int("ui_sessions", g.UISessions).Int("api_keys", g.APIKeys).Int("link_codes", g.LinkCodes).
			Int("oauth", g.OAuthCodes+g.OAuthDeviceCodes+g.OAuthTokens+g.OAuthClients+g.OAuthRevokedFamilies).
			Int("a2a_push_configs", g.A2APushConfigs).Int("companion_events", g.CompanionEvents).
			Msg("retention housekeeping sweep pruned rows")
	}
}

func (c *Container) runRetentionOnce(ctx context.Context, sweeper *retention.Sweeper, defaults retention.Policy) {
	// Global (non-project-scoped) tables run once per cycle BEFORE the
	// per-project loop. ResponseCacheDays / EmbeddingCacheDays both default to
	// 0, which SKIPS those sweeps; operators opt in via
	// retention.response_cache_days / embedding_cache_days (recommended: 30 on
	// deployments where the tables grow large).
	//
	// ExecutionRatingsDays is the opposite: 0 means the compiled 400-day
	// default, not "keep forever". A named struct rather than three positional
	// ints, so that difference is visible here rather than only in the sweeper.
	globalPolicy, dumpPolicy := retention.GlobalFromConfig(c.Config.Retention)
	g, err := sweeper.SweepGlobal(ctx, globalPolicy)
	if err != nil {
		c.Logger.Warn().Err(err).Msg("retention global sweep partially failed")
	} else if g.ResponseCache > 0 || g.EmbeddingCache > 0 || g.ExecutionRatings > 0 {
		c.Logger.Info().
			Int("response_cache", g.ResponseCache).
			Int("execution_ratings", g.ExecutionRatings).
			Int("embedding_cache", g.EmbeddingCache).
			Msg("retention global sweep pruned rows")
	}
	c.logDerivedCopySweep(g, dumpPolicy)

	if c.Registry == nil {
		return
	}
	projects := c.Registry.ListProjects()
	for _, p := range projects {
		if p == nil {
			continue
		}
		policy := retention.Resolve(p.ID, retention.ProjectOverrides(p.Retention), defaults)

		counts, err := sweeper.Sweep(ctx, policy)
		c.fileMemoryRetentionRequests(ctx, sweeper, p)
		if err != nil {
			c.Logger.Warn().Err(err).Str("project", p.ID).Msg("retention sweep partially failed")
		}
		if counts.TaskLLMUsage+counts.ToolAudit+counts.AgentAdminRefusals+counts.Tasks+counts.Executions+counts.Artifacts+counts.TaskMessages+counts.MemoryChunks+counts.MemoryExpired+counts.MemoryIngestAudit+counts.MemoryPolicyEvalAllow+counts.MemoryPolicyEvalBlock > 0 {
			c.Logger.Info().
				Str("project", p.ID).
				Int("llm_usage", counts.TaskLLMUsage).
				Int("tool_audit", counts.ToolAudit).
				Int("agent_admin_refusals", counts.AgentAdminRefusals).
				Int("tasks", counts.Tasks).
				Int("executions", counts.Executions).
				Int("artifacts", counts.Artifacts).
				Int("artifact_files", counts.ArtifactFiles).
				Int("task_messages", counts.TaskMessages).
				Int("memory_chunks", counts.MemoryChunks).
				Int("memory_expired", counts.MemoryExpired).
				Int("memory_ingest_audit", counts.MemoryIngestAudit).
				Int("memory_policy_eval_allow", counts.MemoryPolicyEvalAllow).
				Int("memory_policy_eval_block", counts.MemoryPolicyEvalBlock).
				Msg("retention sweep pruned rows")
		}
	}
}
