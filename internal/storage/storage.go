// Package storage owns the database backend dispatch + repository
// factory for the daemon. Today the only registered driver is
// "postgres"; the "sqlite" branch lands in phase 2 of the storage
// abstraction work (https://docs.vornik.io).
//
// Two entry points:
//
//   - Open(ctx, cfg) returns a Backend that owns the connection
//     lifecycle (Close, Migrate, IsReady). The Backend keeps a
//     *postgres.DB pointer for legacy callers that still issue raw
//     SQL directly (state-collectors in container_observability.go).
//
//   - Build(dbtx) constructs a Repositories struct populated with
//     all backend-agnostic repository interfaces the daemon depends
//     on, sharing one DBTX. Container code rebuilds Repositories
//     after metrics come online so every repo picks up the
//     instrumented DBTX.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// Repositories is the full set of backend-agnostic repository
// interfaces the daemon depends on, constructed from a single
// persistence.DBTX. Each field carries the persistence-package
// interface type so callers stay decoupled from the underlying
// driver.
type Repositories struct {
	Tasks      persistence.TaskRepository
	Executions persistence.ExecutionRepository
	Artifacts  persistence.ArtifactRepository
	Watchers   persistence.TaskWatcherRepository
	ToolAudit  persistence.ToolAuditRepository
	// ExecutionToolGrants stores per-execution tool grants — the lead narrowing which
	// MCP tools a step is advertised (registry design §10.1-§10.4). Append-only.
	ExecutionToolGrants persistence.ExecutionToolGrantRepository
	// ExecutionQualityScores is the one-row-per-terminal-execution quality
	// ledger and completeness scan used by the production publisher.
	ExecutionQualityScores persistence.ExecutionQualityScoreRepository
	RecoveryEvents         persistence.RecoveryEventRepository
	Skills                 persistence.SkillRepository
	ExecInjectedSkills     persistence.ExecutionInjectedSkillRepository
	InstinctRatingRollup   persistence.InstinctRatingRollupRepository
	ForgeCIOutcomes        persistence.ForgeCIOutcomeRepository
	ExecutionRatings       persistence.ExecutionRatingRepository
	// VerificationEvidence reads the stored verdicts on task results for the
	// verification_sources doctor check (GitHub #1062). Read-only.
	VerificationEvidence persistence.VerificationEvidenceRepository
	RatingRollup         persistence.RatingRollupRepository
	Proposals            persistence.ProposalRepository
	// CostTuningCanaries backs the cost/quality canary + regression
	// auto-rollback guard (LLD 2026-07-24-cost-quality-canary-rollback §D).
	CostTuningCanaries persistence.CostTuningCanaryRepository
	AdminAudit         persistence.AdminAuditRepository
	ClassESlots        persistence.ClassESlotRepository
	KeyClaimAttempts   persistence.KeyClaimAttemptRepository
	// InstanceExports is the owner export registry (GitHub #581 D5).
	InstanceExports persistence.InstanceExportRepository
	// InstanceMilestones is the instance's once-only milestones (GitHub #587).
	InstanceMilestones persistence.InstanceMilestoneRepository
	// PackageContributions is the extension-package provenance store:
	// one row per contributed config row, with the content hash at
	// install time so uninstall can refuse an operator-edited file.
	PackageContributions persistence.PackageContributionRepository
	SecretRedaction      persistence.SecretRedactionAuditRepository
	TaskCredentials      persistence.TaskCredentialRepository
	ChatAudit            persistence.ChatAuditRepository
	// ChannelDisclosure is the EU AI Act Art 50 disclosure record —
	// per-session state AND the Art 99 evidence trail.
	ChannelDisclosure persistence.ChannelDisclosureRepository
	// AIOutputMarks is the EU AI Act Art 50(2) marking evidence (GitHub
	// #117): signed output marks and the keys that signed them.
	AIOutputMarks persistence.AIOutputMarkRepository
	// TradingFunnel is the trading entry funnel and its forward outcomes
	// (GitHub #596). Measurement only.
	TradingFunnel persistence.FunnelRepository
	// TradingBenchmarks holds benchmark (SPY) session closes (GitHub #597).
	TradingBenchmarks persistence.BenchmarkCloseRepository
	// TradingShadow is the rule engine's shadow record (GitHub #598).
	TradingShadow persistence.ShadowDecisionRepository
	// CompanionHints holds the companion hints' follow windows and each
	// key's last contact (GitHub #634 slice 2).
	CompanionHints persistence.CompanionHintRepository

	// ForgePRReviewState is the per-PR re-review state behind the Forge
	// coalescing rules (migration 171).
	// https://docs.vornik.io
	ForgePRReviewState persistence.ForgePRReviewStateRepository
	// ProjectFirstSeen is the first-observation ledger behind project_created
	// telemetry (migration 174). Present on BOTH backends deliberately: CE
	// defaults to SQLite, and the adoption gap this closes is largest exactly
	// where CE deployments live.
	ProjectFirstSeen persistence.ProjectFirstSeenRepository
	// ChatMemoryWriteConfirmations backs the shared-scope memory-write
	// confirmation two-step (chat memory-write design §5.3, migration
	// 146). ChatMemoryWriteAudit is its append-only evidence companion,
	// written on grant before the pending row is deleted.
	ChatMemoryWriteConfirmations persistence.ChatMemoryWriteConfirmationRepository
	ChatMemoryWriteAudit         persistence.ChatMemoryWriteAuditRepository
	// MCPOAuthTokens holds per-project OAuth grants for MCP servers
	// (MCP server authentication design §6, migration 147). Keyed by
	// (project_id, server_name) with project_id = "" meaning the
	// daemon scope, so one operator consent serves every task in a
	// project — including autonomous runs, which have no user to
	// borrow a token from.
	MCPOAuthTokens persistence.MCPOAuthTokenRepository
	APIKeys        persistence.APIKeyRepository
	// Identity is the identity-core repository (users, groups,
	// channel bindings) backing internal/authz. Phase 2 of
	// oidc-identity-permissions-design.md.
	//
	// Present on BOTH backends since 2026-09-13 (config-assistant plan
	// §2 / review R1): the identity tables ship in Postgres migrations
	// 90/91/183 and in the SQLite starter schema, and one repotest suite
	// runs against each. Until then it was nil on the SQLite branch and
	// consumers gated on the Postgres backend; that gate is no longer
	// needed.
	Identity persistence.IdentityRepository
	// UISessions is the browser login session repository (migration 91).
	//
	// Present on BOTH backends since 2026-09-13, alongside the rest of
	// the identity core (see Identity above).
	UISessions persistence.UISessionRepository
	// LinkCodes owns the self-service channel-link codes of
	// oidc-identity-permissions-design §5.2 — the table shipped with the
	// identity core and had no producer or consumer until Phase 4.
	// Present on BOTH backends, like the rest of the identity core.
	LinkCodes       persistence.LinkCodeRepository
	Webhooks        persistence.WebhookEventRepository
	Messages        persistence.TaskMessageRepository
	Scratchpads     persistence.TaskScratchpadRepository
	TelegramThreads persistence.TelegramThreadRepository
	// TaskChatMessages: which task a message in a chat is about (GitHub #1382).
	TaskChatMessages persistence.TaskChatMessageRepository
	// TaskEndNotices: which ends were told to a chat or a webhook (GitHub #1520).
	TaskEndNotices       persistence.TaskEndNoticeRepository
	KnowledgeEntities    persistence.KnowledgeEntityRepository
	KnowledgeEdges       persistence.KnowledgeEdgeRepository
	EntityMentions       persistence.EntityMentionRepository
	ChunkGraphExtraction persistence.ChunkGraphExtractionRepository
	MemoryRetrievalAudit persistence.MemoryRetrievalAuditRepository
	MemoryIngestAudit    persistence.MemoryIngestAuditRepository
	// CapabilityUsage is POSTGRES-ONLY today. It reads across two dozen tables
	// in one UNION to report which product capabilities a deployment actually
	// exercises; the sqlite path leaves it nil and the panel that consumes it
	// is nil-safe, so a sqlite deployment loses the panel rather than showing
	// an empty one. Left explicit rather than silently divergent.
	CapabilityUsage   persistence.CapabilityUsageRepository
	MemorySearchStage persistence.MemorySearchStageRepository
	CorpusEpochs      persistence.CorpusEpochRepository
	MemoryQuarantine  persistence.MemoryQuarantineRepository
	IngestQueue       persistence.IngestQueueRepository
	// MemoryVerification holds provenance records and the audited, recoverable
	// changes of chunk verification state (design 22, amendment #482).
	MemoryVerification  persistence.MemoryVerificationRepository
	AutonomyEvaluations persistence.AutonomyEvaluationRepository
	LLMUsage            persistence.TaskLLMUsageRepository
	BudgetReservations  persistence.BudgetReservationRepository
	A2APushConfigs      persistence.A2APushConfigRepository
	StepOutcomes        persistence.ExecutionStepOutcomeRepository
	// StepPrompts is the content-addressed store of what each step was told at
	// its first model request (step-prompt persistence design §4). The
	// container decorates it with auditredact.StepPrompts before use.
	StepPrompts persistence.StepPromptRepository
	// LLMExchanges is every model request/response pair of an agent step,
	// recorded at the chat proxy when the project opted in (llm-exchange
	// record/replay design §3). Bodies are redacted by the recorder before
	// they reach the store.
	LLMExchanges persistence.LLMExchangeRepository
	// LLMCallFailures is one row per failed model call of an execution
	// (GitHub #996): code and step only, written for every agent call.
	LLMCallFailures persistence.LLMCallFailureRepository
	JudgeVerdicts   persistence.TaskJudgeVerdictRepository
	PostMortems     persistence.TaskPostMortemRepository
	// Instincts backs the continuous-learning instinct layer
	// (migrations 85/86). Wired on both backends; the extraction
	// worker (internal/instinct) is gated behind instinct.enabled
	// (default off), so the repo sits idle until an operator opts in.
	Instincts persistence.InstinctRepository
	// InstinctReplays stores replay-verified lesson judgments (#1069).
	InstinctReplays persistence.InstinctReplayRepository
	// InstinctLift backs the true-lift measurement layer (migration
	// 128): the latest snapshot store plus (in later tasks) the
	// per-domain treatment/complement outcome queries. Wired on both
	// backends.
	InstinctLift persistence.InstinctLiftRepository
	// ProjectWizardSessions backs Feature #2 — the conversational
	// project-setup wizard. Migration 49 wires the table; the
	// repo is nil-safe at every consumer (handler short-circuits
	// to 503 when the field is missing).
	ProjectWizardSessions persistence.ProjectWizardSessionRepository
	// InstallationOnboardingSessions backs the installation-scoped
	// first-run setup guide. Migration 111 wires the table; the repo
	// is nil-safe at every consumer.
	InstallationOnboardingSessions persistence.InstallationOnboardingSessionRepository
	// FixItSessions backs the Fix-It Doctor repair-chat sessions
	// (task 3.2). Migration 122 wires the table; the repo is nil-safe
	// at every consumer (the converse endpoint short-circuits to 503
	// when unwired).
	FixItSessions persistence.FixItSessionRepository
	// ExecutionHints backs Feature #3 Phase C — operator-injected
	// hints for live executions. Migration 50 wires the table;
	// nil-safe consumers.
	ExecutionHints persistence.ExecutionHintRepository
	// CrossProjectCalls backs the inter-project orchestration
	// Phase A. Migration 52 wires the table. Postgres-only in
	// v1 (the SQLite branch leaves the field nil); the executor
	// handler nil-checks and surfaces 503-style step failure
	// when unwired — same fail-soft contract every other
	// optional surface uses.
	CrossProjectCalls persistence.CrossProjectCallRepository
	// ProjectSpawns backs inter-project orchestration Phase B's
	// spawn_project step. Migration 53 wires the table.
	// Postgres-only in v1 (same SQLite-stub pattern as
	// CrossProjectCalls); the executor handler nil-checks.
	ProjectSpawns       persistence.ProjectSpawnRepository
	IntentVerdicts      persistence.IntentVerdictRepository
	TradingOrders       persistence.TradingOrderRepository
	TradingSafetyEvents persistence.TradingSafetyEventRepository
	TradingFills        persistence.TradingFillRepository
	TradingSnapshots    persistence.TradingPositionsSnapshotRepository
	// ExtractedDocuments backs the document-extraction pipeline
	// (Phase 0+). nil on the SQLite branch — the test build doesn't
	// wire this repo today; ingest paths nil-check before using.
	ExtractedDocuments persistence.ExtractedDocumentRepository
	// Reminders backs the scheduled-reminders heartbeat
	// (2026.7.0, migration 55). nil on the SQLite branch in v1
	// — operators can still receive reminders only on the
	// Postgres-backed deployment. Heartbeat nil-checks; CLI/UI
	// handlers return 503 when unwired.
	Reminders persistence.ReminderRepository
	// HealingTriggers backs the workflow-healing trigger ledger
	// (Autonomy Black Box Phase B, migration 69). nil on the
	// SQLite branch — the detector is Postgres-only because the
	// trigger insert relies on the partial unique index to dedup
	// open rows. SQLite deployments leave the API + UI surfaces
	// at 503.
	HealingTriggers persistence.WorkflowHealingTriggerRepository
	// HealingOverrides backs the Phase B per-(project, workflow,
	// trigger_class) operator-override surface (migration 81).
	// Same Postgres-only discipline as HealingTriggers; the
	// SQLite branch returns a stub that signals unsupported.
	HealingOverrides persistence.HealingTriggerOverrideRepository
	// HealingCandidates backs the Self-Healing Workflow Genome v1
	// candidate ledger (migration 87). A candidate is a trial-tracking
	// record linking a regression trigger to a memetic WorkflowProposal.
	// Same Postgres-only discipline as HealingTriggers; the SQLite
	// branch returns a stub that signals unsupported.
	HealingCandidates persistence.WorkflowHealingCandidateRepository
	// HealingTrials backs the Self-Healing Workflow Genome v1 trial
	// ledger (migration 88) — one row per trial run of a candidate.
	// Postgres-only; SQLite returns a stub.
	HealingTrials persistence.WorkflowHealingTrialRepository
	// MemoryPolicyEvaluations backs the Policy-Aware Memory
	// Firewall's audit trail (migration 80). Postgres-only;
	// SQLite leaves nil and the firewall surfaces 503.
	MemoryPolicyEvaluations persistence.MemoryPolicyEvaluationRepository
	// LeaderLocks backs the singleton-worker primitive
	// (2026.8.0 horizontal-scaling prep, migration 57). Each
	// worker that must NOT run concurrently across replicas
	// constructs a leaderelection.Elector pointing at this
	// repo. SQLite gets a stub that always grants the lock —
	// single-process deployments don't need contention
	// semantics.
	LeaderLocks persistence.DaemonLeaderLockRepository
	// ApplyJournal backs the durable multi-file config apply
	// (LLD 2026-09-13-config-apply-journal-design, migration 184):
	// controlplane.ApplyEngine commits PREPARED here before its first
	// file write and reconciles open rows at startup.
	ApplyJournal persistence.ApplyJournalRepository
	// ChannelSessions persists per-channel conversation state
	// (webchat / email / slack / github / future-telegram) across
	// daemon restarts and across replicas. Migration 58 added the
	// table; channel implementations read-through on Load and
	// write-through on Append, keeping their in-memory map as a
	// hot-path cache. SQLite gets a stub (Load → ErrNotFound,
	// Save/Delete → no-op) so single-process deployments behave
	// identically.
	ChannelSessions persistence.ChannelSessionRepository
	// LiveEvents persists the per-execution live-event stream so
	// a non-emitting replica can serve /executions/{id}/live and
	// late subscribers can replay (migration 59 + cross-replica
	// fanout). SQLite gets a stub; single-process deployments
	// rely on the in-memory livepubsub publisher exclusively.
	LiveEvents persistence.ExecutionLiveEventRepository
	// OperatorProfiles persists per-operator preferences +
	// free-form notes the dispatcher injects into the system
	// prompt on every turn (migration 60). Roadmapped read-
	// path-first slice: schema + repo + dispatcher read; the
	// agent-driven update_operator_profile tool ships in a
	// follow-up. SQLite gets a stub.
	OperatorProfiles persistence.OperatorProfileRepository
	// OperatorIdentityLinks persists cross-channel speaker-id
	// → canonical-operator-id mappings (migration 60). Powers
	// the `/link` slash command + `vornikctl operator link` so
	// the same human chatting from Telegram + webchat sees one
	// profile in both. SQLite gets a stub; single-process
	// deployments rarely span channels in practice.
	OperatorIdentityLinks persistence.OperatorIdentityLinkRepository
	// ProfileUseAudit persists per-turn audit rows recording
	// which operator-profile keys + notes the dispatcher
	// injected into the system prompt for one chat turn.
	// Powers `vornikctl operator audit`. Migration 64 (Phase B).
	// SQLite gets a stub.
	ProfileUseAudit persistence.ProfileUseAuditRepository
	// TelegramPollerState persists the long-poll offset
	// watermark (migration 61) so leader-failover doesn't
	// replay queued updates. SQLite gets a stub (single-
	// process deployments accept the brief restart-window
	// replay).
	TelegramPollerState persistence.TelegramPollerStateRepository
	// WorkflowProposals backs the memetic-workflows architect
	// (Slice 2; migration 65). Postgres-only in v1 — the SQLite
	// branch leaves it nil and the admin propose endpoint
	// fail-softs to 503 when unwired, same pattern as
	// CrossProjectCalls.
	WorkflowProposals persistence.WorkflowProposalRepository
	// BrokerActions persists writes proposed by broker workflows, approved in
	// /inbox and executed by the daemon (broker write-actions design §5).
	BrokerActions persistence.BrokerActionRepository
	// CompanionEvents is the companion event table (GitHub #1115): the
	// daemon-side event writers outside a repository transaction (the
	// budget_near_cap inbox event) record through it.
	CompanionEvents persistence.CompanionEventRepository
	// BrokerGrants persists standing grants (broker write-actions design,
	// tier 2): a person's approval of a declared class of writes.
	BrokerGrants       persistence.BrokerGrantRepository
	AccountTransitions persistence.AccountTransitionRepository
	// AgentSecrets holds sealed agent credentials (agent-administered Vornik
	// design §8.1); ciphertext only, the key lives on disk.
	AgentSecrets persistence.AgentSecretRepository
	// ApproverDevices holds approver devices, pairing codes and the approval
	// requests they decide (agent-administered Vornik design §9).
	ApproverDevices persistence.ApproverDeviceRepository
	// GitHubAppManifestStates holds the console's App-manifest states
	// (GitHub #802).
	GitHubAppManifestStates persistence.GitHubAppManifestStateRepository
	// CompanionOIDCTrusts binds companion keys to GitHub Actions workflows
	// (GitHub #792, design 27).
	CompanionOIDCTrusts persistence.CompanionOIDCTrustRepository
	// CompanionOAuth holds the companion endpoint's OAuth clients, codes and
	// tokens (GitHub #673, LLD 25 F2).
	CompanionOAuth persistence.CompanionOAuthRepository
	// CompanionCallTickets holds one-use companion call tickets (GitHub
	// #1227); the OAuth repository implements it on both drivers.
	CompanionCallTickets persistence.CompanionCallTickets
	// Missions holds missions, their inbox and their transcript (GitHub
	// #1230).
	Missions persistence.MissionRepository
	// ObservedSources holds the outside text a task has read, stored while
	// its step still runs (GitHub #1289).
	ObservedSources *persistence.ObservedSources
	// WriteJudgments holds the outside texts and decisions of mode judge
	// (GitHub #1288), and the hashes of the texts in enforce (#1292).
	WriteJudgments *persistence.WriteJudgments
	// Activity reads what happened lately for the console's Home (GitHub #250).
	Activity *persistence.ActivityRepository
	// GitHubAppBindings holds the App's installation bindings (GitHub #800).
	GitHubAppBindings persistence.GitHubAppBindingRepository
	// AgentGrants holds what a device approved for agent namespaces:
	// integrations, workflow reach, budget ceilings (design §7).
	AgentGrants persistence.AgentGrantRepository
	// AgentAdminRefusals records refused agent-admin calls (rule, never
	// input; agent-administered design §23.2, GitHub #172).
	AgentAdminRefusals persistence.AgentAdminRefusalRepository
	// CompanionPushOutbox reads due companion pushes and records delivery
	// (broker write-actions design §7a).
	CompanionPushOutbox persistence.CompanionPushOutbox
	// CompanionSubscriptions holds the per-key event subscriptions (GitHub
	// #1115): one webhook row per key. The event table is CompanionEvents.
	CompanionSubscriptions persistence.CompanionSubscriptionRepository
	// BrokerKeySchedules holds the schedules broker keys proposed (GitHub
	// #1155; agent-administered design §17.8).
	BrokerKeySchedules persistence.BrokerKeyScheduleRepository
	// WorkflowPreviews records the previews of workflows waiting for approval
	// (GitHub #992): never what one read or answered.
	WorkflowPreviews persistence.WorkflowPreviewRepository
	// ClusterNodes backs the fleet heartbeat registry (migration 95,
	// Slice C1). Every DB-having node (ui/worker/all) upserts its
	// own row; the /api/v1/cluster endpoint reads the table.
	// Both Postgres and SQLite get a real implementation.
	ClusterNodes persistence.ClusterNodeRepository
	// ExecutionNarration backs the narrator worker's persisted story
	// (Narrated Execution Phase 2.1, migration 121). Both Postgres
	// and SQLite get a real implementation — narration is the story
	// view's source of truth on every backend, unlike the live-only
	// cross-replica accelerant (LiveEvents).
	ExecutionNarration persistence.ExecutionNarrationRepository
}

