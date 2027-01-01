// Package executor provides workflow execution for vornik.
package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/aimark"

	"vornik.io/vornik/internal/egressscan"
	"vornik.io/vornik/internal/github"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/backlogfile"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/contracts"
	"vornik.io/vornik/internal/executor/agenthealth"
	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/hallucination"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/observability"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pipeline"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/replay"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/safepath"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/stepoutcome"
	"vornik.io/vornik/internal/taintlineage"
	"vornik.io/vornik/internal/toolbudget"
	"vornik.io/vornik/internal/workspacelock"
)

// APIKeyMinter mints and revokes per-task agent keys. Implemented by
// the service layer over the api_keys repository; nil disables
// per-task keys (the static AgentLLMEnv VORNIK_API_KEY passes
// through unchanged — sqlite/dev deployments).
type APIKeyMinter interface {
	// MintTaskKey returns the RAW key for (project, task). The
	// implementation persists only the hash (apikey.Generate +
	// repo.Create) with name "agent:task_<taskID>", empty
	// client_kind (NON-EMPTY WOULD TRIGGER COMPANION PATH
	// CONFINEMENT — middleware.go ~382), expires_at now+48h.
	MintTaskKey(ctx context.Context, projectID, taskID string) (string, error)
	// RevokeTaskKey revokes the key minted for taskID; idempotent.
	RevokeTaskKey(ctx context.Context, taskID string) error
}

// RuntimeManager is the interface for container operations.
type RuntimeManager interface {
	StartContainer(ctx context.Context, config *runtime.ContainerConfig) (string, error)
	StopContainer(ctx context.Context, containerID string, force bool) error
	InspectContainer(ctx context.Context, containerID string) (*runtime.Container, error)
	WaitForExit(ctx context.Context, containerID string, timeout time.Duration) (int, error)
	GetContainerByTask(ctx context.Context, taskID string) (*runtime.Container, error)
	RemoveContainer(ctx context.Context, containerID string, force bool) error
	Logs(ctx context.Context, containerID string, tail int) (string, error)
}

// ExecutionRepository is the interface for execution persistence.
type ExecutionRepository interface {
	Create(ctx context.Context, execution *persistence.Execution) error
	Get(ctx context.Context, id string) (*persistence.Execution, error)
	GetByTaskID(ctx context.Context, taskID string) (*persistence.Execution, error)
	List(ctx context.Context, filter persistence.ExecutionFilter) ([]*persistence.Execution, error)
	Update(ctx context.Context, execution *persistence.Execution) error
	UpdateStatus(ctx context.Context, id string, status persistence.ExecutionStatus) error
	// UpdateWorkflowID writes the resolved workflow id and nothing else.
	// Update writes the WHOLE row from the struct it is given, including a
	// possibly stale status + state_snapshot; using it to persist one field
	// is what erased concurrent pauses (pause-write-ownership design §3.2).
	UpdateWorkflowID(ctx context.Context, id, workflowID string) error
	// TransitionStatusConditional is UpdateStatus's compare-and-set form:
	// apply only from one of `from`, and report whether a row changed. The
	// pause path uses it so it cannot reopen an execution that reached a
	// terminal state while the pause was being decided.
	TransitionStatusConditional(ctx context.Context, id string, from []persistence.ExecutionStatus, to persistence.ExecutionStatus) (bool, error)
	SaveStateSnapshot(ctx context.Context, id string, snapshot []byte, currentStepID string, completedSteps []string) error
	SetWorkflowSnapshot(ctx context.Context, id string, snapshot []byte) error
	GetWorkflowSnapshot(ctx context.Context, id string) ([]byte, error)
	RecordCompletion(ctx context.Context, id string, result []byte) error
	RecordFailure(ctx context.Context, id string, errorMessage, errorCode string) error
	SupersedeNonTerminalForTask(ctx context.Context, taskID string) (int64, error)
	SupersedeStaleForTaskStart(ctx context.Context, taskID string) (int64, error)
}

// ArtifactRepository is the interface for artifact operations.
type ArtifactRepository interface {
	Create(ctx context.Context, artifact *persistence.Artifact) error
	GetByHash(ctx context.Context, hash string) (*persistence.Artifact, error)
	List(ctx context.Context, filter persistence.ArtifactFilter) ([]*persistence.Artifact, error)
}

// TaskRepository is the interface for task operations needed by executor.
type TaskRepository interface {
	Get(ctx context.Context, id string) (*persistence.Task, error)
	Create(ctx context.Context, task *persistence.Task) error
	Update(ctx context.Context, task *persistence.Task) error
	// UpdateIfStatus is the failure finaliser's whole-row write, refused
	// when the row left the allowed statuses (GitHub #303).
	UpdateIfStatus(ctx context.Context, task *persistence.Task, allowed []persistence.TaskStatus) (bool, error)
	Delete(ctx context.Context, id string) error
	UpdateStatus(ctx context.Context, id string, status persistence.TaskStatus) error
	GetChildren(ctx context.Context, parentTaskID string) ([]*persistence.Task, error)
	// GetDependents retrieves tasks waiting on a given task to complete
	// (the DEPENDS_ON relation). Used to cascade-cancel a SEQUENTIAL
	// delegation tail when an upstream sibling fails, so the delegating
	// parent doesn't hang in WAITING_FOR_CHILDREN (task_…fefedb).
	GetDependents(ctx context.Context, taskID string) ([]*persistence.Task, error)
	// ReleaseLease atomically updates the task status and clears
	// the lease — used by the recovered-execution self-release
	// path to flip RUNNING→QUEUED/FAILED without waiting for the
	// scheduler's recovery-loop grace window. Mirrors the
	// scheduler's interface on the same underlying repository.
	ReleaseLease(ctx context.Context, taskID, leaseID string, newStatus persistence.TaskStatus, opts persistence.ReleaseOptions) error
	// TransitionConditional is the leaseless analog of ReleaseLease.
	// retry-from-step executions don't carry a lease (the scheduler
	// wasn't involved in dispatch), so ReleaseLease's leaseID guard
	// rejects them. releaseRecoveredTask falls back to this on the
	// no-lease path so a recovered-execution failure still
	// transitions to QUEUED (retry) or FAILED (terminal) instead of
	// leaving the row stuck in its non-terminal status.
	TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error)
}

// ModelLimit holds output and context limits for a specific model.
// Applied automatically when a role uses that model via its Model override field.
type ModelLimit struct {
	MaxTokens   int
	ContextSize int
	// Reasoning is the model's default reasoning level (GitHub #869): used
	// when the role sets none.
	Reasoning string
	// ReasoningBudgetTokens is the model's default thinking cap (GitHub
	// #1259): used when the role sets none. 0 = no cap.
	ReasoningBudgetTokens int
}

// worktreeCleanupTimeout bounds the detached context used for
// worktree removal / workspace reset after a task's own context is
// already cancelled (bug-sweep follow-up 2026-06-04). Generous for a
// local `git worktree remove` + `git branch -D`; tight enough that a
// wedged git can't pin the goroutine indefinitely.
const worktreeCleanupTimeout = 2 * time.Minute

// NamedSecret is a project-scoped credential injected into agent containers
// (mirror of config.NamedSecret). Empty AllowedProjects = every project.
type NamedSecret struct {
	Name            string
	Value           string
	AllowedProjects []string
}

// allowsProject reports whether this secret may be injected for projectID.
// An empty allowlist means all projects (the AllowedTools convention).
func (s NamedSecret) allowsProject(projectID string) bool {
	if len(s.AllowedProjects) == 0 {
		return true
	}
	for _, p := range s.AllowedProjects {
		if p == projectID {
			return true
		}
	}
	return false
}

// namedSecretEnv returns the named secrets a project's agents may receive, as
// an env map. A secret with no name/value is skipped. This is the per-secret
// allowlist enforcement point — a credential is only injected into a
// container for an allowed project.
func (e *Executor) namedSecretEnv(projectID string) map[string]string {
	if e == nil || e.config == nil || len(e.config.NamedSecrets) == 0 {
		return nil
	}
	out := make(map[string]string, len(e.config.NamedSecrets))
	for _, s := range e.config.NamedSecrets {
		if s.Name == "" || s.Value == "" {
			continue
		}
		if s.allowsProject(projectID) {
			out[s.Name] = s.Value
		}
	}
	return out
}

// Config holds executor configuration.
type Config struct {
	// DefaultTimeout is the default execution timeout.
	DefaultTimeout time.Duration

	// DefaultMaxWallClock caps a whole execution whose workflow sets no
	// maxWallClock (or an unparseable one). A workflow's own value always
	// wins. 0 = no cap. Fed from the daemon's scheduler.execution_timeout
	// (05-scheduler §4.12 C1, GitHub #142).
	DefaultMaxWallClock time.Duration

	// MaxRetries is the maximum number of retry attempts for failed tasks.
	MaxRetries int

	// RetryDelay is the delay between retry attempts.
	RetryDelay time.Duration

	// ArtifactStoragePath is the base path for artifact storage.
	ArtifactStoragePath string

	// RuntimeImage is the container image used for the current single-step path.
	RuntimeImage string

	// AgentLLMEnv holds the resolved LLM env vars to inject into agent containers.
	AgentLLMEnv map[string]string
	// ManagedModelCatalogue is a managed instance's model catalogue
	// (agent_admin.models). Non-empty: a step whose resolved model is outside
	// it fails before its container starts (GitHub #881). Empty: not managed.
	ManagedModelCatalogue []string

	// NamedSecrets are operator-declared, project-scoped credentials injected
	// into agent containers — only for the projects each one allows (per-secret
	// allowlist). Populated from config.NamedSecrets. Kept as a local type so
	// the executor stays decoupled from internal/config.
	NamedSecrets []NamedSecret

	// ModelLimits holds per-model max_tokens and context_size overrides.
	// Applied when a role's Model field selects a specific model.
	ModelLimits map[string]ModelLimit

	// MediaStageMaxBytes caps a single raw media file staged into an
	// agent container alongside its extraction (media.stage_max_bytes).
	// Media has to travel as bytes because its extraction is lossy — an
	// image's OCR text is not the picture — and this bounds that.
	// Zero means unbounded. Documents are unaffected: they are never
	// staged when an extraction exists.
	//
	// see LLD § https://docs.vornik.io §4.2
	MediaStageMaxBytes int64

	// ProjectWorkspacePath is the base dir for per-project persistent workspaces.
	ProjectWorkspacePath string

	// DependencyCacheDir is where `vornikctl deps install` put project
	// dependency trees; the executor only reads and mounts them (project
	// dependency provisioning design §8.2). Empty: nothing is mounted, and a
	// project that declares dependencies refuses to start its agents.
	DependencyCacheDir string

	// LogLevel is the daemon's log level, passed to agent containers.
	LogLevel string

	// DelegationDepthLimit caps how many levels deep a delegation chain
	// may run. A task whose lineage already has this many DELEGATION-source
	// ancestors is refused further delegation. 0 falls back to the package
	// default (defaultDelegationDepthLimit).
	// See https://docs.vornik.io §3 (Depth Limit).
	DelegationDepthLimit int

	// DelegationFanOutLimit caps how many child tasks a single parent may
	// create in one delegation batch. 0 falls back to the package default
	// (defaultDelegationFanOutLimit).
	// See https://docs.vornik.io §3 (Fan-out Limit).
	DelegationFanOutLimit int

	// ToolBudget is the resolved dynamic-tool-budget config (already
	// defaulted via config.ToolBudgetConfig.Resolved()). Zero value has
	// Enabled=false, so the budget injection is a no-op and roles run on
	// their static VORNIK_MAX_TOOL_ITERATIONS. See
	// https://docs.vornik.io
	ToolBudget toolbudget.Config
	// StepSpeedFactor is the declared inference-speed factor applied to every
	// step timeout after the tier factor (dynamic-tool-budget design
	// §6.2.1b). 0 or 1 = unscaled. Computed once at startup, like the lease.
	StepSpeedFactor float64

	// RequireProducerSuccess gates RAG ingest on the producing task reaching
	// COMPLETED (LLD 2026-07-12-rag-ingest-producer-success-gate). *bool default-
	// ON (nil → on); explicit false → passthrough. The gate is task-level
	// (see design §12 — the in-memory execution.Status is never COMPLETED).
	RequireProducerSuccess *bool

	// PreviewOnly makes this the executor of one workflow preview (GitHub
	// #992): it runs a PREVIEW task and nothing else, and every other executor
	// refuses one. see previewGate.
	PreviewOnly bool
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		DefaultTimeout:        30 * time.Minute,
		MaxRetries:            3,
		RetryDelay:            30 * time.Second,
		ArtifactStoragePath:   "/var/lib/vornik/artifacts",
		RuntimeImage:          "vornik-agent:latest",
		DelegationDepthLimit:  defaultDelegationDepthLimit,
		DelegationFanOutLimit: defaultDelegationFanOutLimit,
	}
}

// MemoryIndexer is the interface for ingesting task output into project memory.
type MemoryIndexer interface {
	IngestText(ctx context.Context, projectID, taskID, artifactID, sourceName, content string) error
	// PatchScopeByArtifact stamps repo_scope on every chunk produced
	// for the given artifact. The executor calls this after IngestText
	// to retag chunks when the task payload carries a repo_scope
	// (migration 75). Empty repoScope is a no-op.
	PatchScopeByArtifact(ctx context.Context, projectID, artifactID, repoScope string) error
}

// IngestQueueEnqueuer is the producer-side surface of
// project_ingest_queue. The executor enqueues per OUTPUT artifact
// at handleSuccess time; the IngestWorker drains. Nil-safe — when
// no queue repo is wired the executor falls back to the legacy
// synchronous IngestText path so deployments without the
// hardening migration keep working.
type IngestQueueEnqueuer interface {
	Enqueue(ctx context.Context, item *persistence.IngestQueueItem) error
}

// CompletionNotifier is called when a task finishes (success or failure).
type CompletionNotifier interface {
	NotifyTaskCompleted(ctx context.Context, task *persistence.Task, success bool, message string)
}

// SteeringNotifier is called when a task enters a "needs the operator" state
// (AWAITING_INPUT / AWAITING_APPROVAL) so the operator who created it from a
// chat/DM gets pushed a prompt instead of having to watch the UI inbox.
// Satisfied by *steering.Notifier; nil-safe via e.notifySteering.
type SteeringNotifier interface {
	NotifySteeringRequired(ctx context.Context, task *persistence.Task, state string)
}