// Backend owns the underlying database connection lifecycle.
//
// Driver carries the active backend ("postgres" or "sqlite"). DB is
// the raw *sql.DB for either backend — callers that issue cross-
// backend SQL (state collectors that GROUP BY tasks/executions)
// hold it directly. PG is the live *postgres.DB only when
// Driver=="postgres", nil otherwise (used by Postgres-specific
// callers: pg_stat_user_tables sampling, migration runner inspection).
//
// Repos is the canonical repository set for the active backend.
// CLI tools and tests consume it directly; the daemon may rebuild
// it after metrics come online so the metrics-wrapped DBTX flows
// through every repo — see Repositories rebuild logic in
// internal/service.
//
// MigratedAtOpen is true only when the open that built the Backend has
// already run Migrate to the latest schema and would have failed had it
// not (openSQLite). initDatabase then skips its own Migrate, which would
// re-run a schema no-op on the same database (#418, storage-abstraction
// design, "The second SQLite migrate at boot", 2026-10-17). Postgres opens
// and NewSQLiteBackend leave it false.
type Backend struct {
	Driver          string
	DB              *sql.DB
	PG              *postgres.DB
	MigrationRunner *persistence.MigrationRunner
	Repos           *Repositories
	Close           func() error
	Migrate         func(ctx context.Context) error
	IsReady         func(ctx context.Context) error
	MigratedAtOpen  bool
}

// Flush puts every commit so far on disk. On SQLite a commit alone does not
// (GitHub #1349); on Postgres it does, so there is nothing to do.
func (b *Backend) Flush(ctx context.Context) error {
	if b.Driver != "sqlite" {
		return nil
	}
	return sqlite.Flush(ctx, b.DB)
}

// Open dispatches to the configured driver, establishes the
// connection, and runs pending migrations. Migration failures are
// returned to the caller — the daemon's historical behaviour of
// logging-but-not-failing on migration error stays in the container
// wrapper so the storage package can be reused from tests that
// expect strict semantics.
func Open(ctx context.Context, cfg config.DatabaseConfig) (*Backend, error) {
	driver := cfg.Driver
	if driver == "" {
		driver = "postgres"
	}
	switch driver {
	case "postgres":
		return openPostgres(ctx, cfg)
	case "sqlite":
		return openSQLite(ctx, cfg)
	default:
		return nil, fmt.Errorf("storage: unsupported database driver: %s", driver)
	}
}

// openSQLite opens a SQLite-backed Backend with the phase-2 starter
// repos populated. The four implemented repos (TaskWatchers,
// ToolAudit, Artifacts, Executions) carry SQLite handles; the
// remaining fields stay nil for now — phase-2 follow-on commits
// fill them in. Tests against this Backend must scope themselves to
// the implemented surface.
// sqliteConfig is the one place storage builds a sqlite.Config, for both
// openSQLite and OpenReadOnly. It leaves ConnectTimeout zero on purpose: a
// non-zero value would override the caller's context deadline and re-clamp
// every deadline-bearing CLI caller to it (storage-abstraction design, SQLite
// connect deadline, 2026-09-24).
func sqliteConfig(cfg config.DatabaseConfig) sqlite.Config {
	return sqlite.Config{Path: cfg.Path}
}