// Executor runs workflow instances for tasks.
type Executor struct {
	// aiMarker records Art 50(2) ledger rows for harvested agent files
	// (artifacts.go recordHarvestedOutput; GitHub #117).
	aiMarker *aimark.Marker
	config   *Config
	runtime  RuntimeManager
	// toolGrantsWired reports whether mcp__vornik__grant_step_tools is served to
	// agents. Set by the container when the grant store is wired; gates the
	// tool-budget prompt block so agents are never told about a tool they lack.
	toolGrantsWired bool
	// resumeIOTimeout bounds Resume's database calls, which run while it holds
	// e.mu (outcome-quality LLD §S7 #9). Zero means defaultResumeIOTimeout. A
	// test seam.
	resumeIOTimeout time.Duration
	execRepo        ExecutionRepository
	artifactRepo    ArtifactRepository
	artifactStore   ArtifactStore
	taskRepo        TaskRepository
	auditRepo       persistence.ToolAuditRepository
	recoveryEvents  persistence.RecoveryEventRepository
	// skillRepo backs knowledge-skill injection into role context
	// (LLD 2026-07-07-knowledge-skill-store-design). Nil disables
	// injection — roles simply don't receive learned skills.
	skillRepo persistence.SkillRepository
	// dupeChecker gates the post-task distiller against near-duplicates
	// (skill_distiller.go). Optional — nil leaves the exact-name dedup as the
	// only gate, which is what shipped before 2026-09-16 and what produced a
	// catalogue where two thirds of the auto-proposed skills never fired.
	dupeChecker SkillDupeChecker
	// execSkillRepo records which skills were injected into each
	// execution so a successful task can credit a "worked" maturity
	// signal to exactly those skills (learning-loop §D.2). Nil-safe.
	execSkillRepo persistence.ExecutionInjectedSkillRepository
	// distillerLLM powers the server-side skill distiller (learning-loop
	// §E1): a bounded LLM pass over a completed task that may propose a
	// draft skill. Nil disables distillation.
	distillerLLM   chat.Provider
	distillerSpend llmspend.Recorder
	distillLimiter skillDistillLimiter
	// llmUsageRepo READS the ledger for budget env injection; spend BILLS the
	// step. Two jobs, two fields.
	llmUsageRepo    persistence.TaskLLMUsageRepository
	missionLimit    missionLimitChecker // GitHub #1230
	calledSources   calledSourcesRepo   // GitHub #1308
	calledTaintMode func(projectID string) taintlineage.Mode
	subtaskSources  func(projectID string) bool // GitHub #1311
	spend           llmspend.Recorder
	reservRepo      persistence.BudgetReservationRepository
	outcomeRepo     persistence.ExecutionStepOutcomeRepository
	// recallChunks reads which chunks each memory recall of a task returned,
	// so the skill distiller judges a memory_search step by them
	// (taint-lineage design §16, GitHub #858). Nil refuses such a step.
	recallChunks StepRecallReader
	// retryModeFor returns the task retry mode for a failure class (GitHub
	// #123, permanent-failure design §8.3 D1). nil means
	// persistence.TaskRetryModeFor, whose table ships empty; tests set it to
	// flip a class without touching the package table.
	retryModeFor func(class string) persistence.TaskRetryMode
	// stepPromptRepo stores what each step was told at its first model
	// request (step-prompt persistence design). nil disables persistence:
	// outcome rows then carry empty hashes, never an error.
	stepPromptRepo persistence.StepPromptRepository
	notifier       CompletionNotifier
	// completionObservers receive every terminal notification in addition to
	// notifier, and independently of it: notifier is replaced wholesale by
	// the chat subsystems and is nil on a daemon with no chat channel. Used
	// by the companion result(wait_seconds) long-poll (broker design §6).
	completionObservers []CompletionNotifier
	// brokerActions stages and promotes broker write proposals around the
	// COMPLETED transition (broker write-actions design §5.1). nil: off.
	brokerActions persistence.BrokerActionRepository
	// brokerActionNotify is told when a task's proposals are promoted to
	// pending (Telegram notify-only, broker write-actions design §5.3).
	brokerActionNotify    BrokerActionNotifyFunc
	completionObserversMu sync.RWMutex
	steering              SteeringNotifier
	memoryIndexer         MemoryIndexer
	// budgetNotifier receives per-task cost-governor soft-breach + hard-park
	// alerts (LLD 2026-07-24 §3.5/§3.6). Optional — nil no-ops (same pattern
	// as CompletionNotifier). Deduped once per task via taskBudgetWarned.
	budgetNotifier budget.Notifier
	// taskBudgetWarned dedups the soft-breach Notifier event + structured log
	// once per task_id, per daemon lifetime (§3.5 F4). Keyed on task_id alone;
	// spend is monotonic and budget decreases are rejected, so a task can't
	// oscillate down out of soft. A restart clears it (⇒ at most one re-warn);
	// the non-deduped metric is the durable record. Value is unused (presence
	// = warned).
	taskBudgetWarned sync.Map
	// systemHandlers backs the `system` workflow step type (B-7).
	// Populated at executor construction via WithSystemHandlers.
	// Nil-safe: a missing handler surfaces the standard
	// "unknown handler" outcome instead of panicking, so daemons
	// that don't wire the RAG handlers still run agent / gate /
	// approval / plan workflows unchanged.
	systemHandlers *SystemHandlerRegistry

	// ghTokenMu guards ghTokens, the per-installation GitHub App
	// installation-token cache. Tokens are minted on demand for agent
	// outbound (git push / gh) when a task's project sets `github` creds, and
	// reused across the task's steps until near expiry. ghMintFn is the mint
	// implementation (overridable in tests; nil → defaultGitHubMint).
	ghTokenMu sync.Mutex
	ghTokens  map[github.AppIdentity]ghCachedToken
	ghMintFn  func(ctx context.Context, m github.KeyFileMint) (string, time.Time, error)
	// ingestQueue (optional) routes ingestion through the
	// project_ingest_queue → IngestWorker pipeline introduced in
	// Phase 1 of the memory hardening roadmap. Nil falls back to
	// synchronous IngestText (legacy path).
	ingestQueue IngestQueueEnqueuer
	// ingestEnqueueFallbackRecorder (optional) is bumped whenever
	// the queue Enqueue fails and ingestOutputArtifacts falls back
	// to the legacy synchronous indexer. Lets the container surface
	// the fallback in a metric without making memory.* a direct
	// executor dependency.
	ingestEnqueueFallbackRecorder func(projectID string)
	// memoryProjectFor maps a task's project to the project whose memory it
	// writes (agent-administered design part 24 §24.2, #920); nil: itself.
	memoryProjectFor func(projectID string) string
	// counterfactualStamper stamps a replay's provenance on the execution
	// row just created (GitHub #912); nil outside Postgres.
	counterfactualStamper CounterfactualStamper
	// handOverFirer starts a hand_over's target (part 24 §24.3, #920); nil:
	// hand-overs are counted failed and logged.
	handOverFirer HandOverFirer
	// agentHealth (optional) is the per-model circuit breaker for
	// agent-container LLM calls (LLD 2026-07-12-agent-llm-health-breaker).
	// Nil = the gate is a passthrough (byte-identical to pre-breaker
	// behaviour); a non-nil registry fast-fails-over a sick model to the
	// role's modelFallback instead of burning the infra-retry ladder.
	agentHealth *agenthealth.Registry
	// retryHold carries a failed attempt's retry hold to the scheduler
	// (permanent-failure design §8.8 D2): when the agent circuit that
	// rejected it can next admit a call. See retry_hold.go.
	retryHold retryHolds
	// tradingOrderRepo (optional) lets the executor inject a
	// "recent activity" block into the strategist's prompt so
	// next-tick reasoning has structured context (last 24h
	// fills, cancels, refusals) without depending on the LLM
	// remembering to call memory_search. Nil-safe: a nil repo
	// just disables the injection.
	tradingOrderRepo persistence.TradingOrderRepository
	// tradingFunnelRepo (optional) records the strategist's entry funnel and
	// its forward outcomes (GitHub #596). Nil records nothing.
	tradingFunnelRepo persistence.FunnelRepository
	// tradingBenchmarkRepo (optional) records benchmark (SPY) session
	// closes from the pre-warm's bars (GitHub #597). Nil records nothing.
	tradingBenchmarkRepo persistence.BenchmarkCloseRepository
	// tradingShadowRepo (optional) records the rule engine's shadow decision
	// (GitHub #598). Nil records nothing.
	tradingShadowRepo persistence.ShadowDecisionRepository
	workflows         WorkflowResolver
	// circuitBreaker (optional) auto-pauses a project's autonomy
	// when the rolling failure count crosses the configured
	// threshold. Nil disables the breaker — preserves the
	// pre-feature behaviour for deployments that don't enable it.
	circuitBreaker *circuitBreaker
	metrics        *Metrics
	pricing        *pricing.Table
	// livePub broadcasts per-execution events to subscribers on
	// /api/v1/executions/{id}/live (Feature #3). Nil-safe — the
	// executor's tap helpers no-op when the publisher isn't
	// wired, so existing deployments without the live surface
	// keep their current behaviour.
	livePub livepubsub.Publisher
	// hintRepo lets the executor consume operator-injected
	// hints at step boundaries (Feature #3 Phase C). Nil-safe —
	// when not wired, hint consumption is skipped silently.
	hintRepo persistence.ExecutionHintRepository
	// cpcRepo backs the call_project step type (Phase A of
	// inter-project orchestration; LLD https://docs.vornik.io
	// inter-project-orchestration-design.md). Nil-safe — when
	// not wired, the call_project handler fails the step with
	// a CROSS_PROJECT_DISABLED message. Postgres-only in v1
	// (the SQLite repo branch leaves the field nil).
	cpcRepo persistence.CrossProjectCallRepository
	// spawnRepo backs the spawn_project step type (Phase B).
	// Same nil-safe contract as cpcRepo. Postgres-only in v1.
	spawnRepo persistence.ProjectSpawnRepository
	// templateCatalog gives the spawn handler read-only access
	// to the project-templates manifests + the renderer. Same
	// catalog the gallery handler uses; loaded once at daemon
	// boot. Nil-safe — spawn handler returns
	// CROSS_PROJECT_DISABLED when missing.
	templateCatalog spawnTemplateCatalog
	// spawnModelCheck checks a spawned template's swarm models before any
	// file is written (GitHub #881). Nil: not checked.
	spawnModelCheck func(ctx context.Context, models []string) error
	// configsDir is the daemon's writable configs root (the
	// parent of configs/projects/, configs/swarms/, etc.).
	// The spawn handler writes rendered template output below
	// this path. Empty disables spawn (handler returns
	// CROSS_PROJECT_DISABLED with the missing-dir reason).
	configsDir string
	// registryReloader triggers a registry stage-validate-
	// activate cycle so a freshly-spawned project becomes
	// resolvable immediately (e.g. a downstream call_project
	// step in the same workflow can target it). Nil disables
	// — the file watcher's 5-second poll picks up the new YAML
	// anyway; the synchronous reload is a freshness
	// optimisation, not a correctness requirement.
	registryReloader registryReloader
	// adminAuditRepo writes one row per CPC create, CPC
	// resolve, and project spawn (Phase C observability;
	// LLD §9.4). Nil disables — the lineage rows
	// (cross_project_calls + project_spawns) still serve as
	// the durable record; the audit log is the cross-cutting
	// "who did what when" view operators query from
	// /ui/admin/audit.
	adminAuditRepo persistence.AdminAuditRepository
	// callReceivedDedup tracks executions that have already
	// emitted cross_project_call_received (Phase D §9.1) so a
	// retry / scheduler recovery doesn't re-emit. Per-process
	// state — the event is informational; a daemon restart re-
	// emitting once is acceptable. Lazy-initialised at construct
	// time below.
	callReceivedDedup *liveCallReceivedTracker
	// contextSourceByExecution caches the canonical-context
	// source (dot_autonomy / plain_autonomy / mixed / "") per
	// execution so the step-outcome recorder can stamp the
	// context_source column without re-walking the workspace.
	// Populated at workspace prep; consulted at outcome write.
	// Per-process state — a daemon restart leaves rows with
	// empty context_source until the next step prep runs.
	contextSourceByExecution sync.Map
	// inFlightSteps holds, per execution id, the agent step running now
	// (stepoutcome.InFlightStep): set by executeAgentStep once the model is
	// resolved, deleted by its defer after the step's own row. The watchdog
	// reads it to record the step it fails as stuck (outcome-quality §S8.8,
	// GitHub #369). Per-process: an execution run elsewhere, or abandoned by
	// a restart, is not in it.
	inFlightSteps sync.Map
	// schemaRegistry validates result envelopes' `data` field
	// against the registered JSON-Schema body (Phase D follow-
	// on; LLD §4.2 + §5.3). Nil disables schema validation —
	// the resolve hook falls through to envelope-shape
	// validation only.
	schemaRegistry schemaValidator
	// secretsDetector scans agent output + container logs at the
	// boundary where they enter vornik's persistence + display
	// stores. Per-checkpoint action policy (redact / detect /
	// block) lives in secretsActions; resolved at construction.
	// Nil disables the layer (tests, opted-out deployments).
	secretsDetector secrets.Detector
	secretsActions  map[string]secrets.Action
	// secretRedactionAudit durably records redaction events (one row per
	// finding type) so the task-detail badge + `vornikctl secrets
	// scan-history` have a source (secret-leak Phase 3). Best-effort:
	// a record failure logs and never fails the step. Nil disables
	// recording (the redaction still happens; only the audit row is lost).
	secretRedactionAudit persistence.SecretRedactionAuditRepository
	// secretsTrustedOutputTools holds tool-name prefixes whose tool-audit
	// OUTPUT is exempt from HEURISTIC (generic_kv / entropy) redaction. These
	// are tools whose output is a trusted daemon-proxied response the agent
	// cannot forge (e.g. mcp__pages__pages_publish, whose result carries
	// an operator-facing viewing password). Strong, prefix-anchored credential
	// patterns (openai/anthropic/github/aws/jwt/…) STILL redact even here, and
	// the tool INPUT (agent-supplied) is always fully scanned — so this is not
	// a labeled-exfil channel. Empty (default) = no exemption. Config:
	// secrets.trusted_output_tools.
	secretsTrustedOutputTools []string
	// toolCredentialMappings maps a trusted tool to a field in its structured
	// output carrying an operator-facing access credential to capture
	// (credential carryover; see tool_credentials.go). taskCredentialRepo is
	// the store. Both must be set (WithToolCredentials) for capture to run;
	// empty/nil = no capture (default). A value matching a STRONG credential
	// pattern is never captured — it always redacts.
	toolCredentialMappings []ToolCredentialMapping
	taskCredentialRepo     persistence.TaskCredentialRepository
	// hallucinationDetector scans the agent's result.json prose
	// after each step against a grounding context built from the
	// step's tool_audit_log + artifact list. Signals are
	// persisted on the step outcome row; High-severity findings
	// fail the step so the existing retry path picks it up.
	// Nil disables Phase 1 detection — preserves pre-feature
	// behaviour for deployments that opt out.
	hallucinationDetector *hallucination.Detector
	// hallucinationMetrics observes Phase 1 detector emissions.
	// Nil-safe; the executor still blocks on High signals when
	// metrics is unset.
	hallucinationMetrics *hallucination.Metrics
	// stepOutcomeChain is the executor.step_outcome point (pipeline_points.go),
	// built on first use by stepOutcomePoint().
	stepOutcomeChain *pipeline.Decide[*StepOutcome]
	stepOutcomeOnce  sync.Once
	// instinctMetrics is the instinct subsystem metrics sink, shared with
	// the instinct worker. The executor bumps vornik_instinct_applications_total
	// when it surfaces a learned recovery remediation (slice 7). Nil-safe:
	// an executor without it records the application row but emits no
	// counter. Set via SetInstinctMetrics so observability can be wired
	// after construction, in any order.
	instinctMetrics *observability.InstinctMetrics
	// judgeRunner runs the Phase 3 LLM-as-judge after a task
	// reaches its terminal status. Per-project opt-in via
	// project.HallucinationJudge.Enabled; nil disables Phase 3
	// entirely (no judge runs regardless of project config).
	//
	// Held as an interface (rather than the concrete
	// *hallucination.JudgeRunner) so handleFailure tests can
	// wire a recording stub without standing up the runner's
	// full repo dependency graph. *hallucination.JudgeRunner
	// trivially satisfies the interface.
	judgeRunner judgeRunnerInterface
	// Phase 25 — conversational task lifecycle.
	// taskMessageRepo + persistTaskRepo let the executor write
	// checkpoint / external_wait / closure_request messages and
	// flip the task to AWAITING_INPUT / AWAITING_EXTERNAL when
	// the lead emits a non-continue outcome. Both nil-safe — when
	// not wired, the executor only handles the legacy plan shape
	// (outcome=continue) and falls through to error on other kinds.
	taskMessageRepo    persistence.TaskMessageRepository
	taskScratchpadRepo persistence.TaskScratchpadRepository
	persistTaskRepo    persistence.TaskRepository // distinct from taskRepo (interface narrower)
	runLeases          persistence.TaskLeaseTaker // nil: runs outside a dispatch hold no lease (tests)
	node               Node
	// instinctRepo is the (advisory) continuous-learning instinct
	// repository, Consumer A (slice 3). When wired AND
	// instinctPlaybooks is true, the lead's RECOVERY_CONTEXT block is
	// augmented with worker-mined "similar failures here resolved by …"
	// remediations and an InstinctApplication row is recorded. Both nil/
	// false-safe: with either off the recovery prompt is byte-for-byte
	// identical to today (the static alternatives table only). Read-mostly:
	// the only write is the application/feedback row, never the audit spine.
	instinctRepo      persistence.InstinctRepository
	instinctPlaybooks bool
	// instinctBudgetResolver is the contracts.InstinctBudgetResolver injected
	// from the service layer (EE wires a real impl; CE wires nil). Nil means
	// "no learned tier" — the executor falls back to its default budget exactly
	// as today (same as the ok==false path). Set via WithInstinctBudgetResolver.
	instinctBudgetResolver contracts.InstinctBudgetResolver
	// instinctToolBudget gates the Slice-4 active budget consumer: when on
	// AND instinctBudgetResolver is non-nil, LearnedTier is consulted on the
	// absent-verdict path to supply a learned complexity tier to
	// toolbudget.Resolve. An explicit planner verdict always wins — this only
	// fills the gap. Default false: budget instincts are mined and surfaced
	// advisory but never change a budget.
	instinctToolBudget bool
	// instinctAutoApply (v2) gates prompt-level auto-apply: when on, a
	// surfaced recovery remediation that clears the confidence floor (and the
	// optional error-class allowlist) is rendered as a DIRECTIVE rather than
	// advisory and its application row is recorded 'auto_applied' instead of
	// 'ignored'. Zero value = off (advisory only), so behaviour is unchanged
	// unless an operator opts in via instinct.consumers.auto_apply.
	instinctAutoApply autoApplyConfig

	// instinctRetryExploration gates retry exploration (GitHub #1062 A):
	// a candidate lesson with fix text shown, or withheld by the holdout,
	// on a step retry. exploredShown remembers which lessons were already
	// shown, for the first-show audit log.
	instinctRetryExploration bool
	// untrustedCounterfactual remembers the tasks whose ignored counterfactual
	// block was logged (#1073), so each is logged once.
	untrustedCounterfactual sync.Map
	// lessonAdmission, when set, restricts retry exploration to lessons
	// replays admitted (#1069 §2.3; instinct.admission.replay_verified).
	lessonAdmission persistence.InstinctReplayRepository
	exploredShown   sync.Map
	// apiKeyMinter mints a scoped per-task bearer key before the
	// container starts and revokes it after the step finishes (both
	// success and failure paths). Nil disables per-task keys — the
	// static VORNIK_API_KEY from AgentLLMEnv passes through unchanged,
	// preserving the pre-feature behaviour for sqlite/dev deployments.
	apiKeyMinter APIKeyMinter
	tracer       trace.Tracer
	logger       zerolog.Logger

	// mu protects activeExecutions map.
	mu sync.Mutex

	// activeExecutions tracks currently running executions.
	activeExecutions map[string]*executionHandle

	// pauseClaims records pauses that have been DECIDED but whose database
	// writes may not have landed yet, keyed by task id. Guarded by claimMu,
	// NOT by mu — see the locking note in pause_claim.go.
	pauseClaims map[string]string
	claimMu     sync.Mutex

	// testHookAfterShutdownSnapshot is a test-only seam; see its call
	// site in Shutdown. Always nil in production.
	testHookAfterShutdownSnapshot func()

	// workspaceLock serializes git operations per-project. It is the
	// SAME shared *workspacelock.Locker the service container injects
	// into the UI artifact-delete path and the API (git-over-HTTPS)
	// server, so every workspace writer on this node is mutually
	// exclusive per project ("lock-on-mutation"). NewWithOptions sets a
	// fallback workspacelock.New() when none is injected; struct-literal
	// constructions (tests) get one lazily via wsLock(). Always reach it
	// through wsLock(), never directly.
	workspaceLock *workspacelock.Locker
	// backlogStore is the process-wide BACKLOG.md store; nil = unlocked
	// failed-terminal checkpoint (WithBacklogStore).
	backlogStore *backlogfile.Store

	// ctx and cancel control execution lifecycle.
	ctx    context.Context
	cancel context.CancelFunc

	// wg tracks in-flight runExecution goroutines so Stop() can wait.
	wg sync.WaitGroup

	// shuttingDown signals that a graceful shutdown is in progress.
	// New ExecuteWithContext calls reject so the scheduler doesn't
	// hand us more work mid-pause. Set by Shutdown(); cleared on
	// next process start (the field is on the Executor instance,
	// which doesn't survive a restart).
	shuttingDown bool
	// reachVerifier refuses an agent workflow whose reach is not the
	// approved one (agent-administered Vornik §7.6). Nil = not wired.
	reachVerifier ReachVerifier
	// modelReachVerifier refuses an agent role's model whose destination the
	// namespace has not approved (agent-administered design §18.6 item 2),
	// before every attempt of a step.
	modelReachVerifier ModelReachVerifier
	// egressDetector and egressRecord scan an agent project's proposed
	// arguments at staging (agent-administered Vornik plan P5.3). A nil
	// detector refuses agent proposals (fail closed).
	egressDetector secrets.Detector
	egressRecord   func(surface, projectID, what string, fs []egressscan.Finding, action secrets.Action)
}

// WithEgressScan wires the egress secret scan for agent proposals (P5.3).
func WithEgressScan(d secrets.Detector, record func(surface, projectID, what string, fs []egressscan.Finding, action secrets.Action)) Option {
	return func(e *Executor) { e.egressDetector, e.egressRecord = d, record }
}

// ReachVerifier judges the objects an execution will actually run: the
// plan's project, swarm and workflow, which for a resumed execution is the
// pinned snapshot, not the live registry (review 20261002-a048 F2).
type ReachVerifier func(ctx context.Context, p *registry.Project, sw *registry.Swarm, wf *registry.Workflow) error

// wsLock returns the per-project workspace lock, lazily allocating a private
// fallback when the executor was built without one (struct-literal
// constructions in tests bypass NewWithOptions, which otherwise installs the
// fallback / container-injected shared instance). Production always goes
// through NewWithOptions + WithWorkspaceLock, so the lazy branch is a
// test-only safety net. Allocation is guarded by e.mu so concurrent first
// calls agree on one instance.
func (e *Executor) wsLock() *workspacelock.Locker {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.workspaceLock == nil {
		e.workspaceLock = workspacelock.New()
	}
	return e.workspaceLock
}

// schemaValidator is the narrow surface the resolve hook needs
// from *schemaregistry.Registry. Decoupled so tests can inject
// a fake without touching the on-disk loader.
type schemaValidator interface {
	HasSchema(id string) bool
	Validate(id string, envelope any) error
}

// executionHandle tracks an active execution.
type executionHandle struct {
	taskID      string
	projectID   string
	containerID string
	startedAt   time.Time
	cancel      context.CancelFunc
	// ctx holds the execution context with trace span
	ctx context.Context
	// recovered is true when this execution was started by the
	// post-restart recovery path (Recover → recoverExecution),
	// not by the live scheduler dispatch (ExecuteWithContext).
	// The distinction matters at finish time: recovered
	// executions have NO scheduler.dispatchViaExecutor goroutine
	// watching them, so when their runExecution returns, nobody
	// calls scheduler.TaskCompleted to release the lease + flip
	// the task from RUNNING to QUEUED/FAILED. Without the flag
	// the task stays RUNNING in the DB until the recovery loop's
	// 90-second idle-grace window expires (observed
	// 2026-05-07: task task_20260507204558_88382830f8da1aaf
	// stuck RUNNING for 3+ minutes after its 10th attempt
	// failed during a daemon restart). cleanupExecution reads
	// this flag and self-releases when set.
	recovered bool
	// resumed is true for a run that Executor.Resume started. No dispatch
	// watches it either, unless the one that watched the paused run is still
	// there, and then the task is under that one's lease (GitHub #1427).
	resumed bool
	// leaseID is the lease this run works under: its dispatch's, or the one a
	// recovered or resumed run took itself. Guarded by e.mu.
	leaseID string
	// attempt is the task's attempt this run was started for.
	attempt int
	// lost is true once another node has, or may have, the task: this run
	// writes nothing more (run_lease.go). Guarded by e.mu.
	lost bool
	// again is true while releaseAgain repeats this ended run's release.
	again bool
	// continues is true when this run goes on with an execution that was
	// interrupted, so it works in the worktree it left (design 06 §9.9 W1).
	continues bool
	// endTold is true once somebody took over telling people that the task
	// ended: a cancel (ClaimEndNotice) or handleCancelled, whichever is
	// first. Guarded by e.mu.
	endTold bool
}

// ArtifactStore persists generated files into the artifact store
// and reads them back. Retrieve was added when the executor started
// routing artifact reads through the backend-aware Store (so S3
// deployments work as well as filesystem) — phase 4 storage
// abstraction follow-up.
type ArtifactStore interface {
	Store(ctx context.Context, projectID, executionID, taskID, name, sourcePath string) (*persistence.Artifact, error)
	// StoreFile stores the bytes of an already-open descriptor. The step-
	// output harvest uses it so the store never re-opens a path an agent
	// can change (GitHub #359, 15-artifact-store.md §13.3 H3).
	StoreFile(ctx context.Context, projectID, executionID, taskID, name string, src *os.File) (*persistence.Artifact, error)
	Retrieve(ctx context.Context, artifactID string) ([]byte, error)
	// StoreInput copies a file into a project as an input of a task to come,
	// with the scan for secrets an upload gets.
	StoreInput(ctx context.Context, projectID, name, sourcePath string) (*persistence.Artifact, error)
}

// WorkflowResolver provides read-only access to project, swarm, and workflow config.
type WorkflowResolver interface {
	GetProject(id string) *registry.Project
	GetSwarm(id string) *registry.Swarm
	GetWorkflow(id string) *registry.Workflow
}

// Option is a functional option for configuring the Executor.
type Option func(*Executor)

// resolveBacklogFile returns the abs path of the project's configured backlog
// file (the protected shared-state file discardFailedTaskResidue leaves
// untouched and autoCommitTrackedChangesOnly checkpoints), or "" when the
// project has no backlog file / is non-autonomy / the path is invalid. Reuses
// the autonomy manager's traversal-safe resolution verbatim
// (manager.go:1228-1257): ResolveBacklogFilePath + safepath.JoinProject — never
// a raw filepath.Join on a config string (design R3, registry.go:318).
func resolveBacklogFile(workflows WorkflowResolver, workspacePath, projectID string) string {
	if workflows == nil || projectID == "" || workspacePath == "" {
		return ""
	}
	proj := workflows.GetProject(projectID)
	if proj == nil {
		return ""
	}
	rel := proj.ResolveBacklogFilePath()
	if rel == "" {
		return ""
	}
	abs, err := safepath.JoinProject(workspacePath, projectID, rel)
	if err != nil {
		return "" // traversal rejected — fall back to "no protected file"
	}
	return abs
}

// WithMemoryProjectResolver sets the project whose memory a task's outputs
// and inputs are ingested into (part 24 §24.2 A2, #920).
func WithMemoryProjectResolver(f func(projectID string) string) Option {
	return func(e *Executor) { e.memoryProjectFor = f }
}

// memoryProject is the project whose memory projectID's tasks write.
func (e *Executor) memoryProject(projectID string) string {
	if e.memoryProjectFor == nil {
		return projectID
	}
	return e.memoryProjectFor(projectID)
}

// WithWorkspaceLock injects the shared per-project workspace lock. The service
// container builds ONE *workspacelock.Locker and passes the SAME instance here
// and into the UI + API servers, so every workspace writer on this node is
// mutually exclusive per project. When this option is omitted the constructor
// falls back to a private workspacelock.New() (correct in isolation; only the
// container-injected shared instance gives cross-subsystem exclusion).
func WithWorkspaceLock(l *workspacelock.Locker) Option {
	return func(e *Executor) {
		if l != nil {
			e.workspaceLock = l
		}
	}
}

// WithBacklogStore injects the process-wide backlogfile.Store (the SAME
// instance the deposit handler and the autonomy manager use), so the
// failed-terminal backlog checkpoint commits BACKLOG.md under the mutex every
// writer of it takes (workspace-state hygiene design §4.2b). Omitted: the
// checkpoint runs unlocked.
func WithBacklogStore(s *backlogfile.Store) Option {
	return func(e *Executor) { e.backlogStore = s }
}

// backlogLock returns the lock the failed-terminal checkpoint runs under for
// projectID, or nil (unlocked) when no Store is wired.
func (e *Executor) backlogLock(projectID string) func(func()) {
	if e.backlogStore == nil {
		return nil
	}
	return func(fn func()) { e.backlogStore.WithLock(projectID, fn) }
}

// WithToolAuditRepository sets the tool audit log repository.
func WithToolAuditRepository(repo persistence.ToolAuditRepository) Option {
	return func(e *Executor) {
		e.auditRepo = repo
	}
}

// WithSystemHandlers wires the executor's SystemHandlerRegistry
// (B-7). Daemons that include the document-ingest workflow pass
// a populated registry (rag.extract + rag.index); daemons that
// don't can pass nil — the `system` step type still validates,
// but executing an unregistered handler surfaces a clear
// "unknown handler" outcome instead of panicking.
func WithSystemHandlers(reg *SystemHandlerRegistry) Option {
	return func(e *Executor) {
		e.systemHandlers = reg
		if e.metrics != nil {
			e.metrics.SetSystemHandlers(reg)
		}
	}
}

// WithConversationalLifecycle wires the repositories the executor
// needs to consume the lead's outcome envelope (Phase 25 of the
// conversational task lifecycle). Both repos must be non-nil for
// the path to activate — partial wiring leaves the legacy
// plan-only handling in place.
func WithConversationalLifecycle(
	msgRepo persistence.TaskMessageRepository,
	scratchpad persistence.TaskScratchpadRepository,
	taskPersistRepo persistence.TaskRepository,
) Option {
	return func(e *Executor) {
		e.taskMessageRepo = msgRepo
		e.taskScratchpadRepo = scratchpad
		e.persistTaskRepo = taskPersistRepo
	}
}

// WithLLMUsageRepository sets the per-step LLM usage persistence repo. A nil
// repo disables DB writes — Prometheus metrics still fire, the UI spend panel
// just shows "n/a" because there's no row to drill into.
// WithSpend wires the recorder that BILLS each step (source workflow_step).
func WithSpend(r llmspend.Recorder) Option {
	return func(e *Executor) { e.spend = r }
}

// WithLLMUsageRepository wires the ledger for budget READS.
func WithLLMUsageRepository(repo persistence.TaskLLMUsageRepository) Option {
	return func(e *Executor) {
		e.llmUsageRepo = repo
	}
}

// WithBudgetReservationRepository sets the budget-reservation ledger so the
// executor settles a task's in-flight reservation when it reaches a terminal
// state (trading-hardening §1). A nil repo disables settlement here — the
// watchdog's terminal-and-stale sweep is the backstop that still reaps the
// reservation, so this is purely a latency optimization (settle promptly vs.
// at the next sweep).
func WithBudgetReservationRepository(repo persistence.BudgetReservationRepository) Option {
	return func(e *Executor) {
		e.reservRepo = repo
	}
}

// settleBudgetReservation drops a terminated task's in-flight budget
// reservation so it stops counting against the project's hard cap. Best
// effort + idempotent: logs and moves on if it fails (the watchdog sweep is
// the backstop), and a no-op when no reservation repo is wired or the task
// never reserved.
func (e *Executor) settleBudgetReservation(ctx context.Context, taskID string) {
	if e == nil || taskID == "" {
		return
	}
	// Per-task cost governor (impl review M1): drop the soft-breach dedup flag
	// when the task reaches a terminal state so the in-memory map doesn't grow
	// unbounded over the daemon's lifetime. This runs at every terminal site
	// (handleSuccess / handleFailure). Safe on tasks that never breached soft.
	e.taskBudgetWarned.Delete(taskID)
	if e.reservRepo == nil {
		return
	}
	if _, err := e.reservRepo.SettleByTask(ctx, taskID, time.Now().UTC()); err != nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).
			Msg("budget reservation settle failed — watchdog sweep will reap it")
	}
}

// WithStepOutcomeRepository sets the per-step outcome repo. A nil repo
// disables outcome tracking — executions still run, the execution_step_outcomes
// table just stays empty for those runs. All writes in this package guard on
// e.outcomeRepo != nil so Phase-2 bring-up can roll out independent of the
// repo wiring.
func WithStepOutcomeRepository(repo persistence.ExecutionStepOutcomeRepository) Option {
	return func(e *Executor) {
		e.outcomeRepo = repo
	}
}

// StepRecallReader is the one read the skill distiller needs from the memory
// retrieval audit (GitHub #858).
type StepRecallReader interface {
	StepRecallChunks(ctx context.Context, taskID string) ([]persistence.StepRecallChunk, error)
}

// WithStepRecallReader wires the memory retrieval audit for the skill
// distiller's judgement of memory_search steps (taint-lineage design §16).
func WithStepRecallReader(r StepRecallReader) Option {
	return func(e *Executor) {
		e.recallChunks = r
	}
}

// WithStepPromptRepository wires the content-addressed step-prompt store. The
// container hands in auditredact's decorator, so every part is scanned before
// it is stored; a nil repo leaves outcome rows with empty hashes.
func WithStepPromptRepository(repo persistence.StepPromptRepository) Option {
	return func(e *Executor) {
		e.stepPromptRepo = repo
	}
}

// WithInstinctPlaybooks wires the continuous-learning instinct
// repository so the lead's RECOVERY_CONTEXT block can be augmented with
// worker-mined recovery remediations (Consumer A, slice 3). enabled
// mirrors the instinct.consumers.failure_playbooks gate; the container
// passes false (and/or a nil repo) whenever the gate is off, so the
// recovery prompt stays byte-for-byte identical to today. Advisory only:
// the overlay never auto-pivots recovery — the operator still approves.
func WithInstinctPlaybooks(repo persistence.InstinctRepository, enabled bool) Option {
	return func(e *Executor) {
		e.instinctRepo = repo
		e.instinctPlaybooks = enabled
	}
}

// WithInstinctRetryExploration gates retry exploration (GitHub #1062 A;
// instinct layer design, amendment 2026-12-09 #1062 A). The container passes
// instinct.enabled AND instinct.consumers.retry_exploration; off, no step
// retry reads or writes anything and every prompt is unchanged.
// WithLessonAdmission restricts retry exploration to replay-admitted lessons
// (#1069 §2.3). nil leaves exploration as it was.
func WithLessonAdmission(repo persistence.InstinctReplayRepository) Option {
	return func(e *Executor) { e.lessonAdmission = repo }
}

func WithInstinctRetryExploration(enabled bool) Option {
	return func(e *Executor) {
		e.instinctRetryExploration = enabled
	}
}

// WithInstinctBudgetResolver injects the contracts.InstinctBudgetResolver used
// by the Slice-4 active budget consumer. A nil resolver means "no learned tier"
// — the executor falls back to its default budget (same as today's Community
// behaviour). EE wires a real impl; CE wires nil (or omits the call entirely).
func WithInstinctBudgetResolver(r contracts.InstinctBudgetResolver) Option {
	return func(e *Executor) {
		e.instinctBudgetResolver = r
	}
}

// WithInstinctToolBudget gates the Slice-4 active budget consumer. When
// enabled is true AND a non-nil instinctBudgetResolver is wired (via
// WithInstinctBudgetResolver), LearnedTier is consulted on the absent-verdict
// path to supply a learned complexity tier to toolbudget.Resolve. An explicit
// planner verdict always wins.
func WithInstinctToolBudget(enabled bool) Option {
	return func(e *Executor) {
		e.instinctToolBudget = enabled
	}
}

// autoApplyConfig is the executor-side view of instinct.consumers.auto_apply.
type autoApplyConfig struct {
	enabled         bool
	minConfidence   float64
	minCleanSupport int                 // 0 = off (support/contradict ignored)
	allowedClasses  map[string]struct{} // empty = all classes eligible
}

// eligible reports whether a remediation qualifies for prompt-level
// auto-apply. The clean-support gate (minCleanSupport > 0) requires at least
// minCleanSupport corroborations AND zero contradictions on top of the
// confidence floor — this lets a lowered confidence bar stay safe by demanding
// enough clean evidence, and rejects a decayed-but-now-mixed instinct even
// when its confidence still clears the floor (instinct-auto-apply supply
// design, 2026-06-23). support/contradict are the remediation's CURRENT row
// tallies; minCleanSupport == 0 preserves the pre-supply behaviour exactly.
func (c autoApplyConfig) eligible(confidence float64, support, contradict int, errorClass string) bool {
	if !c.enabled || confidence < c.minConfidence {
		return false
	}
	if c.minCleanSupport > 0 && (support < c.minCleanSupport || contradict > 0) {
		return false
	}
	if len(c.allowedClasses) == 0 {
		return true
	}
	_, ok := c.allowedClasses[errorClass]
	return ok
}

// WithInstinctAutoApply wires the v2 prompt-level auto-apply gate. enabled
// off (the default) keeps learned remediations advisory. minConfidence <= 0
// with enabled is treated as the 0.85 default. minCleanSupport > 0 adds the
// clean-evidence gate (>= minCleanSupport corroborations AND zero
// contradictions); 0 leaves it off (pre-supply behaviour). allowedClasses
// empty = every class meeting the floor is eligible.
func WithInstinctAutoApply(enabled bool, minConfidence float64, minCleanSupport int, allowedClasses []string) Option {
	return func(e *Executor) {
		if enabled && minConfidence <= 0 {
			minConfidence = 0.85
		}
		if minCleanSupport < 0 {
			minCleanSupport = 0
		}
		var set map[string]struct{}
		if len(allowedClasses) > 0 {
			set = make(map[string]struct{}, len(allowedClasses))
			for _, c := range allowedClasses {
				if c != "" {
					set[c] = struct{}{}
				}
			}
		}
		e.instinctAutoApply = autoApplyConfig{
			enabled:         enabled,
			minConfidence:   minConfidence,
			minCleanSupport: minCleanSupport,
			allowedClasses:  set,
		}
	}
}

// WithSecrets wires the secret-leak detector + the per-checkpoint
// action map. Both nil disables the secrets layer entirely
// (tests, opt-out deployments) — callers that pre-resolved
// actions hand them in here so the executor doesn't re-walk
// the operator config every step.
func WithSecrets(d secrets.Detector, actions map[string]secrets.Action) Option {
	return func(e *Executor) {
		e.secretsDetector = d
		e.secretsActions = actions
	}
}

// WithSecretRedactionAudit wires the redaction-event recorder (secret-leak
// Phase 3). Optional and additive to WithSecrets — nil leaves recording
// off (redaction still happens; only the durable audit row is skipped).
func WithSecretRedactionAudit(repo persistence.SecretRedactionAuditRepository) Option {
	return func(e *Executor) {
		e.secretRedactionAudit = repo
	}
}

// WithSecretsTrustedOutputTools sets the tool-name prefixes whose tool-audit
// OUTPUT is exempt from heuristic (generic_kv/entropy) redaction. See the
// secretsTrustedOutputTools field. Additive to WithSecrets; empty = no change.
func WithSecretsTrustedOutputTools(tools []string) Option {
	return func(e *Executor) {
		e.secretsTrustedOutputTools = tools
	}
}

// WithTradingOrderRepo wires the trading_orders read repo so
// the executor can build a structured "recent activity" block
// for the strategist's prompt. Nil disables the injection;
// non-trading workflows are unaffected (the block builder
// short-circuits when no recent rows exist).
func WithTradingOrderRepo(r persistence.TradingOrderRepository) Option {
	return func(e *Executor) {
		e.tradingOrderRepo = r
	}
}

// WithTradingFunnelRepo wires the entry-funnel store (GitHub #596). Nil
// disables recording; trading behaviour is unaffected either way.
func WithTradingFunnelRepo(r persistence.FunnelRepository) Option {
	return func(e *Executor) {
		e.tradingFunnelRepo = r
	}
}

// WithTradingBenchmarkRepo wires the benchmark-close store (GitHub #597).
func WithTradingBenchmarkRepo(r persistence.BenchmarkCloseRepository) Option {
	return func(e *Executor) {
		e.tradingBenchmarkRepo = r
	}
}

// WithTradingShadowRepo wires the rule engine's shadow record (GitHub #598).
func WithTradingShadowRepo(r persistence.ShadowDecisionRepository) Option {
	return func(e *Executor) {
		e.tradingShadowRepo = r
	}
}

// WithAPIKeyMinter wires the per-task API-key lifecycle into the
// executor. When set, startContainer mints a scoped key for each
// container run and the step teardown revokes it — so a
// prompt-injected agent holds one project's key for one task's
// lifetime only. Nil (the default) leaves the static
// AgentLLMEnv["VORNIK_API_KEY"] untouched (sqlite/dev posture).
func WithAPIKeyMinter(m APIKeyMinter) Option {
	return func(e *Executor) {
		e.apiKeyMinter = m
	}
}

// WithHallucinationDetector wires the Phase 1 claim-grounding
// detector. Nil disables the layer — preserves the pre-feature
// behaviour for opt-out deployments. The detector runs after
// verifyClaimedFiles on every agent step; signals land on the
// step's outcome row, and High-severity signals fail the step
// so the existing scheduler retry path picks it up.
func WithHallucinationDetector(d *hallucination.Detector) Option {
	return func(e *Executor) {
		e.hallucinationDetector = d
	}
}

// WithHallucinationMetrics wires the Prometheus sink so each Phase
// 1 detector emission on a step bumps a counter labelled by
// severity + detector name. Nil-safe.
func WithHallucinationMetrics(m *hallucination.Metrics) Option {
	return func(e *Executor) {
		e.hallucinationMetrics = m
	}
}

// ModelReachVerifier judges the model an agent role is about to run on:
// the project, the role, and the effective model (after any payload
// override). Nil means it may run.
type ModelReachVerifier func(ctx context.Context, projectID, role, model string) error

// SetModelReachVerifier installs the agent role model check (§18.6 item 2).
func (e *Executor) SetModelReachVerifier(f ModelReachVerifier) {
	e.modelReachVerifier = f
}

// SetReachVerifier installs the agent reach check, run after plan
// resolution and again before each retry (agent-administered Vornik §7.6).
func (e *Executor) SetReachVerifier(f ReachVerifier) {
	e.reachVerifier = f
}

// checkReach runs the reach verifier on the plan, or returns nil when none
// is wired.
func (e *Executor) checkReach(ctx context.Context, plan *executionPlan) error {
	if e.reachVerifier == nil || plan == nil || plan.project == nil || plan.workflow == nil {
		return nil
	}
	if err := e.reachVerifier(ctx, plan.project, plan.swarm, plan.workflow); err != nil {
		// A refusal that carries its own class (the credential-completeness
		// gate's SETUP_INCOMPLETE, design §19.8 F4) keeps it.
		// Only that class: every other refusal stays REACH_NOT_APPROVED
		// (review 20261003-6b46 F3).
		var classed interface{ FailureClass() string }
		if errors.As(err, &classed) && classed.FailureClass() == persistence.TaskFailureClassSetupIncomplete {
			return err
		}
		return reachRefusedError{err: err}
	}
	return nil
}

// CheckAgentModel is the model check executeAgentStep runs before every
// container start, exported so the daemon's own wiring can be tested end
// to end (review 20261003-2ed0 B-extra).
func (e *Executor) CheckAgentModel(ctx context.Context, projectID string, role *registry.SwarmRole, effective string) error {
	return e.checkModelReach(ctx, projectID, role, effective)
}

// checkModelReach runs the model verifier for an agent-namespace role whose
// model an agent chose or a payload override replaced; operator projects
// and an agent role on the global model are not judged.
// checkManagedCatalogue fails a step whose resolved model is outside a
// managed instance's catalogue, before its container starts (GitHub #881,
// registry design §12.2 C3). Such a step used to reach the gateway and fail
// there.
func (e *Executor) checkManagedCatalogue(role *registry.SwarmRole, effective string) error {
	cat := e.config.ManagedModelCatalogue
	if len(cat) == 0 || effective == "" || slices.Contains(cat, effective) {
		return nil
	}
	name := ""
	if role != nil {
		name = role.Name
	}
	return fmt.Errorf("MODEL_NOT_IN_CATALOGUE: role %q resolves to model %q, which is not in this instance's model catalogue (%s); point the role or its tier at a catalogue model",
		name, effective, strings.Join(cat, ", "))
}

func (e *Executor) checkModelReach(ctx context.Context, projectID string, role *registry.SwarmRole, effective string) error {
	if _, agent := agentns.FromID(projectID); !agent || role == nil || effective == "" {
		return nil
	}
	// Unjudged only when the role runs on the operator's global agent model:
	// no model of its own, and nothing (a payload override, a hand-edited
	// VORNIK_LLM_MODEL in the role's env) chose another.
	global := ""
	if e.config.AgentLLMEnv != nil {
		global = e.config.AgentLLMEnv["VORNIK_LLM_MODEL"]
	}
	if role.Model == "" && effective == global {
		return nil
	}
	if e.modelReachVerifier == nil {
		// Fail closed, as the workflow reach check does when no approval
		// tables exist: an agent-chosen model with no verifier is refused.
		return reachRefusedError{err: fmt.Errorf("role %q: no model approval check is wired", role.Name)}
	}
	if err := e.modelReachVerifier(ctx, projectID, role.Name, effective); err != nil {
		return reachRefusedError{err: err}
	}
	return nil
}

// reachRefusedError carries its failure class, so the task stops without
// spending its retry budget (REACH_NOT_APPROVED is terminal).
type reachRefusedError struct{ err error }

func (r reachRefusedError) Error() string        { return "REACH_NOT_APPROVED: " + r.err.Error() }
func (r reachRefusedError) Unwrap() error        { return r.err }
func (r reachRefusedError) FailureClass() string { return persistence.TaskFailureClassReachNotApproved }

// judgeRunnerInterface is the minimal contract handleSuccess /
// handleFailure need from the judge subsystem. Allows tests to
// substitute a recording stub for the production
// *hallucination.JudgeRunner — which carries a deep repo graph
// (Verdicts, Audits, Artifacts, Executions, Pricing, LLMUsage)
// that's overkill for verifying the executor's call-site policy.
type judgeRunnerInterface interface {
	Run(ctx context.Context, task *persistence.Task) error
}

// WithJudgeRunner wires the Phase 3 LLM-as-judge runner. The
// runner fires once per task on terminal status when the
// project's HallucinationJudge.Enabled flag is set. Nil
// disables Phase 3 altogether.
func WithJudgeRunner(r *hallucination.JudgeRunner) Option {
	return func(e *Executor) {
		// Nil-on-nil-interface trap: assigning a typed-nil
		// *hallucination.JudgeRunner to a non-nil interface var
		// makes e.judgeRunner != nil even though the underlying
		// pointer is nil. fireJudgeIfEnabled's nil-check would
		// then pass and crash on the .Run call. Guard here.
		if r == nil {
			e.judgeRunner = nil
			return
		}
		e.judgeRunner = r
	}
}

// WithLogger sets the logger for the executor.
func WithLogger(l zerolog.Logger) Option {
	return func(e *Executor) {
		e.logger = l
	}
}

// WithSteeringNotifier sets the steering-notification sink (AWAITING_INPUT /
// AWAITING_APPROVAL → push to the originating chat). Nil disables it.
func WithSteeringNotifier(n SteeringNotifier) Option {
	return func(e *Executor) { e.steering = n }
}

// notifySteering is the nil-safe call site for steering notifications. A
// replay asks nobody, as notifyCompletion announces it to nobody (#1076).
func (e *Executor) notifySteering(ctx context.Context, task *persistence.Task, state string) {
	if e == nil || e.steering == nil || task == nil || isReplayTask(task) {
		return
	}
	e.steering.NotifySteeringRequired(ctx, task, state)
}

// WithCompletionNotifier sets the callback for task completion notifications.
func WithCompletionNotifier(n CompletionNotifier) Option {
	return func(e *Executor) {
		e.notifier = n
	}
}

// WithCircuitBreaker wires the per-project failure-rate breaker.
// Pass a fully-built *circuitBreaker (constructed via
// newCircuitBreaker) — nil leaves the breaker disabled and the
// executor's failure path skips the trip evaluation entirely.
func WithCircuitBreaker(cb *circuitBreaker) Option {
	return func(e *Executor) {
		e.circuitBreaker = cb
	}
}

// WithBudgetNotifier wires the per-task cost-governor breach notifier
// (soft-breach + hard-park alerts). Optional — nil no-ops.
func WithBudgetNotifier(n budget.Notifier) Option {
	return func(e *Executor) {
		e.budgetNotifier = n
	}
}

// AddCompletionObserver registers n to receive every terminal notification,
// whatever notifier is (or is not) configured, and a call when a hand-off
// parks the task. Append-only.
func (e *Executor) AddCompletionObserver(n CompletionNotifier) {
	if e == nil || n == nil {
		return
	}
	e.completionObserversMu.Lock()
	defer e.completionObserversMu.Unlock()
	e.completionObservers = append(e.completionObservers, n)
}

// notifyCompletion is the single path for a terminal notification: the
// configured notifier (warning when none is set and warnIfUnset), then every
// observer.
func (e *Executor) notifyCompletion(ctx context.Context, task *persistence.Task, success bool, msg string, warnIfUnset bool) {
	// #1076: a replay notifies no chat channel. The observers still run:
	// they release in-process waiters and push only to a client that
	// registered for this task, which no engine replay has (review 7b8b).
	switch {
	case isReplayTask(task):
	case e.notifier != nil:
		e.notifier.NotifyTaskCompleted(ctx, task, success, msg)
	case warnIfUnset:
		e.logger.Warn().Str("task_id", task.ID).Msg("no completion notifier configured — skipping notification")
	}
	e.notifyObservers(ctx, task, success, msg)
}

// endNoticeTimeout bounds a cancelled or closed task's end notice.
const endNoticeTimeout = time.Minute