func openSQLite(ctx context.Context, cfg config.DatabaseConfig) (*Backend, error) {
	db, err := sqlite.Connect(ctx, sqliteConfig(cfg))
	if err != nil {
		return nil, fmt.Errorf("storage: connect sqlite: %w", err)
	}
	// No deadline for the upgrade: a caller's limit is meant for its own work,
	// and vornikctl's 30 s was too short for a file of 1.37 GB (GitHub #1492).
	start := time.Now()
	mctx, cancel := withoutDeadline(ctx)
	defer cancel()
	if err := db.Migrate(mctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: migrate sqlite: %w", err)
	}
	if ctx.Err() != nil {
		_ = db.Close()
		return nil, fmt.Errorf("the database is upgraded now, but that took %s, longer than this command may run; run it again: %w",
			time.Since(start).Round(time.Second), ctx.Err())
	}

	backend := NewSQLiteBackend(db)
	backend.MigratedAtOpen = true // migrated just above, or returned the error
	return backend, nil
}

// withoutDeadline returns ctx without its deadline; any other end of ctx, such
// as Ctrl-C, still ends the result.
func withoutDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel()
		}
	})
	return out, func() { stop(); cancel() }
}

// NewSQLiteBackend is the Backend for an open SQLite database: its
// repositories and its Close/Migrate/IsReady. It neither connects nor
// migrates; openSQLite and OpenReadOnly call it after their own connect, and
// internal/service unit tests call it on a copy of the migrated in-memory
// test image (storage-abstraction design, "In-memory test databases",
// 2026-10-14, #367).
func NewSQLiteBackend(db *sqlite.DB) *Backend {
	return &Backend{
		Driver:  "sqlite",
		DB:      db.DB,
		PG:      nil, // SQLite — no postgres handle
		Repos:   buildSQLiteRepositories(db.DB),
		Close:   db.Close,
		Migrate: db.Migrate,
		IsReady: db.IsReady,
	}
}