// ClaimEndNotice implements taskcancel.Teardown. A task that waits, or is
// queued, has no execution to say that it ended, so its reminder, its webhook
// and the person who asked never heard (GitHub #1250). The canceller tells
// them, for every task: an execution that is just parking would not do it
// either. A live execution then stays silent in handleCancelled, and nil is
// returned when it was first.
//
// The notice goes out in the background: the canceller may be a chat turn
// that holds the chat it is sent to.
func (e *Executor) ClaimEndNotice(taskID string) func(reason string) {
	if e == nil || e.taskRepo == nil || taskID == "" || !e.claimEnd(taskID) {
		return nil
	}
	return func(reason string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), endNoticeTimeout)
			defer cancel()
			task, err := e.taskRepo.Get(ctx, taskID)
			if err != nil || task == nil {
				e.logger.Warn().Err(err).Str("task_id", taskID).Msg("task ended, but it could not be read; nobody was told")
				return
			}
			if task.Status != persistence.TaskStatusCancelled && task.Status != persistence.TaskStatusClosed {
				return // retried since: its new run has its own end
			}
			e.notifyCompletion(ctx, task, false, reason, false)
		}()
	}
}

// claimEnd reports whether the caller is the one to tell that the task ended.
// Only a live execution can compete for it, so the claim lives on its handle.
func (e *Executor) claimEnd(taskID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	h := e.activeExecutions[taskID]
	if h == nil {
		return true
	}
	first := !h.endTold
	h.endTold = true
	return first
}

// notifyObservers tells every completion observer. A hand-off that did not
// end the task calls it alone (handleLeadHandoffFinalization).
func (e *Executor) notifyObservers(ctx context.Context, task *persistence.Task, success bool, msg string) {
	e.completionObserversMu.RLock()
	observers := append([]CompletionNotifier(nil), e.completionObservers...)
	e.completionObserversMu.RUnlock()
	for _, o := range observers {
		o.NotifyTaskCompleted(ctx, task, success, msg)
	}
}

// SetCompletionNotifier sets the notifier after construction.
// Guarded by e.mu: runExecution goroutines read e.notifier
// concurrently, so unguarded writes (pre-2026-05-29) were a
// data race the audit-agent flagged. Config-reload paths that
// reach this setter mid-flight no longer race the executor.
func (e *Executor) SetCompletionNotifier(n CompletionNotifier) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.notifier = n
}

// SetCircuitBreaker wires the per-project failure-rate breaker
// after construction. The container builds the breaker only once
// the notifier and registry are both wired (it depends on both),
// so this setter exists alongside the WithCircuitBreaker option
// for the late-binding case. Guarded by e.mu — same rationale as
// SetCompletionNotifier above.
func (e *Executor) SetCircuitBreaker(cb *circuitBreaker) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.circuitBreaker = cb
}

// WithMetrics sets the metrics instance for the executor.
func WithMetrics(metrics *Metrics) Option {
	return func(e *Executor) {
		e.metrics = metrics
	}
}

// WithLivePublisher wires the live-events publisher (Feature #3
// Phase A) so step boundaries broadcast to WebSocket subscribers.
// Nil disables — pre-feature deployments stay unchanged.
func WithLivePublisher(pub livepubsub.Publisher) Option {
	return func(e *Executor) {
		e.livePub = pub
	}
}

// WithRecoveryEventRepository wires the recovery-event marker store. The
// executor records one event each time an execution reaches a Recovery:true
// terminal. Nil disables — recovery markers simply aren't persisted.
func WithRecoveryEventRepository(repo persistence.RecoveryEventRepository) Option {
	return func(e *Executor) {
		e.recoveryEvents = repo
	}
}

// WithSkillRepository wires the knowledge-skill store so approved
// (active/trusted) skills are injected into role context at task
// start. Nil disables injection.
func WithSkillRepository(repo persistence.SkillRepository) Option {
	return func(e *Executor) {
		e.skillRepo = repo
	}
}

// SetSkillDupeChecker wires the near-duplicate gate after construction.
//
// A SETTER rather than an Option because the checker is backed by the API
// server, which is built AFTER the executor: an Option would have been nil at
// construction and silently dead — which is precisely how this gate came to
// exist on one entrypoint and not the other. There is deliberately no
// WithSkillDupeChecker; offering one would invite exactly that mistake.
func (e *Executor) SetSkillDupeChecker(c SkillDupeChecker) {
	if e != nil {
		e.dupeChecker = c
	}
}

// WithExecutionInjectedSkillRepository wires the execution→skill
// association used to credit "worked" maturity signals. Nil-safe.
func WithExecutionInjectedSkillRepository(repo persistence.ExecutionInjectedSkillRepository) Option {
	return func(e *Executor) {
		e.execSkillRepo = repo
	}
}

// WithSkillDistiller wires the LLM provider that powers the server-side
// skill distiller (E1), and the recorder that bills its calls. A nil llm
// disables distillation.
func WithSkillDistiller(llm chat.Provider, spend llmspend.Recorder) Option {
	return func(e *Executor) {
		e.distillerLLM = llm
		e.distillerSpend = spend
	}
}

// WithHintRepository wires the operator-hint repo so the executor
// can consume pending hints at step boundaries (Feature #3
// Phase C). nil disables — hint injection is silently a no-op.
func WithHintRepository(repo persistence.ExecutionHintRepository) Option {
	return func(e *Executor) {
		e.hintRepo = repo
	}
}

// WithCrossProjectCallRepository wires the inter-project
// orchestration repo so the executor can handle `call_project`
// steps (Phase A). Nil disables — the step handler fails with
// CROSS_PROJECT_DISABLED and the workflow's on_fail branch fires.
func WithCrossProjectCallRepository(repo persistence.CrossProjectCallRepository) Option {
	return func(e *Executor) {
		e.cpcRepo = repo
	}
}

// WithProjectSpawnRepository wires the spawn_project lineage
// repo (Phase B). Nil disables — same fail-soft contract as the
// call_project pair.
func WithProjectSpawnRepository(repo persistence.ProjectSpawnRepository) Option {
	return func(e *Executor) {
		e.spawnRepo = repo
	}
}

// WithProjectTemplateCatalog wires the project-templates catalog
// the gallery handler uses, so the spawn handler can resolve
// the template by slug and render it with the step's params.
// Pass *templates.Catalog from the service container's existing
// load. Nil disables spawn (fails with CROSS_PROJECT_DISABLED).
func WithProjectTemplateCatalog(catalog spawnTemplateCatalog) Option {
	return func(e *Executor) {
		e.templateCatalog = catalog
	}
}

// WithSpawnModelCheck installs the #881 check spawn_project runs over the
// models a rendered template names. Nil leaves spawns unchecked.
func WithSpawnModelCheck(check func(ctx context.Context, models []string) error) Option {
	return func(e *Executor) { e.spawnModelCheck = check }
}

// WithConfigsDir wires the writable configs root path so the
// spawn handler can write rendered project YAML below
// <configsDir>/projects/. Empty disables spawn.
func WithConfigsDir(dir string) Option {
	return func(e *Executor) {
		e.configsDir = dir
	}
}

// WithRegistryReloader wires a reload trigger so a spawned
// project becomes immediately resolvable (instead of waiting
// for the file watcher's next 5-second poll). Implementations
// expose a single Reload() error method — matches the shape
// of *config.ConfigReloader. Nil falls through to the watcher
// for eventual consistency.
func WithRegistryReloader(rl registryReloader) Option {
	return func(e *Executor) {
		e.registryReloader = rl
	}
}

// WithAdminAuditRepository wires the admin audit log so
// inter-project-orchestration events (CPC create, CPC resolve,
// project spawn) write one row each (LLD §9.4). Nil disables
// — the lineage tables still carry the durable record.
func WithAdminAuditRepository(repo persistence.AdminAuditRepository) Option {
	return func(e *Executor) {
		e.adminAuditRepo = repo
	}
}

// WithSchemaRegistry wires the JSON-Schema validator the
// resolve hook uses to check envelope.data against the
// registered schema body (Phase D follow-on; LLD §4.2). Nil
// disables — the resolve hook falls through to envelope-shape
// validation only.
func WithSchemaRegistry(reg schemaValidator) Option {
	return func(e *Executor) {
		e.schemaRegistry = reg
	}
}

// WithPrometheusRegistry creates metrics with the given Prometheus registry.
// This is a convenience option that creates a new Metrics instance.
func WithPrometheusRegistry(registry *prometheus.Registry) Option {
	return func(e *Executor) {
		if registry != nil {
			e.metrics = NewMetrics(registry)
		}
	}
}

// WithConfig sets the executor configuration.
func WithConfig(config *Config) Option {
	return func(e *Executor) {
		e.config = config
	}
}

// WithTracer sets the tracer for the executor.
func WithTracer(tracer trace.Tracer) Option {
	return func(e *Executor) {
		e.tracer = tracer
	}
}

// WithArtifactStore sets the artifact store used for persisted outputs.
// WithAIMarker sets the EU AI Act Art 50(2) marker that records each
// harvested agent file in the ledger (GitHub #117). Nil records nothing.
func WithAIMarker(m *aimark.Marker) Option {
	return func(e *Executor) { e.aiMarker = m }
}

func WithArtifactStore(store ArtifactStore) Option {
	return func(e *Executor) {
		e.artifactStore = store
	}
}

// WithWorkflowResolver sets the registry-backed config resolver.
// A nil resolver is ignored to prevent typed-nil interface panics.
func WithWorkflowResolver(resolver WorkflowResolver) Option {
	return func(e *Executor) {
		if resolver != nil {
			e.workflows = resolver
		}
	}
}

// SetWorkflowResolver updates the registry-backed config resolver after construction.
// A nil resolver is ignored to prevent typed-nil interface panics.
// Guarded by e.mu — runExecution reads e.workflows concurrently
// (resolveExecutionPlan, cleanExcludesFor); pre-2026-05-29 the
// unguarded write was a data race.
func (e *Executor) SetWorkflowResolver(resolver WorkflowResolver) {
	if e == nil || resolver == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.workflows = resolver
}

// WithMemoryIndexer sets the memory indexer used to ingest task output artifacts.
func WithMemoryIndexer(indexer MemoryIndexer) Option {
	return func(e *Executor) {
		e.memoryIndexer = indexer
	}
}

// WithIngestQueue routes memory ingestion through the
// project_ingest_queue (Phase 1 of memory hardening). When set,
// ingestOutputArtifacts enqueues per-artifact rows instead of
// calling IngestText synchronously. The IngestWorker drains the
// queue. Nil-safe: omitting this option preserves the legacy
// synchronous path.
func WithIngestQueue(q IngestQueueEnqueuer) Option {
	return func(e *Executor) {
		e.ingestQueue = q
	}
}

// WithAgentHealth wires the per-model agent-LLM circuit breaker (LLD
// 2026-07-12-agent-llm-health-breaker). Nil-safe: a nil registry (or one
// constructed with Enabled=false) makes the gate a passthrough, byte-identical
// to pre-breaker behaviour.
func WithAgentHealth(r *agenthealth.Registry) Option {
	return func(e *Executor) {
		e.agentHealth = r
	}
}

// WithIngestEnqueueFallbackRecorder wires a callback the executor
// invokes whenever the queue Enqueue fails and ingestOutputArtifacts
// falls back to the legacy synchronous IngestText path. Pre-fix this
// fallback was visible only in a Warn log, so an upstream queue
// outage looked silent on dashboards — the callback exists so the
// container can bump a Prometheus counter without making memory.*
// a direct dependency of the executor package. Nil-safe.
func WithIngestEnqueueFallbackRecorder(rec func(projectID string)) Option {
	return func(e *Executor) {
		e.ingestEnqueueFallbackRecorder = rec
	}
}

// WithPricing sets the model pricing table used to derive cost metrics. A nil
// table disables cost emission — tokens still go to Prometheus, just without
// the $ counter.
func WithPricing(t *pricing.Table) Option {
	return func(e *Executor) {
		e.pricing = t
	}
}

// SetPricing swaps the pricing table at runtime. Safe to call from config-reload.
// A nil table disables cost emission.
func (e *Executor) SetPricing(t *pricing.Table) {
	if e == nil {
		return
	}
	e.pricing = t
	// Keep the metrics layer's label catalog in sync so model labels stay
	// bucketed to the known-model set after a reload.
	e.metrics.SetModelCatalog(t)
}

// NewWithOptions creates a new Executor instance with functional options.
func NewWithOptions(runtime RuntimeManager, execRepo ExecutionRepository, artifactRepo ArtifactRepository, taskRepo TaskRepository, config *Config, opts ...Option) *Executor {
	if config == nil {
		config = DefaultConfig()
	}

	e := &Executor{
		config:            config,
		runtime:           runtime,
		execRepo:          execRepo,
		artifactRepo:      artifactRepo,
		taskRepo:          taskRepo,
		activeExecutions:  make(map[string]*executionHandle),
		tracer:            otel.Tracer("vornik.io/vornik/internal/executor"),
		callReceivedDedup: newLiveCallReceivedTracker(),
		systemHandlers:    NewSystemHandlerRegistry(),
	}

	// Apply functional options
	for _, opt := range opts {
		opt(e)
	}

	// Fall back to a private workspace lock when none was injected, so
	// standalone constructions (tests, callers that don't wire the
	// container) still serialise this executor's own per-project git
	// mutations. The container injects the shared instance via
	// WithWorkspaceLock for cross-subsystem exclusion.
	if e.workspaceLock == nil {
		e.workspaceLock = workspacelock.New()
	}

	// Sync the metrics label catalog with the pricing table regardless of the
	// order WithPricing / WithPrometheusRegistry were supplied in, so model
	// labels are bucketed from the first metric — including outcome counters
	// that fire before any LLM-usage call.
	if e.metrics != nil {
		if e.pricing != nil {
			e.metrics.SetModelCatalog(e.pricing)
		}
		// Re-sync regardless of option order: WithSystemHandlers may have
		// run before WithMetrics / WithPrometheusRegistry created the
		// metrics instance (GitHub #1784).
		e.metrics.SetSystemHandlers(e.systemHandlers)
	}

	return e
}

// Execute starts a workflow for the given task.
// This is the main entry point for task execution.
func (e *Executor) Execute(taskID string) error {
	return e.ExecuteWithContext(context.Background(), taskID)
}

// ResumePaused resumes a PAUSED execution in-process — same code
// path as the startup Recover() loop's auto-resume, but
// triggerable on demand without a daemon restart. Added 2026.6.0
// for the retry-from-step UI surface, which sets an execution to
// Paused with PauseReasonRetryFromStep after rewinding state, then
// calls this method to kick the resume immediately.
//
// Refuses if:
//   - the execution doesn't exist or isn't Paused;
//   - the pause reason isn't one of the auto-resumable set
//     (PauseReasonShutdown, PauseReasonRetryFromStep) — operator
//     pauses and awaiting-children pauses still require their own
//     explicit signal;
//   - the task is already in a terminal state (FAILED, COMPLETED,
//     CANCELLED) and not re-armed by the caller (retry-from-step
//     handler flips task to RUNNING before calling this).
//
// Idempotent: a second call while the same execution is already
// running in this process returns nil (the existing recoverExecution
// short-circuits on activeExecutions membership).
func (e *Executor) ResumePaused(execID string) error {
	if execID == "" {
		return fmt.Errorf("execution ID required")
	}
	ctx := context.Background()
	if e.ctx != nil {
		ctx = e.ctx
	}
	exec, err := e.execRepo.Get(ctx, execID)
	if err != nil {
		return fmt.Errorf("load execution %s: %w", execID, err)
	}
	if exec == nil {
		return fmt.Errorf("execution %s not found", execID)
	}
	if exec.Status != persistence.ExecutionStatusPaused {
		return fmt.Errorf("execution %s is %s, not paused", execID, exec.Status)
	}
	state := loadExecutionState(exec)
	if state.PausedReason != PauseReasonShutdown &&
		state.PausedReason != PauseReasonRetryFromStep {
		return fmt.Errorf("execution %s pause reason %q is not auto-resumable", execID, state.PausedReason)
	}
	// Flip the row to RUNNING before calling recoverExecution,
	// mirroring the Recover() loop. recoverExecution does the rest
	// of the lifecycle wiring (worktree, goroutine spawn). The flip is
	// conditional on PAUSED (GitHub #421): an execution superseded since
	// the read (a cancel's cascade) is not reopened.
	moved, uerr := e.execRepo.TransitionStatusConditional(ctx, exec.ID,
		[]persistence.ExecutionStatus{persistence.ExecutionStatusPaused}, persistence.ExecutionStatusRunning)
	if uerr != nil {
		return fmt.Errorf("flip paused→running: %w", uerr)
	}
	if !moved {
		return fmt.Errorf("%w: execution %s is no longer paused", ErrResumeRefused, execID)
	}
	exec.Status = persistence.ExecutionStatusRunning
	e.logger.Info().
		Str("execution_id", exec.ID).
		Str("task_id", exec.TaskID).
		Str("step", state.CurrentStepID).
		Str("paused_reason", state.PausedReason).
		Msg("executor: in-process resume of paused execution")
	return e.recoverExecution(ctx, exec, goesOn(state))
}

// Recover restarts in-flight executions left in RUNNING state after a daemon
// restart, and also sweeps PENDING executions whose tasks already reached a
// terminal state (orphans that would otherwise block config reloads forever).
// PAUSED executions are intentionally left untouched and require explicit
// operator resume.
func (e *Executor) Recover(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// recoverExecution handles three paths:
	//   - RUNNING:  daemon was killed; resume from the last
	//               checkpoint (or mark ORPHANED if the task is
	//               already terminal).
	//   - PENDING:  daemon crashed between Create() and the first
	//               status transition; same recovery path.
	//   - PAUSED with state.PausedReason == "shutdown":
	//               daemon was stopped cleanly. Resume from the
	//               checkpoint stamped during Shutdown(). Other
	//               PAUSED reasons (operator pause, awaiting
	//               children) stay paused — those need an external
	//               signal to resume.
	statuses := []persistence.ExecutionStatus{
		persistence.ExecutionStatusRunning,
		persistence.ExecutionStatusPending,
		persistence.ExecutionStatusPaused,
	}

	// Build the preserve set of task IDs whose worktrees must
	// survive the startup prune. Live evidence: T-4ae6 (2026-05-10)
	// had a RUNNING execution when the daemon restarted; the
	// startup prune deleted its worktree before recoverExecution
	// could adopt it, then the recovered goroutine's next podman
	// step hit `statfs: no such file or directory` and the task
	// terminal-failed. Pre-fix the prune ran before the recovery
	// scan and assumed every worktree was orphaned.
	preserve := make(map[string]struct{})
	for _, status := range statuses {
		s := status
		execs, err := e.execRepo.List(ctx, persistence.ExecutionFilter{
			Status: &s, // no page size: every run, or the rest is lost (GitHub #1499)
		})
		if err != nil {
			e.logger.Warn().Err(err).Str("status", string(s)).
				Msg("executor recovery: failed to enumerate executions for worktree-preserve set; the prune still keeps every non-terminal task's worktree")
			continue
		}
		for _, ex := range execs {
			if ex == nil || ex.TaskID == "" {
				continue
			}
			preserve[ex.TaskID] = struct{}{}
		}
	}
	// Prune stale worktree metadata left by a previous daemon run.
	// Only this daemon's own terminal tasks lose their worktree; tasks in
	// `preserve`, non-terminal tasks and tasks its database does not know are
	// kept (executor design §9.5.5, GitHub #357).
	e.pruneAllWorktrees(ctx, e.startupPruneDecider(preserve))
	// Another node of a cluster may be alive, and at work on the runs below
	// (GitHub #1539). Its runs are looked at again after nodeSilence.
	if e.node.Nodes != nil {
		go e.watchCancels(e.lifetime(), cancelLook)
	}
	others := e.otherNodes(ctx)
	var elsewhere []*persistence.Execution
	for _, status := range statuses {
		s := status
		executions, err := e.execRepo.List(ctx, persistence.ExecutionFilter{
			Status: &s, // no page size: every run, or the rest is lost (GitHub #1499)
		})
		if err != nil {
			return fmt.Errorf("failed to list %s executions: %w", status, err)
		}
		for _, execution := range executions {
			if execution == nil {
				continue
			}
			// A RUNNING row without a container is resumed like any other. The
			// scheduler, which starts after this, cannot start a second run
			// beside it (design 06 §9.9.3, GitHub #1385).
			if status == persistence.ExecutionStatusPaused {
				// Only auto-resume the shutdown-paused and
				// retry-from-step subsets. Operator-paused /
				// awaiting-children executions stay where they are.
				state := loadExecutionState(execution)
				if state.PausedReason != PauseReasonShutdown &&
					state.PausedReason != PauseReasonRetryFromStep {
					continue
				}
			}
			err := e.recoverOne(ctx, execution, others)
			if errors.Is(err, errHeldElsewhere) {
				elsewhere = append(elsewhere, execution)
				continue
			}
			if err != nil {
				// Log and continue: a single bad task row (corrupt /
				// deleted / DB-unavailable) must not strand every
				// subsequent RUNNING execution. Returning here would
				// leave them all stuck in RUNNING with no goroutine
				// driving them, only resolved by the scheduler's
				// recovery loop after its 90-second idle-grace window
				// — once per task per restart.
				e.logger.Warn().Err(err).
					Str("execution_id", execution.ID).
					Str("task_id", execution.TaskID).
					Msg("executor: failed to recover one execution; continuing with the rest")
				continue
			}
		}
	}

	if len(elsewhere) > 0 {
		e.logger.Info().Int("runs", len(elsewhere)).
			Msg("executor recovery: runs of other nodes left alone; those of a node that stays silent are taken over")
		go e.recoverSilent(e.lifetime(), others, elsewhere, nodeSilence)
	}

	e.sweepStrandedTasks(ctx) // first: a task it fails can be the last a parent waits for

	// Self-heal stranded WAITING_FOR_CHILDREN parents (2026-05-26):
	// re-check parents whose children have all reached terminal status
	// but who never got the "child terminated" notify — historically
	// this happened when the closure_request handoff path skipped
	// checkParentUnblock (fixed 2026-05-26, T-a8e1 evidence). Even
	// with that bug fixed, daemon restarts can drop in-flight notify
	// calls, so a convergence sweep at boot keeps state from drifting
	// over crashes. Best-effort: errors are logged, restart succeeds
	// regardless.
	e.sweepStuckWaitingForChildren(ctx)

	return nil
}

// errHeldElsewhere is recoverOne's answer for a task that has a live holder.
var errHeldElsewhere = errors.New("the task is held by another node or by a new dispatch")