// buildSQLiteRepositories constructs the SQLite-backed Repositories
// set. Split out of openSQLite (2026-07-10, task 2.1) purely to keep
// the connect/migrate/construct function under the funlen budget —
// no behaviour change.
//
//nolint:dupl,funlen // Intentionally mirrors Build so backend drift is visually auditable.
func buildSQLiteRepositories(db *sql.DB) *Repositories {
	r := &Repositories{
		Tasks:                          sqlite.NewTaskRepository(db),
		Executions:                     sqlite.NewExecutionRepository(db),
		Artifacts:                      sqlite.NewArtifactRepository(db),
		Watchers:                       sqlite.NewTaskWatcherRepository(db),
		ToolAudit:                      sqlite.NewToolAuditRepository(db),
		ExecutionToolGrants:            sqlite.NewExecutionToolGrantRepository(db),
		ExecutionQualityScores:         sqlite.NewExecutionQualityScoreRepository(db),
		RecoveryEvents:                 sqlite.NewRecoveryEventRepository(db),
		Skills:                         sqlite.NewSkillRepository(db),
		ExecInjectedSkills:             sqlite.NewExecutionInjectedSkillRepository(db),
		InstinctRatingRollup:           sqlite.NewInstinctRatingRollupRepository(db),
		ExecutionRatings:               sqlite.NewExecutionRatingRepository(db),
		VerificationEvidence:           sqlite.NewVerificationEvidenceRepository(db),
		RatingRollup:                   sqlite.NewRatingRollupRepository(db),
		Proposals:                      sqlite.NewProposalRepository(db),
		CostTuningCanaries:             sqlite.NewCostTuningCanaryRepository(db),
		AdminAudit:                     sqlite.NewAdminAuditRepository(db),
		ClassESlots:                    sqlite.NewClassESlotRepository(db),
		KeyClaimAttempts:               sqlite.NewKeyClaimAttemptRepository(db),
		InstanceExports:                sqlite.NewInstanceExportRepository(db),
		InstanceMilestones:             sqlite.NewInstanceMilestoneRepository(db),
		PackageContributions:           sqlite.NewPackageContributionRepository(db),
		SecretRedaction:                sqlite.NewSecretRedactionAuditRepository(db),
		TaskCredentials:                sqlite.NewTaskCredentialRepository(db),
		ChatAudit:                      sqlite.NewChatAuditRepository(db),
		ChannelDisclosure:              sqlite.NewChannelDisclosureRepository(db),
		AIOutputMarks:                  sqlite.NewAIOutputMarkRepository(db),
		TradingFunnel:                  sqlite.NewFunnelRepository(db),
		TradingBenchmarks:              sqlite.NewBenchmarkCloseRepository(db),
		TradingShadow:                  sqlite.NewShadowDecisionRepository(db),
		CompanionHints:                 sqlite.NewCompanionHintRepository(db),
		ProjectFirstSeen:               sqlite.NewProjectFirstSeenRepository(db),
		ChatMemoryWriteConfirmations:   sqlite.NewChatMemoryWriteConfirmationRepository(db),
		MCPOAuthTokens:                 sqlite.NewMCPOAuthTokenRepository(db),
		ChatMemoryWriteAudit:           sqlite.NewChatMemoryWriteAuditRepository(db),
		Webhooks:                       sqlite.NewWebhookEventRepository(db),
		Messages:                       sqlite.NewTaskMessageRepository(db),
		Scratchpads:                    sqlite.NewTaskScratchpadRepository(db),
		TelegramThreads:                sqlite.NewTelegramThreadRepository(db),
		AutonomyEvaluations:            sqlite.NewAutonomyEvaluationRepository(db),
		IntentVerdicts:                 sqlite.NewIntentVerdictRepository(db),
		JudgeVerdicts:                  sqlite.NewTaskJudgeVerdictRepository(db),
		PostMortems:                    sqlite.NewTaskPostMortemRepository(db),
		Instincts:                      sqlite.NewInstinctRepository(db),
		InstinctReplays:                sqlite.NewInstinctReplayRepository(db),
		InstinctLift:                   sqlite.NewInstinctLiftRepository(db),
		ProjectWizardSessions:          sqlite.NewProjectWizardSessionRepository(db),
		InstallationOnboardingSessions: sqlite.NewInstallationOnboardingSessionRepository(db),
		FixItSessions:                  sqlite.NewFixItSessionRepository(db),
		ExecutionHints:                 sqlite.NewExecutionHintRepository(db),
		CrossProjectCalls:              sqlite.NewCrossProjectCallRepository(db),
		ProjectSpawns:                  sqlite.NewProjectSpawnRepository(db),
		MemoryRetrievalAudit:           sqlite.NewMemoryRetrievalAuditRepository(db),
		MemoryIngestAudit:              sqlite.NewMemoryIngestAuditRepository(db),
		CapabilityUsage:                sqlite.NewCapabilityUsageRepository(db),
		MemorySearchStage:              sqlite.NewMemorySearchStageRepository(db),
		// Round 2 — financial.
		LLMUsage:                sqlite.NewTaskLLMUsageRepository(db),
		BudgetReservations:      sqlite.NewBudgetReservationRepository(db),
		A2APushConfigs:          sqlite.NewA2APushConfigRepository(db),
		ExtractedDocuments:      sqlite.NewExtractedDocumentRepository(db),
		Reminders:               sqlite.NewReminderRepository(db),
		HealingTriggers:         sqlite.NewWorkflowHealingTriggerRepository(db),
		HealingOverrides:        sqlite.NewWorkflowHealingOverrideRepository(db),
		HealingCandidates:       sqlite.NewWorkflowHealingCandidateRepository(db),
		HealingTrials:           sqlite.NewWorkflowHealingTrialRepository(db),
		MemoryPolicyEvaluations: sqlite.NewMemoryPolicyEvaluationRepository(db),
		LeaderLocks:             sqlite.NewLeaderLockRepository(db),
		ApplyJournal:            sqlite.NewApplyJournalRepository(db),
		ClusterNodes:            sqlite.NewClusterNodeRepository(db),
		ChannelSessions:         sqlite.NewChannelSessionRepository(db),
		LiveEvents:              sqlite.NewExecutionLiveEventRepository(db),
		OperatorProfiles:        sqlite.NewOperatorProfileRepository(db),
		OperatorIdentityLinks:   sqlite.NewOperatorIdentityLinkRepository(db),
		ProfileUseAudit:         sqlite.NewProfileUseAuditRepository(db),
		TelegramPollerState:     sqlite.NewTelegramPollerStateRepository(db),
		WorkflowProposals:       sqlite.NewWorkflowProposalRepository(db),
		BrokerActions:           sqlite.NewBrokerActionRepository(db),
		CompanionEvents:         sqlite.NewCompanionEventRepository(db),
		BrokerGrants:            sqlite.NewBrokerGrantRepository(db),
		AccountTransitions:      persistence.TrackHeldTransitions(sqlite.NewAccountTransitionRepository(db)), // #669: held tickets
		AgentSecrets:            sqlite.NewAgentSecretRepository(db),
		ApproverDevices:         sqlite.NewApproverDeviceRepository(db),
		GitHubAppManifestStates: sqlite.NewGitHubAppManifestStateRepository(db),
		CompanionOIDCTrusts:     sqlite.NewCompanionOIDCTrustRepository(db),
		CompanionOAuth:          sqlite.NewCompanionOAuthRepository(db),
		CompanionCallTickets:    sqlite.NewCompanionOAuthRepository(db),
		Missions:                sqlite.NewMissionRepository(db),
		TaskChatMessages:        persistence.NewTaskChatMessages(db),
		TaskEndNotices:          persistence.NewTaskEndNotices(db),
		ObservedSources:         persistence.NewObservedSources(db),
		WriteJudgments:          persistence.NewWriteJudgments(db),
		Activity:                sqlite.NewActivityRepository(db),
		GitHubAppBindings:       sqlite.NewGitHubAppBindingRepository(db),
		AgentGrants:             sqlite.NewAgentGrantRepository(db),
		AgentAdminRefusals:      sqlite.NewAgentAdminRefusalRepository(db),
		CompanionPushOutbox:     sqlite.NewCompanionPushOutbox(db),
		CompanionSubscriptions:  sqlite.NewCompanionSubscriptionRepository(db),
		BrokerKeySchedules:      sqlite.NewBrokerKeyScheduleRepository(db),
		WorkflowPreviews:        sqlite.NewWorkflowPreviewRepository(db),
		// Round 3 — memory + KG.
		StepOutcomes:         sqlite.NewExecutionStepOutcomeRepository(db),
		StepPrompts:          sqlite.NewStepPromptRepository(db),
		LLMExchanges:         sqlite.NewLLMExchangeRepository(db),
		LLMCallFailures:      sqlite.NewLLMCallFailureRepository(db),
		KnowledgeEntities:    sqlite.NewKnowledgeEntityRepository(db),
		KnowledgeEdges:       sqlite.NewKnowledgeEdgeRepository(db),
		EntityMentions:       sqlite.NewEntityMentionRepository(db),
		ChunkGraphExtraction: sqlite.NewChunkGraphExtractionRepository(db),
		CorpusEpochs:         sqlite.NewCorpusEpochRepository(db),
		MemoryQuarantine:     sqlite.NewMemoryQuarantineRepository(db),
		IngestQueue:          sqlite.NewIngestQueueRepository(db),
		MemoryVerification:   sqlite.NewMemoryVerificationRepository(db),
		ExecutionNarration:   sqlite.NewExecutionNarrationRepository(db),
		// Scratchpads already wired above; TaskScratchpadRepository
		// is the only remaining piece (see persistence interfaces).
	}
	withSQLiteAccessStores(r, db)
	withSQLiteTradingStores(r, db)
	withSQLiteForgeStores(r, db)
	return r
}

// withSQLiteAccessStores attaches the CE identity and key repositories.
func withSQLiteAccessStores(r *Repositories, db *sql.DB) {
	r.APIKeys = sqlite.NewAPIKeyRepository(db)
	r.Identity = sqlite.NewIdentityRepository(db)
	r.UISessions = sqlite.NewUISessionRepository(db)
	r.LinkCodes = sqlite.NewLinkCodeRepository(db)
}

// withSQLiteForgeStores attaches the forge-domain repositories.
//
// Grouped out of the literal for the same reason the trading stores are:
// the builder is a flat list that only grows, and a domain that has more
// than one store reads better named than buried among eighty siblings.
func withSQLiteForgeStores(r *Repositories, db *sql.DB) {
	r.ForgePRReviewState = sqlite.NewForgePRReviewStateRepository(db)
	r.ForgeCIOutcomes = sqlite.NewForgeCIOutcomeRepository(db)
}

// withSQLiteTradingStores attaches the trading-domain repositories.
//
// Split out for length (funlen), and mirroring withPostgresTradingStores so the
// two builders keep the same shape — a reader comparing them for backend drift
// should not have to also account for a structural difference.
func withSQLiteTradingStores(r *Repositories, db *sql.DB) {
	r.TradingOrders = sqlite.NewTradingOrderRepository(db)
	r.TradingFills = sqlite.NewTradingFillRepository(db)
	r.TradingSafetyEvents = sqlite.NewTradingSafetyEventRepository(db)
	r.TradingSnapshots = sqlite.NewTradingSnapshotRepository(db)
}

// postgresConfigFor builds the connection settings for a database block;
// the pool limits come from the config (database.max_open_conns and
// max_idle_conns, defaults applied by PoolLimits: GitHub #1042).
func postgresConfigFor(cfg config.DatabaseConfig) postgres.Config {
	maxOpen, maxIdle := cfg.PoolLimits()
	return postgres.Config{
		Host:            cfg.Host,
		Port:            cfg.Port,
		Database:        cfg.Name,
		User:            cfg.User,
		Password:        cfg.Password,
		SSLMode:         cfg.SSLMode,
		MaxOpenConns:    maxOpen,
		MaxIdleConns:    maxIdle,
		ConnMaxLifetime: 5 * time.Minute,
		ConnectTimeout:  10 * time.Second,
		// A first install starts the daemon while PostgreSQL initialises in
		// its container (#945); the unit's TimeoutStartSec=300 bounds it.
		StartupWait: 60 * time.Second,
	}
}

func openPostgres(ctx context.Context, cfg config.DatabaseConfig) (*Backend, error) {
	pgDB, err := postgres.Connect(ctx, postgresConfigFor(cfg))
	if err != nil {
		return nil, fmt.Errorf("storage: connect postgres: %w", err)
	}

	return &Backend{
		Driver:          "postgres",
		DB:              pgDB.DB,
		PG:              pgDB,
		MigrationRunner: pgDB.MigrationRunner(),
		Repos:           Build(pgDB.DB),
		Close:           pgDB.Close,
		Migrate:         pgDB.Migrate,
		IsReady:         pgDB.IsReady,
	}, nil
}