// recoverOne goes on with an interrupted run unless a node in others holds it,
// or this process does: its id is new at each start, so such a lease is no
// leftover but a dispatch that has not registered its run yet.
func (e *Executor) recoverOne(ctx context.Context, execution *persistence.Execution, others map[string]time.Time) error {
	if e.node.ID != "" {
		task, err := e.taskRepo.Get(ctx, execution.TaskID)
		if err != nil {
			return fmt.Errorf("failed to load task %s for execution recovery: %w", execution.TaskID, err)
		}
		holder := heldBy(task, others)
		if e.leasedHere(task) {
			holder = e.node.ID
		}
		if holder != "" {
			e.logger.Info().Str("execution_id", execution.ID).Str("task_id", execution.TaskID).Str("node", holder).
				Msg("executor recovery: the task has a holder; this run is left alone")
			return errHeldElsewhere
		}
	}
	if execution.Status == persistence.ExecutionStatusPaused {
		state := loadExecutionState(execution)
		e.logger.Info().
			Str("execution_id", execution.ID).
			Str("task_id", execution.TaskID).
			Str("step", state.CurrentStepID).
			Str("paused_reason", state.PausedReason).
			Msg("executor: recovering paused execution")
		// Flip back to RUNNING before resuming so the row reflects live state
		// again. recoverExecution does the rest of the lifecycle wiring.
		if err := e.execRepo.UpdateStatus(ctx, execution.ID, persistence.ExecutionStatusRunning); err != nil {
			return fmt.Errorf("flip paused to running: %w", err)
		}
		execution.Status = persistence.ExecutionStatusRunning
	}
	return e.recoverRun(ctx, execution, goesOn(loadExecutionState(execution)), e.leasedHere)
}

// lifetime is the context of the executor's own work, ended by Stop.
func (e *Executor) lifetime() context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx == nil {
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}
	return e.ctx
}

// sweepStrandedTasks finds the tasks whose last run failed and was not released:
// until 2027.1.0 a run after an approval left them so (GitHub #1427), and a
// daemon killed between the two writes still can. They have no lease, so lease
// recovery does not see them. A task that waits has a PAUSED execution. A
// COMPLETED one is left alone: its work would run again.
func (e *Executor) sweepStrandedTasks(ctx context.Context) {
	if e.persistTaskRepo == nil {
		return
	}
	tasks, err := e.persistTaskRepo.List(ctx, persistence.TaskFilter{
		Statuses: []persistence.TaskStatus{persistence.TaskStatusPending, persistence.TaskStatusRunning}}) // no page size: GitHub #1499
	if err != nil {
		e.logger.Warn().Err(err).Msg("executor recovery: the tasks whose failed run was not released could not be listed")
		return
	}
	for _, task := range tasks {
		if leaseOf(task) != "" {
			continue
		}
		exec, err := e.execRepo.GetByTaskID(ctx, task.ID)
		if err != nil {
			if !errors.Is(err, persistence.ErrNotFound) {
				e.logger.Warn().Err(err).Str("task_id", task.ID).Msg("executor recovery: the task's last run could not be read")
			}
			continue
		}
		if exec == nil || exec.Status != persistence.ExecutionStatusFailed {
			continue
		}
		e.mu.Lock() // one task at a time: the resumed runs are already at work
		if _, active := e.activeExecutions[task.ID]; !active {
			e.logger.Warn().Str("task_id", task.ID).Str("execution_id", exec.ID).
				Msg("executor recovery: the task's last run failed and nothing took the task on; it is released now")
			e.releaseRecoveredTask(&executionHandle{taskID: task.ID})
		}
		e.mu.Unlock()
	}
}

// sweepStuckWaitingForChildren walks every task in WAITING_FOR_CHILDREN
// status and runs the parent-unblock sweep on each. checkParentUnblock
// handles the children-status check and either re-queues the parent
// (any children terminal, none failed) or transitions it to FAILED
// (any children failed, no retry budget remaining). Tasks whose
// children are still in-flight stay WAITING_FOR_CHILDREN — same
// outcome as if the sweep didn't fire.
//
// Why this is safe to run at startup: checkParentUnblock is
// idempotent — it short-circuits when the parent isn't actually in
// WAITING_FOR_CHILDREN, when the children fetch fails, or when not
// every child is terminal. Worst case: we no-op every entry.
//
// Why this needs to exist: notify-style state transitions are
// best-effort. If the child's terminal-transition path crashed before
// it could call checkParentUnblock (the closure_request bug), or the
// daemon was killed between transition and notify, the parent has
// no other wake source. The CPC timeout scanner covers cross-project
// timeouts; this covers in-project delegation parents.
// SweepStuckWaitingForChildren is the exported wrapper the watchdog calls to
// run this sweep on every tick rather than only at daemon startup. Four paths
// terminalise a child task without driving the parent-unblock hook (audited
// 2026-08-18: the UI's execution-cancel, the chat cancel action, and the
// watchdog's own approval-timeout and stuck-fail legs), so a startup-only
// backstop left a stranded parent waiting for a restart.
func (e *Executor) SweepStuckWaitingForChildren(ctx context.Context) {
	e.sweepStuckWaitingForChildren(ctx)
}

func (e *Executor) sweepStuckWaitingForChildren(ctx context.Context) {
	if e == nil || e.persistTaskRepo == nil {
		return
	}
	// persistTaskRepo.List is the broader interface with TaskFilter;
	// the executor-narrow taskRepo doesn't expose List. No page size: the
	// list is newest first, so a limit hides the same oldest parents on every
	// watchdog tick (GitHub #1499).
	status := persistence.TaskStatusWaitingForChildren
	stuck, err := e.persistTaskRepo.List(ctx, persistence.TaskFilter{
		Status: &status,
	})
	if err != nil {
		e.logger.Warn().Err(err).
			Msg("executor recovery: failed to enumerate WAITING_FOR_CHILDREN parents for startup sweep")
		return
	}
	if len(stuck) == 0 {
		return
	}
	e.logger.Info().
		Int("count", len(stuck)).
		Msg("executor recovery: sweeping stranded WAITING_FOR_CHILDREN parents")
	for _, parent := range stuck {
		if parent == nil {
			continue
		}
		// A child that the scheduler failed, or that ended just before a crash,
		// has not ended the ones that depend on it. They can never start, and
		// the parent would wait for them for ever (GitHub #1540).
		children, err := e.taskRepo.GetChildren(ctx, parent.ID)
		if err != nil {
			e.warnWakeLost(err, parent.ID)
			continue
		}
		for _, child := range children {
			e.cancelDependentsOfUnsuccessful(ctx, child)
		}
		e.unblockParentIfChildrenDone(ctx, parent.ID)
	}
}

// ExecuteWithContext starts a workflow for the given task with a context for trace propagation.
// This is the main entry point for task execution with distributed tracing support.
func (e *Executor) ExecuteWithContext(ctx context.Context, taskID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// During graceful shutdown reject new starts so we don't begin
	// work we'd immediately have to pause. The scheduler retries
	// leased tasks on next start; a freshly-leased task that we
	// rejected here has no checkpoint to resume from, so the
	// scheduler will simply re-lease it after the daemon comes back.
	if e.shuttingDown {
		return &NotStartedError{Err: fmt.Errorf("executor is shutting down; not starting new task %s", taskID)}
	}

	// Check if already executing
	if _, exists := e.activeExecutions[taskID]; exists {
		return &AlreadyExecutingError{TaskID: taskID}
	}

	// A task being dispatched afresh is not paused. Drop any claim left
	// behind by an earlier pause that was never resumed, or every checkpoint
	// this new run writes would carry a pause reason from the last one
	// (pause_claim.go).
	e.releasePauseClaim(taskID)

	// Initialize context if needed
	if e.ctx == nil {
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}

	// Synchronous setup uses the caller's ctx so the per-request
	// trace and cancellation deadline reach the DB. Pre-fix these
	// calls used the executor lifecycle context (e.ctx) which is
	// only cancelled on Shutdown, dropping the caller's deadline
	// silently. The background goroutine below still derives from
	// e.ctx because it outlives the caller's request.
	task, err := e.taskRepo.Get(ctx, taskID)
	if err != nil {
		return &NotStartedError{Err: fmt.Errorf("failed to get task %s: %w", taskID, err)}
	}
	if err := e.previewGate(task); err != nil {
		return &NotStartedError{Err: err}
	}

	// A task has at most one live execution. Anything non-terminal still
	// hanging off this task is from a previous run of it — the resume of a
	// parked task (AWAITING_INPUT checkpoint, WAITING_FOR_CHILDREN unblock)
	// re-queues the task and lands back here, which mints a FRESH execution
	// rather than resuming the parked row. Pre-fix those rows were only swept
	// when the TASK went terminal (cascadeOrphanExecutions), so a task that
	// parked and resumed three times left three orphan PAUSED executions, each
	// of which the fleet "Now Running" view rendered as its own live card.
	// Sweeping here — before the new row exists, so it can't sweep itself —
	// keeps the invariant true at every start, not just at the end.
	waited, err := e.waitedAtCall(ctx, taskID)
	if err != nil {
		return &NotStartedError{Err: fmt.Errorf("failed to read the last execution of task %s: %w", taskID, err)}
	}
	e.supersedeStaleExecutions(ctx, taskID)

	// Create execution record. Use a placeholder workflow ID here;
	// resolveExecutionPlan will update it with the actual resolved
	// workflow before the execution starts.
	executionID := generateExecutionID(taskID)
	execution := &persistence.Execution{
		ID:               executionID,
		TaskID:           taskID,
		ProjectID:        task.ProjectID,
		WorkflowID:       taskWorkflowID(task),
		WorkflowRevision: "v1",
		Status:           persistence.ExecutionStatusPending,
	}

	// Failure-forensics fork-from-step lineage (Feature #1 Phase B).
	// When the task carries a fork_target envelope in its payload,
	// stamp the new execution with parent_execution_id /
	// forked_from_step_id / forked_prompt_override so the replay
	// page can render the lineage chain and the workflow loop can
	// apply the prompt override on the first iteration. Non-fork
	// tasks see target == nil and the columns stay NULL.
	if target, ferr := replay.ExtractForkTarget(task.Payload); ferr != nil {
		e.logger.Warn().Err(ferr).Str("task_id", taskID).
			Msg("fork target present but malformed; running task as a normal new execution")
	} else if target != nil && waited == nil { // a fork that waited at a call goes on after it
		src := target.SourceExecutionID
		step := target.StepID
		override := target.PromptOverride
		execution.ParentExecutionID = &src
		execution.ForkedFromStepID = &step
		if override != "" {
			execution.ForkedPromptOverride = &override
		}
		execution.CurrentStepID = &step
		e.logger.Info().
			Str("task_id", taskID).
			Str("source_execution_id", src).
			Str("forked_from_step_id", step).
			Bool("has_override", override != "").
			Msg("fork: stamping execution lineage from task payload")
	}

	if waited != nil {
		if err := e.seedCallResume(task, execution, waited); err != nil {
			return &NotStartedError{Err: err}
		}
	} else {
		// A retry whose failed class is in `resume` mode starts at the failed
		// step instead of the entrypoint (GitHub #123, permanent-failure design
		// §8). The mode table ships empty, so today this never seeds anything.
		e.seedAutoResume(ctx, task, execution)
		e.seedHeldPublish(ctx, task, execution)
	}

	if err := e.execRepo.Create(ctx, execution); err != nil {
		return &NotStartedError{Err: fmt.Errorf("failed to create execution record: %w", err)}
	}
	e.stampCounterfactual(ctx, task, execution)

	// Record execution started
	if e.metrics != nil {
		e.metrics.RecordStarted(task.ProjectID)
	}

	// Inter-project orchestration Phase D — when this task is
	// a CPC callee, fire cross_project_call_received on the
	// callee execution's stream so an operator watching the
	// callee project sees the inbound edge. Best-effort,
	// nil-safe, and dedup'd via the in-process tracker so a
	// retry or scheduler recovery doesn't re-emit.
	e.emitCrossProjectCallReceivedIfCallee(ctx, task, execution)

	// Start execution in background with trace context
	execCtx, cancel := context.WithCancel(e.ctx)
	handle := &executionHandle{
		taskID:    taskID,
		projectID: task.ProjectID,
		startedAt: time.Now(),
		cancel:    cancel,
		ctx:       execCtx,
		leaseID:   leaseOf(task),
		attempt:   task.Attempt,
	}
	e.activeExecutions[taskID] = handle
	e.syncActiveGaugeLocked()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.runExecution(execCtx, task, execution)
	}()

	return nil
}

// recoverExecution runs an existing execution again. continues says that it goes on
// where it was interrupted, in its own worktree; an operator's retry from a
// step starts with a clean one (design 06 §9.9 W1).
func (e *Executor) recoverExecution(ctx context.Context, execution *persistence.Execution, continues bool) error {
	return e.recoverRun(ctx, execution, continues, func(*persistence.Task) bool { return false })
}

// endedByDrift ends a run whose workflow changed since it started and that has
// no snapshot to go on with.
func (e *Executor) endedByDrift(ctx context.Context, task *persistence.Task, execution *persistence.Execution) bool {
	// Workflow-drift guard. Historically this fired hard with
	// WORKFLOW_DRIFT when the live YAML's hash didn't match the one
	// stored on the execution row — the only safe thing to do because
	// step IDs, gate targets, and role assignments could all have
	// drifted. With workflow_snapshot pinning (see resolveExecutionPlan)
	// we now have the authoritative body of the workflow as it stood
	// at execution start, so the resume path uses the snapshot and
	// the drift becomes a logged warning rather than a terminal
	// failure. The hash check below is kept as a defensive guard for
	// rows that pre-date the snapshot column: those still take the
	// hard-fail path because we have no body to replay against.
	if execution.WorkflowRevision != "" && execution.WorkflowRevision != "v1" && e.workflows != nil {
		// If the execution has a snapshot, the snapshot is the
		// authoritative body — drift is handled by resolveExecutionPlan
		// (warning + use snapshot) and we should NOT fail here.
		hasSnapshot := false
		if e.execRepo != nil {
			if data, err := e.execRepo.GetWorkflowSnapshot(ctx, execution.ID); err == nil && len(data) > 0 {
				hasSnapshot = true
			}
		}
		if !hasSnapshot {
			if wf := e.workflows.GetWorkflow(execution.WorkflowID); wf != nil {
				if current := wf.Hash(); current != "" && current != execution.WorkflowRevision {
					msg := fmt.Sprintf("workflow %q changed since execution started (stored=%s live=%s) and no snapshot is available — manual intervention required",
						execution.WorkflowID, execution.WorkflowRevision, current)
					_ = e.execRepo.RecordFailure(ctx, execution.ID, msg, persistence.TaskFailureClassWorkflowDrift)
					// Also stamp the task so operators see the class on
					// listings, not just on the execution. This path
					// deliberately skips the scheduler's retry budget —
					// a workflow snapshot mismatch is operator-required
					// to fix, not transient. Logged so the "task
					// finalized FAILED on attempt 1" diagnostic
					// (stability item 3) shows the path explicitly.
					e.logger.Warn().
						Str("task_id", task.ID).
						Str("execution_id", execution.ID).
						Int("task_attempt", task.Attempt).
						Int("task_max_attempts", task.MaxAttempts).
						Str("workflow_id", execution.WorkflowID).
						Str("decision_path", "executor.workflowDriftBypass").
						Msg("task: terminal FAILED via workflow-drift bypass (intentional; not retryable)")
					task.Status = persistence.TaskStatusFailed
					task.LastError = &msg
					class := persistence.TaskFailureClassWorkflowDrift
					task.LastErrorClass = &class
					_ = e.taskRepo.Update(ctx, task)
					return true
				}
			}
		}
	}
	return false
}

// recoverRun is recoverExecution, except for a task that held says is taken:
// asked on the same read of the row whose lease is then taken over.
func (e *Executor) recoverRun(ctx context.Context, execution *persistence.Execution, continues bool, held func(*persistence.Task) bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, exists := e.activeExecutions[execution.TaskID]; exists {
		return nil
	}
	if e.ctx == nil {
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}

	task, err := e.taskRepo.Get(ctx, execution.TaskID)
	if err != nil {
		return fmt.Errorf("failed to load task %s for execution recovery: %w", execution.TaskID, err)
	}
	if held(task) {
		return errHeldElsewhere
	}
	if err := e.previewGate(task); err != nil {
		return err
	}

	// Skip recovery if the task is already in a terminal state (FAILED, COMPLETED,
	// CANCELLED, CLOSED). This prevents zombie executions that re-run, fail, and loop on
	// every daemon restart. Mark the orphaned execution as failed instead.
	switch task.Status {
	case persistence.TaskStatusFailed, persistence.TaskStatusCompleted, persistence.TaskStatusCancelled, persistence.TaskStatusClosed:
		_ = e.execRepo.RecordFailure(ctx, execution.ID, fmt.Sprintf(
			"orphaned execution: task already %s, skipping recovery", task.Status), "ORPHANED")
		return nil
	}

	if e.endedByDrift(ctx, task, execution) {
		return nil
	}

	if err := e.takeRunLease(ctx, task); errors.Is(err, persistence.ErrLeaseNotFound) {
		e.logger.Info().Str("task_id", task.ID).Str("execution_id", execution.ID).
			Msg("executor: the task's lease moved meanwhile; its new holder goes on with the run")
		return nil
	} else if err != nil {
		return fmt.Errorf("take the lease of task %s: %w", task.ID, err)
	}

	// It runs again, so a pause of this same process is over (pause_claim.go).
	e.releasePauseClaim(task.ID)

	execCtx, cancel := context.WithCancel(e.ctx)
	handle := &executionHandle{
		taskID:    task.ID,
		projectID: task.ProjectID,
		startedAt: time.Now(),
		cancel:    cancel,
		ctx:       execCtx,
		recovered: true,
		leaseID:   leaseOf(task),
		attempt:   task.Attempt,
		continues: continues,
	}
	e.activeExecutions[task.ID] = handle
	e.syncActiveGaugeLocked()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		go e.keepRunLease(execCtx, handle)
		e.runExecution(execCtx, task, execution)
	}()
	return nil
}

// inWorkspace runs fn under the project's workspace lock, which a panic in fn
// gives back too.
func (e *Executor) inWorkspace(projectID string, fn func()) {
	defer e.wsLock().Lock(projectID)()
	fn()
}

// endPanickedRun, deferred by a run, fails it when a panic ended it. Without it
// the panic ends the daemon for all projects, and the next start resumes the run
// and ends again (GitHub #1635). The failure is an ordinary one: the task's
// attempts bound the repetition. A task that has ended keeps its end, and its
// execution is closed.
func (e *Executor) endPanickedRun(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	p := recover()
	if p == nil {
		return
	}
	log := func(p any, msg string) {
		e.logger.Error().Str("panic", fmt.Sprint(p)).Bytes("stack", debug.Stack()).
			Str("task_id", task.ID).Str("execution_id", execution.ID).Msg(msg)
	}
	log(p, "a program fault ended the run; the daemon goes on")
	defer func() {
		if p := recover(); p != nil {
			log(p, "the failure of a run that a program fault ended could not be recorded")
		}
	}()
	// The step's container may still work in the task's worktree.
	if projectDir := e.config.ProjectWorkspacePath; projectDir != "" && task.ProjectID != "" {
		endCtx, cancel := finaliserContext(ctx)
		defer cancel()
		if err := e.endContainerOnWorktree(endCtx, filepath.Join(projectDir, task.ProjectID), task.ID); err != nil {
			e.logger.Warn().Err(err).Str("task_id", task.ID).Msg("the container of a run that a program fault ended may still run")
		}
	}
	if fresh, err := e.taskRepo.Get(context.WithoutCancel(ctx), task.ID); err == nil && fresh != nil && fresh.Status.IsTerminal() {
		e.cascadeOrphanExecutions(context.WithoutCancel(ctx), task.ID)
		return
	}
	e.handleFailure(ctx, task, execution, fmt.Errorf("a program fault in Vornik ended the run (the log has the details): %v", p))
}

// ExecutionResult holds the result of a task execution.
type ExecutionResult struct {
	TaskID       string
	ExecutionID  string
	Status       persistence.ExecutionStatus
	ExitCode     int
	ErrorMessage *string
	Result       []byte
	Duration     time.Duration
}