// Build constructs the Repositories struct from a DBTX. Today only
// the postgres-package implementations are wired; the SQLite branch
// lands in phase 2 and will pick by examining a sentinel on the DBTX
// (or via a separate sqlite-specific BuildXxx method).
//
//nolint:dupl,funlen // Intentionally mirrors buildSQLiteRepositories; keep the two lists comparable.
func Build(dbtx persistence.DBTX) *Repositories {
	r := &Repositories{
		Tasks:                          postgres.NewTaskRepository(dbtx),
		Executions:                     postgres.NewExecutionRepository(dbtx),
		Artifacts:                      postgres.NewArtifactRepository(dbtx),
		Watchers:                       postgres.NewTaskWatcherRepository(dbtx),
		ExecutionToolGrants:            postgres.NewExecutionToolGrantRepository(dbtx),
		ExecutionQualityScores:         postgres.NewExecutionQualityScoreRepository(dbtx),
		RecoveryEvents:                 postgres.NewRecoveryEventRepository(dbtx),
		Skills:                         postgres.NewSkillRepository(dbtx),
		ExecInjectedSkills:             postgres.NewExecutionInjectedSkillRepository(dbtx),
		InstinctRatingRollup:           postgres.NewInstinctRatingRollupRepository(dbtx),
		ExecutionRatings:               postgres.NewExecutionRatingRepository(dbtx),
		VerificationEvidence:           postgres.NewVerificationEvidenceRepository(dbtx),
		RatingRollup:                   postgres.NewRatingRollupRepository(dbtx),
		Proposals:                      postgres.NewProposalRepository(dbtx),
		CostTuningCanaries:             postgres.NewCostTuningCanaryRepository(dbtx),
		AdminAudit:                     postgres.NewAdminAuditRepository(dbtx),
		ClassESlots:                    postgres.NewClassESlotRepository(dbtx),
		KeyClaimAttempts:               postgres.NewKeyClaimAttemptRepository(dbtx),
		InstanceExports:                postgres.NewInstanceExportRepository(dbtx),
		InstanceMilestones:             postgres.NewInstanceMilestoneRepository(dbtx),
		PackageContributions:           postgres.NewPackageContributionRepository(dbtx),
		SecretRedaction:                postgres.NewSecretRedactionAuditRepository(dbtx),
		TaskCredentials:                postgres.NewTaskCredentialRepository(dbtx),
		ChatAudit:                      postgres.NewChatAuditRepository(dbtx),
		ChannelDisclosure:              postgres.NewChannelDisclosureRepository(dbtx),
		AIOutputMarks:                  postgres.NewAIOutputMarkRepository(dbtx),
		TradingFunnel:                  postgres.NewFunnelRepository(dbtx),
		TradingBenchmarks:              postgres.NewBenchmarkCloseRepository(dbtx),
		TradingShadow:                  postgres.NewShadowDecisionRepository(dbtx),
		CompanionHints:                 postgres.NewCompanionHintRepository(dbtx),
		ProjectFirstSeen:               postgres.NewProjectFirstSeenRepository(dbtx),
		ChatMemoryWriteConfirmations:   postgres.NewChatMemoryWriteConfirmationRepository(dbtx),
		MCPOAuthTokens:                 postgres.NewMCPOAuthTokenRepository(dbtx),
		ChatMemoryWriteAudit:           postgres.NewChatMemoryWriteAuditRepository(dbtx),
		APIKeys:                        postgres.NewAPIKeyRepository(dbtx),
		Identity:                       postgres.NewIdentityRepository(dbtx),
		LinkCodes:                      postgres.NewLinkCodeRepository(dbtx),
		UISessions:                     postgres.NewUISessionRepository(dbtx),
		Webhooks:                       postgres.NewWebhookEventRepository(dbtx),
		Messages:                       postgres.NewTaskMessageRepository(dbtx),
		Scratchpads:                    postgres.NewTaskScratchpadRepository(dbtx),
		TelegramThreads:                postgres.NewTelegramThreadRepository(dbtx),
		KnowledgeEntities:              postgres.NewKnowledgeEntityRepository(dbtx),
		KnowledgeEdges:                 postgres.NewKnowledgeEdgeRepository(dbtx),
		EntityMentions:                 postgres.NewEntityMentionRepository(dbtx),
		ChunkGraphExtraction:           postgres.NewChunkGraphExtractionRepository(dbtx),
		MemoryRetrievalAudit:           postgres.NewMemoryRetrievalAuditRepository(dbtx),
		MemoryIngestAudit:              postgres.NewMemoryIngestAuditRepository(dbtx),
		CapabilityUsage:                postgres.NewCapabilityUsageRepository(dbtx),
		MemorySearchStage:              postgres.NewMemorySearchStageRepository(dbtx),
		CorpusEpochs:                   postgres.NewCorpusEpochRepository(dbtx),
		MemoryQuarantine:               postgres.NewMemoryQuarantineRepository(dbtx),
		IngestQueue:                    postgres.NewIngestQueueRepository(dbtx),
		MemoryVerification:             postgres.NewMemoryVerificationRepository(dbtx),
		AutonomyEvaluations:            postgres.NewAutonomyEvaluationRepository(dbtx),
		LLMUsage:                       postgres.NewTaskLLMUsageRepository(dbtx),
		BudgetReservations:             postgres.NewBudgetReservationRepository(dbtx),
		A2APushConfigs:                 postgres.NewA2APushConfigRepository(dbtx),
		StepOutcomes:                   postgres.NewExecutionStepOutcomeRepository(dbtx),
		JudgeVerdicts:                  postgres.NewTaskJudgeVerdictRepository(dbtx),
		PostMortems:                    postgres.NewTaskPostMortemRepository(dbtx),
		Instincts:                      postgres.NewInstinctRepository(dbtx),
		InstinctReplays:                postgres.NewInstinctReplayRepository(dbtx),
		InstinctLift:                   postgres.NewInstinctLiftRepository(dbtx),
		ProjectWizardSessions:          postgres.NewProjectWizardSessionRepository(dbtx),
		InstallationOnboardingSessions: postgres.NewInstallationOnboardingSessionRepository(dbtx),
		FixItSessions:                  postgres.NewFixItSessionRepository(dbtx),
		ExecutionHints:                 postgres.NewExecutionHintRepository(dbtx),
		CrossProjectCalls:              postgres.NewCrossProjectCallRepository(dbtx),
		ProjectSpawns:                  postgres.NewProjectSpawnRepository(dbtx),
		IntentVerdicts:                 postgres.NewIntentVerdictRepository(dbtx),
		ExtractedDocuments:             postgres.NewExtractedDocumentRepository(dbtx),
		Reminders:                      postgres.NewReminderRepository(dbtx),
		HealingTriggers:                postgres.NewWorkflowHealingTriggerRepository(dbtx),
		HealingOverrides:               postgres.NewWorkflowHealingOverrideRepository(dbtx),
		HealingCandidates:              postgres.NewWorkflowHealingCandidateRepository(dbtx),
		HealingTrials:                  postgres.NewWorkflowHealingTrialRepository(dbtx),
		MemoryPolicyEvaluations:        postgres.NewMemoryPolicyEvaluationRepository(dbtx),
		LeaderLocks:                    postgres.NewLeaderLockRepository(dbtx),
		ApplyJournal:                   postgres.NewApplyJournalRepository(dbtx),
		ClusterNodes:                   postgres.NewClusterNodeRepository(dbtx),
		ChannelSessions:                postgres.NewChannelSessionRepository(dbtx),
		LiveEvents:                     postgres.NewExecutionLiveEventRepository(dbtx),
		OperatorProfiles:               postgres.NewOperatorProfileRepository(dbtx),
		OperatorIdentityLinks:          postgres.NewOperatorIdentityLinkRepository(dbtx),
		ProfileUseAudit:                postgres.NewProfileUseAuditRepository(dbtx),
		TelegramPollerState:            postgres.NewTelegramPollerStateRepository(dbtx),
		WorkflowProposals:              postgres.NewWorkflowProposalRepository(dbtx),
		BrokerActions:                  postgres.NewBrokerActionRepository(dbtx),
		CompanionEvents:                postgres.NewCompanionEventRepository(dbtx),
		BrokerGrants:                   postgres.NewBrokerGrantRepository(dbtx),
		AccountTransitions:             persistence.TrackHeldTransitions(postgres.NewAccountTransitionRepository(dbtx)), // #669: held tickets
		AgentSecrets:                   postgres.NewAgentSecretRepository(dbtx),
		ApproverDevices:                postgres.NewApproverDeviceRepository(dbtx),
		GitHubAppManifestStates:        postgres.NewGitHubAppManifestStateRepository(dbtx),
		CompanionOIDCTrusts:            postgres.NewCompanionOIDCTrustRepository(dbtx),
		CompanionOAuth:                 postgres.NewCompanionOAuthRepository(dbtx),
		CompanionCallTickets:           postgres.NewCompanionOAuthRepository(dbtx),
		Missions:                       postgres.NewMissionRepository(dbtx),
		TaskChatMessages:               persistence.NewTaskChatMessages(dbtx),
		TaskEndNotices:                 persistence.NewTaskEndNotices(dbtx),
		ObservedSources:                persistence.NewObservedSources(dbtx),
		WriteJudgments:                 persistence.NewWriteJudgments(dbtx),
		Activity:                       postgres.NewActivityRepository(dbtx),
		GitHubAppBindings:              postgres.NewGitHubAppBindingRepository(dbtx),
		AgentGrants:                    postgres.NewAgentGrantRepository(dbtx),
		AgentAdminRefusals:             postgres.NewAgentAdminRefusalRepository(dbtx),
		CompanionPushOutbox:            postgres.NewCompanionPushOutbox(dbtx),
		CompanionSubscriptions:         postgres.NewCompanionSubscriptionRepository(dbtx),
		BrokerKeySchedules:             postgres.NewBrokerKeyScheduleRepository(dbtx),
		WorkflowPreviews:               postgres.NewWorkflowPreviewRepository(dbtx),
		ExecutionNarration:             postgres.NewExecutionNarrationRepository(dbtx),
	}
	withPostgresTradingStores(r, dbtx)
	withPostgresRedactedStores(r, dbtx)
	withPostgresForgeStores(r, dbtx)
	return r
}

// withPostgresForgeStores attaches the forge-domain repositories, mirroring
// withSQLiteForgeStores so the two builders stay diffable by eye.
func withPostgresForgeStores(r *Repositories, dbtx persistence.DBTX) {
	r.ForgePRReviewState = postgres.NewForgePRReviewStateRepository(dbtx)
	r.ForgeCIOutcomes = postgres.NewForgeCIOutcomeRepository(dbtx)
}

// withPostgresTradingStores attaches the trading-domain repositories.
//
// Split out of Build for length (funlen, 80 lines) rather than for behaviour —
// it is the same wiring, and trading is the grouping that reads as one thing.
// Follows withPostgresRedactedStores below, which established the shape.
func withPostgresTradingStores(r *Repositories, dbtx persistence.DBTX) {
	r.TradingOrders = postgres.NewTradingOrderRepository(dbtx)
	r.TradingSafetyEvents = postgres.NewTradingSafetyEventRepository(dbtx)
	r.TradingFills = postgres.NewTradingFillRepository(dbtx)
	r.TradingSnapshots = postgres.NewTradingSnapshotRepository(dbtx)
}

// withPostgresRedactedStores attaches the three content stores the secrets
// redaction seam decorates before use: tool-audit rows (tool-audit redaction
// seam design), what each step was told (step-prompt persistence design §5),
// and every exchange of an opted-in step (llm-exchange record/replay design
// §4). Split out of Build so the literal stays under the funlen budget; the
// container's initToolAuditRedaction and the exchange recorder wrap these
// AFTER construction, so wiring them here is construction only.
func withPostgresRedactedStores(r *Repositories, dbtx persistence.DBTX) {
	r.ToolAudit = postgres.NewToolAuditRepository(dbtx)
	r.StepPrompts = postgres.NewStepPromptRepository(dbtx)
	r.LLMExchanges = postgres.NewLLMExchangeRepository(dbtx)
	r.LLMCallFailures = postgres.NewLLMCallFailureRepository(dbtx)
}

// OpenReadOnly connects and builds the repository set WITHOUT running
// migrations. It exists for diagnostics collectors — the support bundle's
// local driver (support-bundle-in-CE design §4) — whose whole authorisation
// argument is that they only READ.
//
// Open is not that: its SQLite branch migrates on connect, so a CLI one build
// ahead of the daemon would silently move the schema forward underneath a
// running daemon while the operator believed they were collecting evidence.
// The Postgres branch happens not to migrate today, which is precisely why the
// distinction belongs in a named function rather than in a caller's assumption
// about the current implementation.
//
// It is read-only in the sense that matters — no schema change, no row written
// — not a filesystem guarantee: SQLite still creates the database file (and its
// parent directory) if the configured path does not exist, because that is what
// opening a SQLite database does.
func OpenReadOnly(ctx context.Context, cfg config.DatabaseConfig) (*Backend, error) {
	driver := cfg.Driver
	if driver == "" {
		driver = "postgres"
	}
	switch driver {
	case "postgres":
		// openPostgres connects and builds repos; Migrate is a func the
		// caller must invoke, and this path never does.
		return openPostgres(ctx, cfg)
	case "sqlite":
		db, err := sqlite.Connect(ctx, sqliteConfig(cfg))
		if err != nil {
			return nil, fmt.Errorf("storage: connect sqlite: %w", err)
		}
		return NewSQLiteBackend(db), nil
	default:
		return nil, fmt.Errorf("storage: unsupported database driver: %s", driver)
	}
}