// runExecution executes a task to completion with tracing.
func (e *Executor) runExecution(ctx context.Context, task *persistence.Task, execution *persistence.Execution) {
	// Create the main execution span
	ctx, span := e.tracer.Start(ctx, "executor.run",
		trace.WithAttributes(
			attribute.String("task_id", task.ID),
			attribute.String("execution_id", execution.ID),
			attribute.String("project_id", task.ProjectID),
		),
	)
	defer span.End()

	// Update handle with context containing trace span
	e.mu.Lock()
	continues := false
	if h, ok := e.activeExecutions[task.ID]; ok {
		h.ctx = ctx
		continues = h.continues
	}
	e.mu.Unlock()

	defer e.cleanupExecution(task.ID)
	defer e.endPanickedRun(ctx, task, execution)

	// Update execution + task status to RUNNING.
	//
	// Both transitions belong here: LeaseTask promotes the task to LEASED
	// (a scheduler-level lock), and a separate step is needed to mark it
	// RUNNING once actual work has begun. Without the task-level update the
	// UI, API, and external observers see "LEASED" for the entire execution
	// lifetime — misleading and indistinguishable from a stuck lease.
	//
	// We also mirror the status on the in-memory execution struct so that
	// the later `execRepo.Update(ctx, execution)` call (which persists the
	// whole object to update WorkflowID) does not clobber the Running
	// status back to Pending.
	execution.Status = persistence.ExecutionStatusRunning
	if err := e.execRepo.UpdateStatus(ctx, execution.ID, persistence.ExecutionStatusRunning); err != nil {
		e.logger.Warn().
			Str("execution_id", execution.ID).
			Str("task_id", task.ID).
			Err(err).
			Msg("failed to mark execution as RUNNING — status may remain PENDING in the API")
	}
	// Conditional on an unfinished row (GitHub #421): a cancel that landed
	// after the dispatch or resume but before this write must not be
	// overwritten, or the step guard below reads RUNNING and the run goes on.
	// Refused, the row keeps its terminal status and the step guard at the top
	// of the attempt loop (taskTerminalBeforeStep) ends the run without
	// dispatching a step. That guard is what acts on a refusal here: moving
	// or removing it needs an explicit stop in this branch instead.
	if moved, err := e.taskRepo.TransitionConditional(ctx, task.ID, persistence.CancellableTaskStatuses(),
		persistence.TaskStatusRunning, persistence.TransitionOpts{}); err != nil {
		e.logger.Warn().
			Str("task_id", task.ID).
			Err(err).
			Msg("failed to mark task as RUNNING — status may remain LEASED in the API")
	} else if !moved {
		e.logger.Info().
			Str("task_id", task.ID).
			Str("execution_id", execution.ID).
			Msg("task is no longer unfinished; not marking it RUNNING")
	} else {
		// handleFailure writes this struct back. With the status from before a
		// resume, the failed task looked as if it waited (GitHub #1418).
		task.Status = persistence.TaskStatusRunning
	}

	// Per-execution timeout. MaxAttempts controls retries, not timeout.
	timeout := e.config.DefaultTimeout

	// Calculate remaining attempts.
	//
	// `attempts` is the local counter used by the retry loop below.
	// The loop pre-increments (attempts++) at the top of each
	// iteration, so to have iteration N run as "attempt N" we start
	// at task.Attempt - 1. Without the offset the first iteration
	// would run at task.Attempt+1, silently losing one slot — a
	// fresh task (Attempt=1, MaxAttempts=3) would only run twice,
	// and a retried task bumped to Attempt=MaxAttempts would hit
	// the `attempts >= maxAttempts` guard below and fail instantly
	// with duration ~15 ms.
	if task.Attempt <= 0 {
		task.Attempt = 1
	}
	attempts := task.Attempt - 1
	maxAttempts := task.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = e.config.MaxRetries + 1
	}
	if maxAttempts <= 0 {
		maxAttempts = 1
	}

	plan, err := e.resolveExecutionPlan(ctx, task, execution)
	if err != nil {
		span.SetStatus(codes.Error, "failed to resolve workflow")
		span.RecordError(err)
		e.handleFailure(ctx, task, execution, err)
		return
	}
	// Again at execution, because a reload between creation and now can
	// change an agent workflow's reach (agent-administered Vornik §7.6).
	if rerr := e.checkReach(ctx, plan); rerr != nil {
		span.SetStatus(codes.Error, "agent workflow reach not approved")
		e.handleFailure(ctx, task, execution, rerr)
		return
	}

	// Per-task wall-clock hard cap. Workflow.MaxWallClock — when set —
	// bounds the entire execution including retries, container
	// startup, and post-step bookkeeping. The watchdog handles the
	// "no forward progress" failure mode reactively; this is the
	// proactive ceiling for "agent is making progress but the task
	// will simply not finish in human-reasonable time." Empty = no
	// cap (preserves the pre-feature behaviour for upgrades).
	//
	// When the workflow sets none (or an unparseable value), the daemon's
	// scheduler.execution_timeout (Config.DefaultMaxWallClock) is the cap;
	// a workflow's own value always wins, larger or smaller. Empty default =
	// no cap, as before (05-scheduler §4.12 C1, GitHub #142).
	if plan != nil && plan.workflow != nil {
		d, source, perr := effectiveWallClock(plan.workflow.MaxWallClock, e.config.DefaultMaxWallClock)
		if perr != nil {
			e.logger.Warn().
				Str("execution_id", execution.ID).
				Str("workflow_id", plan.workflow.ID).
				Str("max_wall_clock", plan.workflow.MaxWallClock).
				Err(perr).
				Msg("workflow MaxWallClock is set but unparseable — treating as unset")
		}
		if d > 0 {
			var cancelDeadline context.CancelFunc
			// With its cause, so a failure can tell the cap from a step's
			// own timeout (outcome-quality LLD §S7 #2).
			ctx, cancelDeadline = wallClockContext(ctx, d, source)
			// Wrap the original cancelation so the deadline timer
			// is released whether the goroutine exits via success,
			// failure, or shutdown.
			defer cancelDeadline()
			e.logger.Debug().
				Str("execution_id", execution.ID).
				Dur("max_wall_clock", d).
				Str("source", source).
				Msg("execution wall-clock cap armed")
		}
	}

	// Persist the resolved workflow ID — the initial execution record may
	// have a placeholder ("default-workflow") if the task had no explicit
	// workflow_id. The resolved ID from the project config is authoritative.
	span.SetAttributes(attribute.String("workflow_id", execution.WorkflowID))
	// ONE column. This was `execRepo.Update(ctx, execution)` — a whole-row
	// write issued to persist a single field, which also put back the
	// in-memory struct's Status (RUNNING, stamped just above) and its
	// StateSnapshot as loaded at dispatch. A pause landing in between was
	// erased by it: reason gone, RUNNING reinstated. Narrow writer, no
	// incidental fields, nothing to race (pause-write-ownership §3.2/§5.6).
	_ = e.execRepo.UpdateWorkflowID(ctx, execution.ID, execution.WorkflowID)

	// Resolve the project directory and set up workspace isolation.
	var projectDir string
	if e.config.ProjectWorkspacePath != "" && task.ProjectID != "" {
		projectDir = filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	}
	// Resolve the protected backlog file (the shared-state file
	// discardFailedTaskResidue leaves untouched and the prelude checkpoints)
	// once per task via the manager's traversal-safe resolution. "" when the
	// project has no backlog file / is non-autonomy / the path is invalid.
	// Design §4.4.
	backlogFile := resolveBacklogFile(e.workflows, e.config.ProjectWorkspacePath, task.ProjectID)

	// Bootstrap: ensure the project workspace is a git repo with at least
	// one commit, then give the task its own worktree. Every task that has a
	// project runs in a worktree or does not run: there is no shared mode
	// (process-spawn law S6-D1). The shared fallback mounted the project
	// directory read-write with its .git, so an agent could write .git/hooks
	// or .git/config that the daemon's next git command in the project ran on
	// the host. A bootstrap or worktree failure now fails the task
	// WORKSPACE_UNAVAILABLE before any container starts.
	//
	// Per-project lock guards the git+worktree setup so two tasks
	// on the same project can't race each other (worktree branch
	// collision). Lock window is
	// intentionally short — releases before the actual task run
	// kicks off so parallel executions across projects aren't
	// serialised. Wrapped in IIFE so a panic anywhere in the
	// setup block still unlocks (pre-2026-05-29 the inline unlock
	// would leak the lock on panic, deadlocking every subsequent
	// task on the same project).
	useWorktrees := projectDir != ""
	// An automatic resume adopts the worktree the failed attempt kept, or is
	// reset to a plain rerun here (permanent-failure design §8.3 D3).
	adoptKeptWorktree := e.adoptOrAbandonAutoResume(ctx, task, execution, plan, projectDir)
	var workspaceErr error
	func() {
		if !useWorktrees {
			return // no project workspace configured: nothing is mounted
		}
		if loadExecutionState(execution).CallResume != nil {
			// The steps before the call worked there (GitHub #1314). Going on
			// in an empty one would lose their work without a word.
			if !keptWorktreeUsable(projectDir, task.ID) {
				workspaceErr = newWorkspaceUnavailable("go on after the call", projectDir, errors.New("the task's worktree is gone or does not verify"))
				return
			}
			adoptKeptWorktree = true
		}
		unlockProject := e.wsLock().Lock(task.ProjectID)
		defer unlockProject()
		if continues && !adoptKeptWorktree {
			adoptKeptWorktree = e.adoptOwnWorktree(execution, projectDir)
		}
		if err := ensureGitRepo(ctx, projectDir, e.logger); err != nil {
			workspaceErr = newWorkspaceUnavailable("bootstrap the project's git repository", projectDir, err)
			return
		}

		// Deterministic pre-work rebase for forge tasks: reset the project clone
		// to current upstream before branching the worktree, so the agent's code
		// work starts from HEAD of the default branch. Best-effort + no-op for
		// non-forge tasks (see rebaseProjectToOrigin).
		//
		// CRITICAL: skip the rebase when the task already has children — that's a
		// delegating parent (e.g. github-router) RESUMING after its dev-pipeline
		// child merged a fix into this clone. A reset --hard to origin here would
		// discard the child's merged commits, leaving the publish step with
		// nothing to open a change request from (incident 2026-06-13). The child's
		// own first run already rebased before doing the code work.
		if spec, ok := forgeCheckoutSpec(task.Payload); ok {
			// Keep vornik-internal bookkeeping (.autonomy/, CURRENT_TASK.md, …)
			// out of the customer's repo for every forge task (parent + child).
			//
			// FORGE-ONLY IS LOAD-BEARING. Its sibling excludeEphemeralArtifactOutputs
			// runs from ensureGitRepo for every project; this one must not, and
			// "tidying" it to match would silently stop committing the autonomy
			// backlog marker — the durable state the checkpoint commit exists to
			// preserve. The two project shapes have different paramount invariants:
			// isolation from customer artifacts here, durable-state continuity
			// there. See workspace-state-hygiene-rollback-design §4.4a.
			excludeVornikInternalPaths(projectDir, e.logger)
			hasChildren := false
			if e.taskRepo != nil {
				if children, gErr := e.taskRepo.GetChildren(ctx, task.ID); gErr == nil && len(children) > 0 {
					hasChildren = true
				}
			}
			switch {
			case isMissionJob(task):
				// Its worktree does not start at the clone's HEAD, so the clone
				// is left as it is (missions design 10.15, GitHub #1260).
			case hasChildren:
				e.logger.Debug().Str("task_id", task.ID).
					Msg("pre-work checkout: skipped — task has children (resuming delegator; clone holds the child's merged work)")
			case spec.HeadRef != "":
				// PR-review task (github-review): materialize the change request's
				// head so the reviewer's working tree holds the PR's actual files,
				// not the base branch (incident 2026-06-13: reviewer "couldn't
				// locate any new files"). Falls back to the default-branch rebase
				// internally if the head fetch fails.
				//
				// ON HeadRef ALONE, not on IsChangeRequest too (design §17.3).
				// A CI-triggered review is not a pull-request EVENT — so
				// IsChangeRequest is correctly false — but it does review a
				// pull request's head, and the old conjunction sent it to the
				// default-branch rebase. Every CI-triggered review ran against
				// `main`, and reviewers reported the change on main rather than
				// the one in the diff they were handed. HeadRef is only ever set
				// where a head is known to materialize, so requiring
				// IsChangeRequest as well was redundant on every path that
				// reached here.
				checkoutForgeChangeRequest(ctx, projectDir, spec.HeadRef, spec.DefaultBranch, e.logger)
			default:
				// issue-fix and other forge tasks: start code work from HEAD of the
				// default branch.
				rebaseProjectToOrigin(ctx, projectDir, spec.DefaultBranch, e.logger)
			}
		} else if plan != nil {
			// Not a forge task: a project that opted in
			// (workspace.refresh_before_work) gets the same reset before a
			// scheduled or autonomous task, counted either way (executor
			// design §9.6, GitHub #400). A no-op for every other project.
			e.refreshBeforeWork(ctx, task, plan.project, projectDir, adoptKeptWorktree)
		}

		if adoptKeptWorktree {
			// keptWorktreeUsable verified it above; the resumed
			// step works where the failed one left off.
			plan.worktreeDir = worktreePath(projectDir, task.ID)
			plan.earlierWorkNotOn = e.earlierWorkNotOn(ctx, projectDir, revParseCommit(ctx, plan.worktreeDir, "HEAD"), task)
			return
		}

		// Create an isolated worktree for this task so parallel executions
		// don't share the working tree. Each attempt gets a fresh worktree
		// branched from HEAD; on success the branch is merged back.
		base, baseErr := e.startCommit(ctx, projectDir, task)
		if baseErr != nil {
			workspaceErr = newWorkspaceUnavailable("read the default branch from origin", projectDir, baseErr)
			return
		}
		if endErr := e.endContainerOnWorktree(ctx, projectDir, task.ID); endErr != nil {
			workspaceErr = newWorkspaceUnavailable("end the container that still uses the task's worktree", projectDir, endErr)
			return
		}
		wt, wtErr := createWorktreeAt(ctx, projectDir, task.ID, base, e.logger)
		if wtErr != nil {
			// Branch or directory may exist from a paused/interrupted prior run.
			// Remove it and retry once.
			removeWorktree(ctx, projectDir, worktreePath(projectDir, task.ID), task.ID, e.logger)
			wt, wtErr = createWorktreeAt(ctx, projectDir, task.ID, base, e.logger)
		}
		if wtErr != nil {
			workspaceErr = newWorkspaceUnavailable("create the task's worktree", projectDir, wtErr)
			return
		}
		plan.worktreeDir = wt
		plan.earlierWorkNotOn = e.earlierWorkNotOn(ctx, projectDir, base, task)
		e.recordBaseCommit(ctx, execution, wt)
	}()
	if workspaceErr != nil {
		e.logger.Error().Err(workspaceErr).Str("task_id", task.ID).Str("project_dir", projectDir).
			Msg("workspace unavailable — failing the task before any container starts (no shared mode, S6-D1)")
		span.SetStatus(codes.Error, "workspace unavailable")
		span.RecordError(workspaceErr)
		e.recordWorkspaceUnavailable(ctx, task, execution, plan, workspaceErr)
		e.handleFailure(ctx, task, execution, workspaceErr)
		return
	}

	// cleanupWorktree returns a non-nil error only on the success path
	// when the merge-back itself fails. A merge failure means the
	// worktree has commits that never landed on master — the task's
	// real output is inaccessible, so the task must be marked FAILED
	// rather than silently COMPLETED (the behaviour that hid
	// task_20260419194623_6b319f72664e632b's lost PROJECT_CONTEXT.md
	// update behind a misleading success message).
	cleanupWorktree := func(success bool) error {
		if !useWorktrees || plan.worktreeDir == "" {
			return nil
		}
		// Run the git operations on a context that survives task
		// cancellation (bug-sweep follow-up 2026-06-04).
		// removeWorktree already self-detaches internally, but
		// mergeWorktree runs every git command on the ctx it is
		// handed — a cancel racing retry exhaustion (the
		// cleanupWorktree(true) call sites below) would fail the
		// merge-back instantly and strand the task's committed work
		// in the worktree. Same detached-context pattern container
		// cleanup uses (container.go RemoveContainer).
		cleanupCtx := ctx
		if ctx.Err() != nil {
			var cancelCleanup context.CancelFunc
			cleanupCtx, cancelCleanup = context.WithTimeout(context.Background(), worktreeCleanupTimeout)
			defer cancelCleanup()
		}
		var mergeErr error
		defer e.wsLock().Lock(task.ProjectID)()
		switch {
		case success && isMissionJob(task):
			// Published as a draft, or kept for the task's next run; never
			// merged (missions design 10.15, GitHub #1260).
			if mergeErr = keepMissionWork(cleanupCtx, projectDir, plan.worktreeDir, task.ID, "", e.logger); mergeErr == nil {
				removeWorktree(cleanupCtx, projectDir, plan.worktreeDir, task.ID, e.logger)
				discardFailedTaskResidue(cleanupCtx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
				e.noteUnpublishedWork(cleanupCtx, projectDir, task, execution)
			}
		case success && !noMergeBack(task) && !isReplayTask(task):
			mergeErr = mergeWorktree(cleanupCtx, projectDir, plan.worktreeDir, task.ID, backlogFile, e.backlogLock(task.ProjectID), e.logger)
			if mergeErr != nil {
				// Pin the work to a ref no retry, prune or doctor fix
				// deletes, under the same project lock, and raise the
				// typed error that carries MERGE_FAILED (executor design
				// §9.5.2, permanent-failure design §9.2 M1; #353, #354).
				attempt := task.Attempt
				if attempts > attempt {
					attempt = attempts
				}
				mbe := &mergeBackError{err: mergeErr, projectDir: projectDir, worktreeDir: plan.worktreeDir}
				mbe.preserved, mbe.pinErr = preserveFailedWork(cleanupCtx, projectDir, plan.worktreeDir, task.ID, attempt, time.Now(), e.logger)
				e.metrics.RecordMergeBackPreserved(task.ProjectID, mbe.preserved, mbe.pinErr)
				mergeErr = mbe
			}
		case success && isReplayTask(task):
			// A counterfactual replay that succeeded: its worktree is
			// discarded, never merged into the project (#1076).
			removeWorktree(cleanupCtx, projectDir, plan.worktreeDir, task.ID, e.logger)
			discardFailedTaskResidue(cleanupCtx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
			e.countReplayRefused("merge")
		case noMergeBack(task):
			// An `attempts` child that succeeded: its candidate was harvested
			// when its step ended; its worktree is discarded, never merged,
			// and its residue (backlog deposits included) is not checkpointed
			// (collaborative-steps design §2.2a, #606).
			removeWorktree(cleanupCtx, projectDir, plan.worktreeDir, task.ID, e.logger)
			discardFailedTaskResidue(cleanupCtx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
			e.metrics.RecordAttemptWorktreeDiscarded(task.ProjectID)
		default:
			removeWorktree(cleanupCtx, projectDir, plan.worktreeDir, task.ID, e.logger)
			// Discard the failed task's non-worktree tracked-file residue
			// (the backlog marker is left for honest checkpointing). Design §4.2.
			discardFailedTaskResidue(cleanupCtx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
			// Then commit the backlog file alone, so a failed task's
			// deposits do not leave the clone dirty (§4.2b C, #307).
			checkpointBacklogAtTerminal(cleanupCtx, projectDir, backlogFile, task.ID, e.backlogLock(task.ProjectID), e.logger)
		}
		// Clear the pointer only when we actually removed the worktree.
		// On merge failure we deliberately leave the worktree in place
		// so the operator can salvage the commits.
		if mergeErr == nil {
			plan.worktreeDir = ""
		}
		return mergeErr
	}

	var lastErr error
	if attempts >= maxAttempts {
		lastErr = fmt.Errorf("task has no remaining attempts (%d/%d)", attempts, maxAttempts)
	}
retryLoop:
	for attempts < maxAttempts {
		attempts++

		// Reset the per-step visit counter + iteration counter at
		// the start of every retry attempt. Without this, a
		// workflow with maxStepVisits=1 (e.g. companion-rag-ingest)
		// is guaranteed to fail on attempt 2: attempt 1's
		// saveCheckpoint persisted visit_counts={step: 1} into
		// state, then attempt 2's first visit increments to 2 and
		// trips the "infinite rework loop" guard 35ms in — before
		// the agent has done anything. Observed 2026-05-28 on
		// retry-from-step + companion-rag-ingest, B-9.
		//
		// CompletedSteps is intentionally preserved: a retry that
		// genuinely advanced through some steps before failing
		// should resume from where it got, not restart. Only the
		// loop-protection counters reset.
		if attempts > 1 {
			// An approval withdrawn while the task waited to retry stops
			// the next attempt (review 20261002-a048 F2).
			if rerr := e.checkReach(ctx, plan); rerr != nil {
				lastErr = rerr
				break
			}
			retryState := loadExecutionState(execution)
			retryState.VisitCounts = nil
			retryState.Iterations = 0
			if err := e.saveExecutionState(ctx, execution, retryState); err != nil {
				e.logger.Warn().
					Err(err).
					Str("task_id", task.ID).
					Str("execution_id", execution.ID).
					Int("attempt", attempts).
					Msg("retry: failed to reset visit counter; attempt may fail immediately if step's maxVisits is tight")
			}
		}

		containerID, resultBytes, completedSteps, err := e.executeWorkflowAttempt(ctx, task, execution, plan, timeout)
		if err != nil {
			lastErr = err
			if errors.Is(err, errExecutionPaused) {
				span.SetStatus(codes.Ok, "execution paused")
				if plan.notDoneAgain {
					if mergeErr := cleanupWorktree(true); mergeErr != nil {
						e.sayNotMerged(ctx, task.ID, execution.ID, mergeErr)
					}
				}
				return
			}
			if IsLeadHandoff(err) {
				// Phase 25 — lead emitted checkpoint /
				// external_wait / closure_request. The task is
				// already in AWAITING_INPUT / AWAITING_EXTERNAL
				// (or stays COMPLETED for closure_request). The
				// execution itself succeeded; we record completion
				// + clean up the worktree, but skip handleSuccess
				// so its UpdateStatus(COMPLETED) doesn't overwrite
				// the conversational status the handoff stamped.
				span.SetStatus(codes.Ok, "lead handed off to operator")
				execution.CompletedSteps = completedSteps
				if err := e.recordFinished(ctx, func() error { return e.execRepo.RecordCompletion(ctx, execution.ID, resultBytes) }); err != nil {
					e.logger.Warn().Err(err).Str("task_id", task.ID).Str("execution_id", execution.ID).
						Msg("hand-off: the execution's end could not be written; it reads RUNNING until the task's next run")
				}
				if mergeErr := cleanupWorktree(true); mergeErr != nil {
					e.sayNotMerged(ctx, task.ID, execution.ID, mergeErr)
				}
				e.handleLeadHandoffFinalization(ctx, task, execution, containerID, resultBytes)
				return
			}
			// Graceful-shutdown bailout. When Shutdown(ctx) ran
			// pauseWithReason on this execution, it stopped the
			// agent container (which made waitForCompletion
			// return an error) and cancelled our ctx. The error
			// would otherwise look like a normal container
			// failure and walk into the retry loop — which would
			// then try to spawn a new container against a
			// runtime that's also being torn down, exhaust
			// attempts, and overwrite the row's PAUSED status
			// with FAILED. Bail out cleanly: the pause path
			// already wrote the right state to the DB, and
			// Recover() on next start will resume from the
			// checkpoint.
			if e.isShuttingDown() {
				e.logger.Info().
					Str("task_id", task.ID).
					Str("execution_id", execution.ID).
					Str("error", truncateStr(err.Error(), 200)).
					Msg("execution paused for shutdown — exiting goroutine cleanly")
				span.SetStatus(codes.Ok, "execution paused for shutdown")
				return
			}
			// Before anything below touches the task's rows, its worktree
			// (another node may use the same folder) or the project.
			if errors.Is(err, errRunLost) || e.runLost(ctx, task.ID) {
				e.stoodDown(task, execution)
				span.SetStatus(codes.Ok, "another node has the task")
				return
			}
			if errors.Is(err, context.Canceled) && e.isTaskCancelled(ctx, task.ID) {
				span.SetStatus(codes.Ok, "execution cancelled")
				_ = cleanupWorktree(false)
				// ctx is cancelled in this branch — run the workspace
				// reset / clean on a detached context so the git
				// commands actually execute (bug-sweep follow-up
				// 2026-06-04; same rationale as cleanupWorktree).
				resetCtx, cancelReset := context.WithTimeout(context.Background(), worktreeCleanupTimeout)
				if useWorktrees {
					e.inWorkspace(task.ProjectID, func() {
						cleanProjectDir(resetCtx, projectDir, e.logger, e.cleanExcludesFor(task.ProjectID)...)
					})
				}
				cancelReset()
				e.handleCancelled(ctx, task, execution)
				return
			}
			if errors.Is(err, errTaskTerminal) {
				// Another writer finished the task (operator CLOSE, a
				// scheduler FAILED) while this run was between steps
				// (05-scheduler.md §4.11). The task row is theirs: record
				// the execution as cancelled and discard the run's worktree
				// as a failed run does, but write no task status.
				span.SetStatus(codes.Ok, "task finished outside this execution")
				_ = cleanupWorktree(false)
				// Sweep first, as handleCancelled does, so no step outcome
				// is left pending behind a terminal execution (the
				// orphaned-step-outcomes design).
				e.sweepPendingOutcomes(context.WithoutCancel(ctx), execution.ID, string(stepoutcome.Cancelled))
				// Conditional, as in deferToForeignTerminal: the watchdog
				// records the execution FAILED (STUCK_EXECUTION) before the
				// task, and that record stands (§4.12 C4, GitHub #1251).
				_, _ = e.execRepo.TransitionStatusConditional(context.WithoutCancel(ctx), execution.ID,
					liveExecutionStatuses, persistence.ExecutionStatusCancelled)
				return
			}
			span.AddEvent("container_start_failed", trace.WithAttributes(
				attribute.String("error", err.Error()),
				attribute.Int("attempt", attempts),
			))
			if !e.shouldRetry(err) {
				break
			}
			if attempts >= maxAttempts {
				break
			}
			// Prepare a clean workspace for the retry attempt: remove the
			// failed worktree and create a fresh one from HEAD. A worktree
			// that cannot be re-created ENDS the retries (S6-D1): there is no
			// shared mode to fall back to.
			if useWorktrees {
				var wtErr error
				e.inWorkspace(task.ProjectID, func() {
					removeWorktree(ctx, projectDir, plan.worktreeDir, task.ID, e.logger)
					plan.worktreeDir = ""
					var base, wt string
					if base, wtErr = e.startCommit(ctx, projectDir, task); wtErr == nil {
						wt, wtErr = createWorktreeAt(ctx, projectDir, task.ID, base, e.logger)
					}
					if wtErr == nil {
						plan.worktreeDir = wt
						plan.earlierWorkNotOn = e.earlierWorkNotOn(ctx, projectDir, base, task)
						e.recordBaseCommit(ctx, execution, wt)
						return
					}
					// The failed attempt's worktree is already removed; discard
					// its tracked-file residue as cleanupWorktree(false) would
					// (design §4.2 of the workspace-hygiene design), since the
					// post-loop cleanup has no worktree left to key on.
					discardFailedTaskResidue(ctx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
					checkpointBacklogAtTerminal(ctx, projectDir, backlogFile, task.ID, e.backlogLock(task.ProjectID), e.logger)
				})
				if wtErr != nil {
					lastErr = newWorkspaceUnavailable("re-create the task's worktree before a retry", projectDir, wtErr)
					e.logger.Error().Err(lastErr).Str("task_id", task.ID).
						Msg("workspace unavailable — ending the retries (no shared mode, S6-D1)")
					e.recordWorkspaceUnavailable(ctx, task, execution, plan, lastErr)
					break
				}
			}
			if e.metrics != nil {
				e.metrics.RecordRetried(task.ProjectID)
			}
			if e.config.RetryDelay > 0 {
				// Use a labeled break so a cancelled ctx during the
				// retry-delay sleep exits the for-loop directly. A bare
				// `break` would only exit the select; the previous
				// follow-up `if ctx.Err() != nil { break }` worked but
				// was a refactor-trap (one cleanup pass and the bug
				// surfaces as spurious retry attempts after cancel).
				select {
				case <-ctx.Done():
					lastErr = ctx.Err()
					break retryLoop
				case <-time.After(e.config.RetryDelay):
				}
			}
			continue
		}

		span.AddEvent("container_started", trace.WithAttributes(
			attribute.String("container_id", containerID),
		))

		// Update handle with container ID
		e.mu.Lock()
		if h, ok := e.activeExecutions[task.ID]; ok {
			h.containerID = containerID
		}
		e.mu.Unlock()

		if e.runLost(ctx, task.ID) { // merge nothing, record nothing
			e.stoodDown(task, execution)
			span.SetStatus(codes.Ok, "another node has the task")
			return
		}

		// Success path — merge worktree back. If the merge itself fails,
		// the task has NOT actually succeeded from the operator's point
		// of view (output never reached master), so flip to the failure
		// handler and preserve the worktree branch for manual salvage.
		if mergeErr := cleanupWorktree(true); mergeErr != nil {
			span.SetStatus(codes.Error, "worktree merge failed")
			span.RecordError(mergeErr)
			// P1: Append MERGE_FAILED so the UI shows where it actually died
			// and avoid "done" status when changes are orphaned.
			execution.CompletedSteps = append(completedSteps, "MERGE_FAILED")
			// The message says only what is true about the work: pinned
			// at a ref, nothing to recover, or NOT pinned (executor design
			// §9.5.2 P2). The old "worktree preserved … for manual
			// recovery" held only until the retry removed the worktree.
			e.handleFailure(ctx, task, execution, fmt.Errorf(
				"agent steps succeeded but changes could not be merged to master: %w. %s",
				mergeErr, recoveryNote(mergeErr),
			))
			return
		}
		span.SetStatus(codes.Ok, "execution completed successfully")
		span.SetAttributes(attribute.Int("exit_code", 0))
		execution.CompletedSteps = completedSteps
		e.handleSuccess(ctx, task, execution, containerID, resultBytes)
		return
	}

	// All retries exhausted — decide whether to preserve the worktree.
	// A tool-iteration-limit failure is a partial-progress signal, not
	// a hard fail: the agent did real work before running out of
	// iterations, and the operator wants that work merged so a
	// follow-up CHECKPOINT task can continue from there. For every
	// other failure class the worktree is removed so a future task
	// starts from a known-clean main branch.
	errorClass := ClassifyExecutionFailure(lastErr, "")
	preserveWorkspace := errorClass == persistence.TaskFailureClassToolIterationLimit
	mergeFailed := false
	if preserveWorkspace {
		if mergeErr := cleanupWorktree(true); mergeErr != nil {
			// Merge of the partial work failed — fall back to the
			// hard-failure path so the operator sees the merge error
			// alongside the iteration-limit message.
			e.logger.Warn().Err(mergeErr).Str("task_id", task.ID).Str("recovery", recoveryNote(mergeErr)).
				Msg("checkpoint: worktree merge failed after iteration-limit; treating as terminal failure")
			// Say where the partial work is. mergeErr is the *mergeBackError
			// cleanupWorktree(true) returned, already pinned. %v, not %w:
			// the task's class stays the iteration limit (design §9.2 M1).
			lastErr = fmt.Errorf("%w\n\nthe partial work could not be merged: %v. %s", lastErr, mergeErr, recoveryNote(mergeErr))
			preserveWorkspace = false
			mergeFailed = true
			// cleanupWorktree(true) on merge failure leaves the worktree
			// in place for manual recovery — do not call removeWorktree
			// here.
		}
	} else if useWorktrees && plan.worktreeDir != "" && e.keepWorktreeForResume(task, lastErr, attempts) {
		// The class resumes at the failed step on the next attempt, which
		// must see this worktree (permanent-failure design §8.3 D3). Keep it;
		// everything else cleanupWorktree(false) does to the project still
		// runs. Never reached with the shipped (empty) mode table.
		keepCtx, cancelKeep := context.WithTimeout(context.WithoutCancel(ctx), worktreeCleanupTimeout)
		e.inWorkspace(task.ProjectID, func() {
			discardFailedTaskResidue(keepCtx, projectDir, backlogFile, task.ID, task.ProjectID, e.metrics, e.logger)
			checkpointBacklogAtTerminal(keepCtx, projectDir, backlogFile, task.ID, e.backlogLock(task.ProjectID), e.logger)
		})
		cancelKeep()
		e.logger.Info().Str("task_id", task.ID).Str("worktree", plan.worktreeDir).
			Msg("auto-resume: kept the failed attempt's worktree for the next attempt")
	} else {
		_ = cleanupWorktree(false)
	}
	if useWorktrees && !preserveWorkspace {
		// Skip cleanProjectDir when we just merged the worktree —
		// cleanup would discard the freshly-merged untracked files.
		e.inWorkspace(task.ProjectID, func() {
			cleanProjectDir(ctx, projectDir, e.logger, e.cleanExcludesFor(task.ProjectID)...)
		})
	}
	span.SetStatus(codes.Error, "execution failed")
	span.RecordError(lastErr)
	// Sync task.Attempt to the local in-execution counter before
	// handleFailure runs. Pre-fix the local `attempts` counter
	// drifted away from task.Attempt on every internal-retry loop
	// iteration: a fresh task.Attempt=1 task that ran 3 internal
	// tries would still have task.Attempt=1 in the DB, so
	// handleFailure's taskWillRetry check (persistence.TaskShouldRetry
	// → 1 < 3 → true) wrongly concluded "more retries available"
	// even though the budget was already spent. Without this sync,
	// the conditional-FAILED logic in handleFailure leaves the task
	// LEASED forever when the scheduler isn't around to observe and
	// re-queue (testing path), and creates a confusing
	// LEASED→FAILED→QUEUED bounce in production. Syncing here
	// makes task.Attempt the authoritative "tries done so far"
	// count for both layers (in-execution + scheduler) to read.
	if attempts > task.Attempt {
		task.Attempt = attempts
	}
	e.handleFailure(ctx, task, execution, lastErr)

	// After the parent is marked FAILED, schedule the follow-up
	// CHECKPOINT task. Done after handleFailure so the parent's
	// LastErrorClass is already TOOL_ITERATION_LIMIT in the DB when
	// the operator pivots to the child task — the dashboard chain
	// (parent FAILED:TOOL_ITERATION_LIMIT → child QUEUED:CHECKPOINT)
	// reads correctly.
	if preserveWorkspace && !mergeFailed {
		stepID := ""
		if execution.CurrentStepID != nil {
			stepID = *execution.CurrentStepID
		}
		errMsg := ""
		if lastErr != nil {
			errMsg = lastErr.Error()
		}
		// GitHub #1122: only a terminally failed task, one per parent, with
		// the failed execution's files.
		e.scheduleContinuationIfDone(ctx, task, execution.ID, stepID, errMsg)
	}
}

// liveExecutionStatuses are the execution statuses a cancel may move to
// CANCELLED: anything not already terminal (05-scheduler §4.12 C4).
var liveExecutionStatuses = []persistence.ExecutionStatus{
	persistence.ExecutionStatusPending, persistence.ExecutionStatusRunning, persistence.ExecutionStatusPaused,
}

// Where an execution's wall-clock cap came from.
const (
	wallClockSourceWorkflow = "workflow maxWallClock"
	wallClockSourceDefault  = "scheduler.execution_timeout"
)

// wallClockCause is the cause the execution's wall-clock cap records on the
// execution context, so a step or task failure can tell the cap from the
// step's own timeout (outcome-quality LLD §S7 #2, GitHub #142). Read it with
// wallClockCauseOf.
type wallClockCause struct {
	d      time.Duration
	source string
}

func (c *wallClockCause) Error() string {
	return fmt.Sprintf("the execution's wall-clock cap (%s, from %s) ran out", c.d, c.source)
}

// wallClockContext arms the execution's wall-clock cap with its cause.
func wallClockContext(ctx context.Context, d time.Duration, source string) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, &wallClockCause{d: d, source: source})
}

// wallClockCauseOf returns the cap's cause when the execution's wall-clock cap
// is what ended ctx, else nil. ctx must still descend from the execution
// context: a finaliser's detached context (context.WithoutCancel) has no
// cause, so read it before detaching.
func wallClockCauseOf(ctx context.Context) *wallClockCause {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	var c *wallClockCause
	if errors.As(context.Cause(ctx), &c) {
		return c
	}
	return nil
}

// effectiveWallClock resolves the whole-execution cap: the workflow's
// maxWallClock when it is set and parses to a positive duration, otherwise
// the daemon default def (0 = none). perr reports an unparseable workflow
// value, which is treated as unset (05-scheduler §4.12 C1).
func effectiveWallClock(workflowValue string, def time.Duration) (d time.Duration, source string, perr error) {
	d, perr = registry.WallClockCap(workflowValue)
	if d > 0 {
		return d, wallClockSourceWorkflow, perr
	}
	if def > 0 {
		return def, wallClockSourceDefault, perr
	}
	return 0, "", perr
}

// Cancel stops a running execution.
func (e *Executor) Cancel(taskID string) error {
	// Snapshot the handle's mutable fields under the lock. Pre-fix
	// the read of handle.containerID happened after Unlock, racing
	// with runExecution's lock-protected write — a lost race meant
	// containerID was zero, the StopContainer call was skipped, and
	// the agent container kept running (and billing) past the
	// operator's cancel.
	e.mu.Lock()
	handle, exists := e.activeExecutions[taskID]
	if !exists {
		e.mu.Unlock()
		return fmt.Errorf("%w: task %s", ErrNoActiveExecution, taskID)
	}
	containerID := handle.containerID
	cancelFn := handle.cancel
	startedAt := handle.startedAt
	projectID := handle.projectID
	e.mu.Unlock()

	// Cancel can be invoked during daemon shutdown as well as during normal
	// operation. Derive a detached context with a short deadline so DB /
	// container operations can't hang the caller if the backing services are
	// themselves draining.
	dbCtx, dbCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dbCancel()
	// Conditional on a non-terminal status (05-scheduler §4.12 C4, GitHub
	// #142). A canceller through taskcancel already moved the row, so these
	// are refused no-ops for it; the watchdog's stuck-execution teardown runs
	// after its FAILED write, which a plain write here used to rewrite as
	// CANCELLED; and the renewal escalation can no longer write CANCELLED over
	// a row that just reached COMPLETED (the race §4.11 left open).
	_, _ = e.taskRepo.TransitionConditional(dbCtx, taskID, persistence.CancellableTaskStatuses(),
		persistence.TaskStatusCancelled, persistence.TransitionOpts{})
	if exec, err := e.execRepo.GetByTaskID(dbCtx, taskID); err == nil && exec != nil {
		_, _ = e.execRepo.TransitionStatusConditional(dbCtx, exec.ID, liveExecutionStatuses, persistence.ExecutionStatusCancelled)
	}
	// Adaptive-route flows leave a PAUSED first execution that never
	// finalises after the second execution drives the task to a
	// terminal state — sweep it now so config reload + cleanup
	// scanners don't see an orphan.
	e.cascadeOrphanExecutions(dbCtx, taskID)

	if cancelFn != nil {
		cancelFn()
	}

	// runExecution writes containerID under e.mu after the container
	// is started. If we snapshotted a zero-string, the container may
	// have been started just after our snapshot — re-read once under
	// the lock to catch that race.
	if containerID == "" {
		e.mu.Lock()
		if h, ok := e.activeExecutions[taskID]; ok {
			containerID = h.containerID
		}
		e.mu.Unlock()
	}

	var stopErr error
	if containerID != "" {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		// The result used to be discarded outright. A container we asked to
		// stop and could not is still running and still billing while its row
		// says CANCELLED — the quiet version of the very bug §4.7 is about —
		// so it is now reported to the caller and logged here.
		stopErr = e.runtime.StopContainer(stopCtx, containerID, true)
		stopCancel()
		if stopErr != nil {
			e.logger.Warn().Err(stopErr).
				Str("task_id", taskID).
				Str("container_id", containerID).
				Msg("cancel: container did not stop — it may still be running and billing")
		}
	}

	if e.metrics != nil {
		duration := time.Since(startedAt).Seconds()
		e.metrics.RecordCancelled(projectID, duration)
	}

	return stopErr
}

// ErrNoActiveExecution reports that the executor is not running the named task.
// It is the ordinary answer for a queued or already-finished task, NOT a
// failure — callers distinguish it with errors.Is rather than by matching the
// message, so the wording stays free to change.
var ErrNoActiveExecution = errors.New("no active execution")

// HasRun says whether the task was ever started. A node without an executor may
// resume only a task that was not: the queue starts any other at its first step
// again (GitHub #1573).
func HasRun(ctx context.Context, repo persistence.ExecutionRepository, taskID string) (bool, error) {
	if repo == nil {
		return false, nil
	}
	exec, err := repo.GetByTaskID(ctx, taskID)
	if errors.Is(err, persistence.ErrNotFound) {
		return false, nil
	}
	return exec != nil, err
}

// PausableWithoutExecution is the set of task statuses an operator handler
// may flip to PAUSED by a bare conditional write AFTER Pause has answered
// ErrNoActiveExecution. It is the pause from-set without RUNNING.
//
// A RUNNING row the live map does not know is either a snapshot that went
// stale — the row became RUNNING after the handler read it — or a run this
// daemon does not own. Flipping it to PAUSED records a pause nothing
// performed: the container keeps executing behind a row that says it does
// not (backlog 2026-08-21 "Pause is gated on a stale task status too";
// 05-scheduler.md §4.8). The handler gets a conflict instead and retries,
// by which time the live map has the handle. One list, here, so the API and
// UI handlers cannot diverge on it — §4.7's four-site lesson.
//
// It is also the set of a node that has no executor: the console node of a
// cluster (GitHub #1573).
var PausableWithoutExecution = []persistence.TaskStatus{
	persistence.TaskStatusPending,
	persistence.TaskStatusQueued,
	persistence.TaskStatusLeased,
	persistence.TaskStatusWaitingForChildren,
	persistence.TaskStatusAwaitingInput,
	persistence.TaskStatusAwaitingExternal,
}

// CancelIfActive tears down a live execution for taskID if the executor is
// running one, and reports whether it was.
//
// This is the ONLY correct way to decide whether a cancelled task needs its
// container stopped. `activeExecutions` is written by the goroutine that owns
// the container, under e.mu, so it is the authoritative and race-free answer;
// a `tasks.status` value is a snapshot of a row the cancel path is itself about
// to change. Four call sites used to gate teardown on that snapshot, and the
// transitions they gate accept PENDING/QUEUED/LEASED/RUNNING/
// WAITING_FOR_CHILDREN — so a task observed as LEASED that reached RUNNING
// before the conditional write had its row flipped and its container left
// alive, claimed by no row and sought by no reaper (reported 2026-08-20).
//
// Deliberately takes no context: teardown must not be abandoned because the
// HTTP request that asked for it went away. Cancel builds its own detached,
// deadline-bound contexts for exactly that reason.
//
// The two false cases must stay distinguishable, which is why this is not a
// bare bool: (false, nil) is "nothing to stop", routine for a queued task,
// while (true, err) is a container still running that we failed to stop.
//
// Design of record: https://docs.vornik.io §4.7.
func (e *Executor) CancelIfActive(taskID string) (hadExecution bool, err error) {
	if e == nil || taskID == "" {
		return false, nil
	}
	e.mu.Lock()
	_, exists := e.activeExecutions[taskID]
	e.mu.Unlock()
	if !exists {
		return false, nil
	}
	// Cancel re-resolves the handle under the lock; a concurrent completion
	// between our check and its own is reported as "no active execution",
	// which for our purposes is the same routine outcome.
	if cerr := e.Cancel(taskID); cerr != nil {
		if errors.Is(cerr, ErrNoActiveExecution) {
			return false, nil
		}
		return true, cerr
	}
	return true, nil
}

// Stop cancels all in-flight executions and waits for their goroutines to
// exit, bounded by the supplied context. It is safe to call Stop multiple
// times and before any execution has been started. Callers should run Stop
// before closing the database the executor depends on.
func (e *Executor) Stop(ctx context.Context) error {
	if e == nil {
		return nil
	}
	return e.stop(ctx, false)
}

// stop is Stop. After Shutdown (refuse) the executor goes on refusing new runs:
// the HTTP server closes later, and a resume in between started one (GitHub
// #1495).
func (e *Executor) stop(ctx context.Context, refuse bool) error {
	e.mu.Lock()
	if e.cancel != nil {
		e.cancel()
	}
	// Per-handle cancel so an execution blocked on a runtime call unwinds
	// promptly even if it's using a derived context.
	for _, h := range e.activeExecutions {
		if h != nil && h.cancel != nil {
			h.cancel()
		}
	}
	// Reset e.ctx / e.cancel so a subsequent ExecuteWithContext or
	// recoverExecution call lazy-initializes a fresh context. Without
	// this reset, callers see e.ctx != nil and derive a child of an
	// already-cancelled context, which causes the new execution to
	// fail immediately with context.Canceled — looks like a real
	// failure to the operator and burns retry budget.
	e.ctx = nil
	e.cancel = nil
	// Also reset shuttingDown — 2026-05-29 audit fix. Pre-fix
	// Shutdown set the flag and Stop never cleared it, so a
	// Stop()+Recover() cycle on the same Executor instance (used
	// in tests + the graceful-restart path) silently rejected
	// every recoverExecution call with "executor is shutting
	// down". Stop is the canonical "back to drain-then-restart-
	// able" state — clearing the flag here matches that contract.
	e.shuttingDown = refuse
	e.mu.Unlock()

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown is the graceful counterpart to Stop. Where Stop just
// cancels every running execution (the agent's last few seconds of
// work since the last checkpoint are lost), Shutdown:
//
//  1. Sets the shuttingDown flag so the scheduler can't lease new
//     tasks into us mid-drain.
//  2. Lists every active execution and calls pauseWithReason on
//     each. That stops the agent container with SIGTERM (giving it
//     a chance to flush result.json), stamps state.PausedReason =
//     "shutdown" in the snapshot, and marks the execution PAUSED
//     in the DB.
//  3. Waits for the per-execution goroutines to wind down within
//     ctx's deadline.
//
// On the next daemon start, Recover() finds the PAUSED-with-reason-
// shutdown executions and re-runs them from the last checkpoint.
// Each step's defer-recorded outcome and the saveCheckpoint between
// steps mean the resumed run picks up at the next step boundary —
// at most one step's worth of work is repeated, never lost.
//
// Hard kill (SIGKILL on the daemon, OOM, host shutdown) bypasses
// this entirely; in that case the existing Recover() path still
// rescues RUNNING executions but without the clean SIGTERM hand-off
// to the agent container, so the agent's in-flight LLM call is
// abandoned. That's the boundary of "graceful".
func (e *Executor) Shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	// Claim every active execution's pause in the SAME critical section that
	// sets shuttingDown and snapshots the active set. That ordering is the
	// whole fix: shuttingDown is the signal the in-flight goroutines are
	// waiting on, so the instant this lock is released they may bail and
	// delete their own handles. A claim taken afterwards — or an authority
	// resolved from activeExecutions afterwards, which is what this used to
	// do — loses that footrace and writes no pause at all
	// (pause-write-ownership design §2, §5.1).
	//
	// The handles are snapshotted too, so the pause path has the container id
	// and cancel func it needs without a second lookup that could miss.
	e.mu.Lock()
	e.shuttingDown = true
	claimed := make([]*executionHandle, 0, len(e.activeExecutions))
	for id, h := range e.activeExecutions {
		if e.claimPause(id, PauseReasonShutdown) {
			claimed = append(claimed, h)
		}
	}
	e.mu.Unlock()

	if len(claimed) == 0 {
		// No active executions — Stop() is the right cleanup path
		// (still cancels e.ctx, releases timers, etc).
		return e.stop(ctx, true)
	}

	e.logger.Info().Int("active_executions", len(claimed)).
		Msg("executor: shutdown — pausing active executions for resume on next start")

	// Test seam, nil in production: fires after the active set has been
	// snapshotted and before any execution is paused. It exists so a test
	// can force the interleaving this path used to lose — the in-flight
	// goroutine observing shuttingDown, bailing, and deleting its own
	// handle before the pause loop reaches it (pause-write-ownership
	// design §7). Hoping for it costs 6000 runs to see 9 times.
	if e.testHookAfterShutdownSnapshot != nil {
		e.testHookAfterShutdownSnapshot()
	}

	for _, handle := range claimed {
		if _, err := e.pauseClaimedHandle(handle, PauseReasonShutdown); err != nil {
			// Don't abort the loop on one bad pause — we want to do
			// the best we can across every active execution. The
			// per-execution log message is enough; an aggregate
			// failure would just hide the per-task ones.
			e.logger.Warn().Err(err).Str("task_id", handle.taskID).
				Msg("executor: shutdown: pause failed (execution will be recovered as RUNNING)")
		}
	}

	// stop drains the wg and respects ctx for the wait budget.
	return e.stop(ctx, true)
}

func (e *Executor) isShuttingDown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shuttingDown
}

// shuttingDownOrCancelled returns true when the daemon is tearing down or
// the context has been cancelled. Callers that are about to route a failed
// step to on_fail must check this first: routing on_fail during shutdown
// walks the failure graph while the runtime is being torn down — it starts
// more containers against a closing socket, exhausts retry budget, and
// overwrites the PAUSED status with FAILED (Signature B, restart-induced
// in-flight FAILED, 2026-06-21). Return the local error upward so the
// existing isShuttingDown() bail-out arm in runExecution handles it cleanly
// → PAUSED-for-resume, NOT FAILED.
func (e *Executor) shuttingDownOrCancelled(ctx context.Context) bool {
	return e.isShuttingDown() || ctx.Err() != nil
}

// ActiveCount returns the number of currently active executions.
func (e *Executor) ActiveCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.activeExecutions)
}

// IsExecuting returns whether a task is currently being executed.
// InFlightStep reports the agent step this executor is running for
// executionID (watchdog.InFlightStepSource; outcome-quality §S8.8).
// One execution runs one agent step at a time: each branch of a parallel or
// `attempts` step is a child task with an execution of its own (GitHub #1756).
func (e *Executor) InFlightStep(executionID string) (stepoutcome.InFlightStep, bool) {
	if e == nil || executionID == "" {
		return stepoutcome.InFlightStep{}, false
	}
	v, ok := e.inFlightSteps.Load(executionID)
	if !ok {
		return stepoutcome.InFlightStep{}, false
	}
	s, ok := v.(*stepoutcome.InFlightStep)
	if !ok || s == nil {
		return stepoutcome.InFlightStep{}, false
	}
	return *s, true
}

// TaskModels is every model a role of swarm could run task on: what
// executeAgentStep would start it on now (an operator's override, an
// `attempts` branch's model, a replay's, the role's, the agents' default), and
// the role's model and backup model. task may be nil.
func (e *Executor) TaskModels(task *persistence.Task, swarm *registry.Swarm) []string {
	var models []string
	for i := range swarm.Roles {
		role := &swarm.Roles[i]
		for _, m := range []string{e.effectiveRoleModelForTask(task, role), role.Model, role.ModelFallback} {
			if m != "" {
				models = append(models, m)
			}
		}
	}
	return models
}

// noteInFlightStep records the agent step now running for execution and
// returns the record, which clearInFlightStep takes back.
func (e *Executor) noteInFlightStep(execution *persistence.Execution, stepID, role, model string, startedAt time.Time) *stepoutcome.InFlightStep {
	if e == nil || execution == nil || execution.ID == "" {
		return nil
	}
	s := &stepoutcome.InFlightStep{StepID: stepID, Role: role, Model: model, StartedAt: startedAt}
	e.inFlightSteps.Store(execution.ID, s)
	return s
}

// clearInFlightStep removes s if it is still the execution's record.
func (e *Executor) clearInFlightStep(execution *persistence.Execution, s *stepoutcome.InFlightStep) {
	if e == nil || execution == nil || s == nil {
		return
	}
	e.inFlightSteps.CompareAndDelete(execution.ID, s)
}

func (e *Executor) IsExecuting(taskID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, exists := e.activeExecutions[taskID]
	return exists
}

// No TaskLogs accessor (GitHub #294, 2026-10-08): it ran `podman logs` for
// REST, UI and support-report requests, against the process-spawn law. The
// only container-log read is the step-failure capture in executeAgentStep;
// request paths read api.HeldTaskLog (TestSpawnLaw_ContainerLogsReadOnlyOnStepFailure).

// cleanupExecution removes the execution from active tracking and
// syncs the active-execution gauge so it reflects reality.
//
// For RECOVERED executions (those started by Recover after a daemon
// restart, not by the live scheduler dispatch), this method is also
// responsible for releasing the task's lease and updating its
// status. The recovery path has no scheduler.dispatchViaExecutor
// goroutine watching, so without an explicit self-release the task
// would sit in RUNNING state until the scheduler's recovery loop
// noticed the orphan and waited out its 90-second idle-grace
// window. Reproduced 2026-05-07 — task
// task_20260507204558_88382830f8da1aaf was stuck in RUNNING for
// 3+ minutes after its post-restart execution failed, only
// transitioning when the operator cancelled it manually.
//
// A release that the storage lost is repeated (releaseAgain). The
// recovery loop's idle-grace path is the fallback after that.
func (e *Executor) cleanupExecution(taskID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	handle := e.activeExecutions[taskID]
	delete(e.activeExecutions, taskID)
	e.syncActiveGaugeLocked()
	if handle == nil {
		return
	}
	// Release the per-execution context.WithCancel child of e.ctx.
	// Without this every completed execution leaks one entry in the
	// parent context's child-list — slow but unbounded growth.
	if handle.cancel != nil {
		handle.cancel()
	}
	if !handle.recovered && !handle.resumed {
		return
	}
	if !e.releaseRecoveredTask(handle) && handle.leaseID != "" {
		go e.releaseAgain(handle)
	}
}

// releaseTries and releasePause bound releaseAgain. Each try holds e.mu for up
// to 5 s, so they are few; after them lease recovery takes over.
const (
	releaseTries = 5
	releasePause = 2 * time.Second
)

// releaseAgain repeats a release that the storage lost (GitHub #1675). It ends
// when another run of the task has started here, or when the task is no longer
// under this run's lease: another node may have it by then.
func (e *Executor) releaseAgain(handle *executionHandle) {
	for range releaseTries {
		time.Sleep(releasePause)
		if e.isShuttingDown() {
			return
		}
		e.mu.Lock()
		handle.again = true
		_, active := e.activeExecutions[handle.taskID]
		done := active || e.releaseRecoveredTask(handle)
		e.mu.Unlock()
		if done {
			return
		}
	}
	e.logger.Warn().Str("task_id", handle.taskID).Int("tries", releaseTries).
		Msg("recovered execution: the task's lease could not be given back; lease recovery clears it after it expires")
}

// leaseOf is the lease a task is under, or "".
func leaseOf(task *persistence.Task) string {
	if task.LeaseID == nil {
		return ""
	}
	return *task.LeaseID
}

// releaseRecoveredTask does for a run that no dispatch watches (a restart or
// Executor.Resume went on with it) what the scheduler does for the others, by the
// same rule (persistence.AfterRun, 05-scheduler amendments 2026-12-25 and
// 2026-12-26, GitHub #1418, #1427). The caller holds e.mu, so
// no other run of the task starts between its reads and its write.
//
// Uses a 5-second background context so a daemon shutting down
// concurrently doesn't strand the release on the cancelled execution
// context. It answers false when the storage failed before a waiting task's lease
// was given back; releaseAgain then repeats it (GitHub #1675).
func (e *Executor) releaseRecoveredTask(handle *executionHandle) (done bool) {
	taskID := handle.taskID
	if e.taskRepo == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	task, err := e.taskRepo.Get(ctx, taskID)
	if err != nil || task == nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).
			Msg("recovered execution: failed to load task for self-release")
		return err == nil || errors.Is(err, persistence.ErrNotFound)
	}
	leaseID := leaseOf(task)
	if handle.lost || leaseLost(task, handle.leaseID, handle.attempt) {
		return true // another node's, or lease recovery has queued it (run_lease.go)
	}
	if leaseID != handle.leaseID && (leaseID != "" || handle.again) {
		return true // the scheduler leased the task meanwhile, and reads the end itself
	}
	paused, pausing := false, false
	if e.execRepo != nil {
		exec, err := e.execRepo.GetByTaskID(ctx, taskID)
		if err != nil && !errors.Is(err, persistence.ErrNotFound) {
			e.logger.Warn().Err(err).Str("task_id", taskID).
				Msg("recovered execution: failed to load the execution for self-release")
			return false
		}
		if exec != nil {
			_, claimed := e.pauseClaim(taskID)
			paused = exec.Status == persistence.ExecutionStatusPaused
			pausing = claimed && slices.Contains(liveExecutionStatuses, exec.Status)
		}
	}
	if pausing && (task.Status == persistence.TaskStatusRunning || task.Status == persistence.TaskStatusLeased) {
		return true // the pause writes the rows; after a shutdown, Recover goes on from them
	}
	switch persistence.AfterRun(task.Status, paused) {
	case persistence.RunSettled, persistence.RunWaits:
		if leaseID == "" {
			return true
		}
		// Only the lease is given back. PENDING replaces a RUNNING that a
		// lost write left on a paused run, as in the scheduler.
		if err := e.taskRepo.ReleaseLease(ctx, taskID, leaseID, persistence.TaskStatusPending, persistence.ReleaseOptions{KeepStatus: true}); err != nil {
			e.logger.Warn().Err(err).Str("task_id", taskID).Str("status", string(task.Status)).
				Msg("recovered execution: lease cleanup failed")
			return errors.Is(err, persistence.ErrLeaseNotFound)
		}
		return true
	}
	e.releaseUnfinished(ctx, task, leaseID)
	return true
}

// releaseUnfinished queues the task of a run that failed again, or ends it as
// FAILED when no attempt is left. leaseID is the run's own lease, or "".
func (e *Executor) releaseUnfinished(ctx context.Context, task *persistence.Task, leaseID string) {
	taskID := task.ID
	// Decide retry vs terminal using the same logic as
	// scheduler.TaskCompleted. The handleFailure path has already
	// stamped LastError + LastErrorClass; we just need the status
	// + lease release here.
	maxAttempts := task.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	attempt := task.Attempt
	if attempt <= 0 {
		attempt = 1
	}
	newStatus := persistence.TaskStatusFailed
	releaseOpts := persistence.ReleaseOptions{
		Attempt:     attempt,
		MaxAttempts: maxAttempts,
	}
	if task.LastError != nil {
		releaseOpts.Error = *task.LastError
	}
	class := ""
	if task.LastErrorClass != nil {
		class = *task.LastErrorClass
	}
	next, retry := attempt+1, persistence.TaskShouldRetry(attempt, maxAttempts, class)
	if e.AttemptNotSpent(taskID) { // as in the scheduler (GitHub #492)
		next, retry = attempt, persistence.TaskRetryAfterUnspentAttempt(maxAttempts, class)
	}
	if retry {
		newStatus = persistence.TaskStatusQueued
		releaseOpts.Attempt = next
	}

	// 2026-05-16 fix. retry-from-step initiated executions don't
	// carry a leaseID (the scheduler wasn't involved in dispatching
	// them), so ReleaseLease — which requires a non-empty leaseID
	// for safety since the 2025.12 lease-misuse guard — fails with
	// "leaseID required". Operator-observed dead-end on
	// task_20260516015931_2c9658cb6a103380: the warn log was
	// emitted, no fallback fired, the task stayed in its non-
	// terminal status forever because the scheduler's recovery
	// loop only picks up tasks with expired leases (LEASED/RUNNING
	// with lease_expires_at < now). A leaseless RUNNING task with
	// no lease columns doesn't match — operator's only escape was
	// a manual UI Retry click.
	//
	// Use TransitionConditional as the leaseless analog:
	//   - matches the live non-terminal status as the WHERE gate
	//     so a concurrent scheduler-side requeue can't race us
	//   - clears any half-set lease columns
	//   - persists attempt + max_attempts + last_error on the
	//     same UPDATE so the row is consistent after the call
	if leaseID == "" {
		fromStatuses := []persistence.TaskStatus{
			persistence.TaskStatusLeased,
			persistence.TaskStatusRunning,
			persistence.TaskStatusPending,
		}
		transOpts := persistence.TransitionOpts{
			ClearLease:     true,
			Attempt:        releaseOpts.Attempt,
			MaxAttempts:    releaseOpts.MaxAttempts,
			LastError:      task.LastError,
			LastErrorClass: task.LastErrorClass,
		}
		moved, err := e.taskRepo.TransitionConditional(ctx, taskID, fromStatuses, newStatus, transOpts)
		if err != nil {
			e.logger.Warn().Err(err).
				Str("task_id", taskID).
				Str("new_status", string(newStatus)).
				Msg("recovered execution: leaseless transition failed; scheduler recovery loop will pick up after grace window")
			return
		}
		if !moved {
			e.logger.Info().
				Str("task_id", taskID).
				Str("current_status", string(task.Status)).
				Str("new_status", string(newStatus)).
				Msg("recovered execution: leaseless transition lost race; another caller already moved the row")
			return
		}
		e.logger.Info().
			Str("task_id", taskID).
			Str("new_status", string(newStatus)).
			Int("attempt", releaseOpts.Attempt).
			Int("max_attempts", maxAttempts).
			Msg("recovered execution: leaseless self-release; task transitioned to retry/terminal without waiting for scheduler grace window")
		return
	}

	if err := e.taskRepo.ReleaseLease(ctx, taskID, leaseID, newStatus, releaseOpts); err != nil {
		e.logger.Warn().Err(err).
			Str("task_id", taskID).
			Str("new_status", string(newStatus)).
			Msg("recovered execution: ReleaseLease failed; scheduler recovery loop will pick up after grace window")
		return
	}
	e.logger.Info().
		Str("task_id", taskID).
		Str("new_status", string(newStatus)).
		Int("attempt", releaseOpts.Attempt).
		Int("max_attempts", maxAttempts).
		Msg("recovered execution: self-released; task moved to terminal state without waiting for scheduler grace window")
}

// syncActiveGauge updates the vornik_executor_active gauge from the
// actual activeExecutions map. Must be called while e.mu is held.
func (e *Executor) syncActiveGaugeLocked() {
	if e.metrics == nil {
		return
	}
	counts := make(map[string]int)
	for _, h := range e.activeExecutions {
		counts[h.projectID]++
	}
	e.metrics.SetActiveGauge(counts)
}

// getStartTime returns the start time for an execution.
func (e *Executor) getStartTime(taskID string) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h, ok := e.activeExecutions[taskID]; ok {
		return h.startedAt
	}
	return time.Now()
}

// isTaskCancelled reports whether the task row is CANCELLED.
//
// It is asked on the run loop's cancel branch, with the context the cancel has
// just ended; a read on that context fails, so it always answered false and a
// genuine operator cancel fell through to the failure path (outcome-quality
// LLD §S1 D1). The read is detached and bounded.
func (e *Executor) isTaskCancelled(ctx context.Context, taskID string) bool {
	ctx, cancel := finaliserContext(ctx)
	defer cancel()
	task, err := e.taskRepo.Get(ctx, taskID)
	return err == nil && task != nil && task.Status == persistence.TaskStatusCancelled
}

// pruneAllWorktrees runs `git worktree prune` for every project
// directory under ProjectWorkspacePath. Called once at startup to
// clean up stale worktree metadata left by a previous daemon run
// (e.g. after a crash). Worktrees for task IDs in `preserve` are
// retained — those have an in-flight execution row in the DB that
// the recovery loop will adopt. Pruning their worktree out from
// under the recovered goroutine is the bug T-4ae6 demonstrated.

// cleanExcludesFor returns the extra git-clean exclusions for a
// project's main workspace cleanup. Default excludes (.worktrees/
// + .autonomy/) are applied unconditionally inside cleanProjectDir;
// this helper covers the case where an operator pointed
// ProjectAutonomy.ContextFilePath or .UserContextFilePath outside
// the default .autonomy/ namespace and would otherwise see their
// untracked operator doc wiped on the next cleanup pass.
//
// Returns nil for unknown projects or when both autonomy paths sit
// inside .autonomy/ (the blanket default already covers them).
func (e *Executor) cleanExcludesFor(projectID string) []string {
	if e.workflows == nil || projectID == "" {
		return nil
	}
	proj := e.workflows.GetProject(projectID)
	if proj == nil {
		return nil
	}
	var out []string
	if dir := projectCleanExcludeDir(proj.Autonomy.ContextFilePath); dir != "" {
		out = append(out, dir)
	}
	if dir := projectCleanExcludeDir(proj.Autonomy.UserContextFilePath); dir != "" {
		out = append(out, dir)
	}
	return out
}

// startupPruneDecider is the startup prune's ownership rule (executor design
// §9.5.5 O1, GitHub #357): a worktree is removed only when this daemon's own
// database knows its task and the task is terminal. In-flight tasks
// (preserve), non-terminal tasks, unknown tasks (another daemon sharing the
// workspace root, or a row deleted by hand) and lookup errors are all kept.
func (e *Executor) startupPruneDecider(preserve map[string]struct{}) pruneDecider {
	return func(ctx context.Context, taskID string) (bool, string) {
		if _, inFlight := preserve[taskID]; inFlight {
			return false, "in-flight execution will adopt this worktree"
		}
		if e.taskRepo == nil {
			return false, "no task repository: ownership cannot be proven"
		}
		task, err := e.taskRepo.Get(ctx, taskID)
		if errors.Is(err, persistence.ErrNotFound) || (err == nil && task == nil) {
			e.logger.Warn().Str("task_id", taskID).
				Msg("startup prune: worktree belongs to a task this daemon's database does not know — keeping it (another daemon may share this workspace root)")
			return false, "task unknown to this daemon's database"
		}
		if err != nil {
			return false, "task lookup failed: " + err.Error()
		}
		switch task.Status {
		case persistence.TaskStatusCompleted, persistence.TaskStatusFailed,
			persistence.TaskStatusCancelled, persistence.TaskStatusClosed:
			return true, "task " + string(task.Status)
		}
		return false, "task " + string(task.Status) + " may run again"
	}
}

func (e *Executor) pruneAllWorktrees(ctx context.Context, decide pruneDecider) {
	if e.config.ProjectWorkspacePath == "" {
		return
	}
	entries, err := os.ReadDir(e.config.ProjectWorkspacePath)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		projectDir := filepath.Join(e.config.ProjectWorkspacePath, entry.Name())
		// Lock-on-mutation: prune is a workspace writer. Hold the
		// per-project workspace lock for THIS project only, releasing
		// before the next — never one hold across all projects (that
		// would needlessly serialise unrelated projects and risk
		// blocking a concurrent writer for an unrelated project). The
		// directory name is the project ID, matching the key the 5
		// executor mutation sites and the UI/API writers use.
		func() {
			unlock := e.wsLock().Lock(entry.Name())
			defer unlock()
			pruneWorktrees(ctx, projectDir, e.logger, decide)
		}()
	}
}

// WithToolGrantsAvailable declares that mcp__vornik__grant_step_tools is advertised
// to agents, so the tool-budget guidance block is injected into their system prompt.
//
// The guidance ships with the BINARY rather than with swarm presets: an existing
// deployment's swarm YAML is the operator's file and an upgrade does not rewrite it,
// so preset-only guidance would reach new installs and nobody else. Injecting it here
// means an upgrade updates every deployment's agents at once.
func WithToolGrantsAvailable(available bool) Option {
	return func(e *Executor) { e.toolGrantsWired = available }
}
