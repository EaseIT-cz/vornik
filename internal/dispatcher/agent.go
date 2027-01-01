// Package dispatcher implements the vornik orchestration dispatcher — the
// LLM-backed agent that processes user requests and drives project/task management.
//
// The dispatcher is protocol-agnostic. The Telegram bot, CLI, or any other
// interface submits a Request and receives a Result. Tool execution, system
// prompt construction, and the LLM tool-calling loop all live here.
package dispatcher

import (
	"context"
	"io"
	"sync"
	"time"
	"vornik.io/vornik/internal/aimark"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/firstvalue"
	"vornik.io/vornik/internal/hallucination"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/memory/ned"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/ratelimit"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
	"vornik.io/vornik/internal/sandboxtool"
	"vornik.io/vornik/internal/taskcancel"
)

// AuditRepository is the subset of persistence.ToolAuditRepository used by the dispatcher.
type AuditRepository interface {
	Log(ctx context.Context, entry *persistence.ToolAuditEntry) error
}

// FileSender delivers a file to the operator on a session's own
// channel/destination. It is constructed per-session and bound to that
// destination, so the dispatcher's file tools (send_artifact,
// render_document) deliver without knowing channel specifics — the Telegram
// adapter binds the chat id, the email adapter binds the reply thread, etc.
// Nil disables the file tools on a channel that has no file-delivery surface.
type FileSender interface {
	// SendArtifactFile delivers one file. fileName is the operator-visible
	// name (the artifact's recorded Name, not a storage key); content streams
	// the bytes; caption is an optional one-line description.
	SendArtifactFile(ctx context.Context, fileName string, content io.Reader, caption string) error
}

// Request is one turn of conversation submitted to the dispatcher.
type Request struct {
	// ChatID is an opaque identifier for the conversation session (e.g. Telegram chat ID).
	// Used only by tools that send files back to the user.
	ChatID int64

	// OriginatingChannel is the conversation.Channel.Name() of the
	// channel that produced this turn (e.g. "telegram", "email",
	// "slack"). Empty when the turn was synthesised internally
	// (autonomy loops, retry-from-step, post-mortem builders).
	// Tools read it from the context (originatingChannelFromContext).
	OriginatingChannel string

	// OriginatingSessionID is the channel-specific session identifier
	// (Telegram chat ID stringified, email thread root Message-ID,
	// etc.) for the conversation that produced this turn. Pairs
	// with OriginatingChannel. Empty when the turn was synthesised
	// internally.
	OriginatingSessionID string

	// OperatorID is the stable per-operator identifier for the
	// human driving this turn — typically "<channel>:<speaker_id>"
	// (e.g. "telegram:42", "webchat:abc123hash"). Empty for
	// synthesised internal turns (autonomy loops, retry-from-step,
	// post-mortem builders).
	//
	// When non-empty AND a profile repo is wired, the dispatcher
	// fetches the operator's profile + appends an
	// <operator_profile> block to the system prompt so the model
	// reads tone / verbosity / notes the operator has built up
	// across projects and channels. See appendOperatorProfileBlock.
	OperatorID string

	// PersonText is what the person typed in this turn, and nothing else: "" for
	// a forwarded message, a caption, a transcript, an e-mail or a turn without
	// a speaker. adjust_task passes these words on, never the model's (GitHub #1818).
	PersonText string

	// Unattended, when set, runs a mission's turn instead of a chat turn
	// (GitHub #1230). Nil keeps every chat surface as it is.
	Unattended *UnattendedTurn

	// Messages is the full conversation history including the current user message.
	// The dispatcher prepends the system prompt internally on each LLM call.
	Messages []chat.Message

	// Project is the active project ID for this session.
	Project string

	// Projects is a snapshot of available projects, used to populate the system prompt.
	Projects []*registry.Project

	// LeadSystemPrompt, when non-empty, replaces the default dispatcher system
	// prompt with a project-specific lead agent persona. Set by the Telegram bot
	// when the user has selected a project via /project.
	LeadSystemPrompt string

	// AllowedProjects scopes which project IDs the dispatcher's tools
	// may route to: a tool argument like project_id="assistant" is
	// rejected if "assistant" isn't in this list. "*" is every project.
	// Empty or nil is none (GitHub #1412). The API's projectIDKey context
	// value differs: there a missing list is every project.
	AllowedProjects []string

	// FileSender delivers output files back to the caller (optional).
	FileSender FileSender

	// ChannelIdentity is the originating channel's own address / handle
	// on its platform (e.g. the email channel's From: address), when the
	// channel implements conversation.SelfIdentifyingChannel. Folded into
	// the system prompt so the lead can recognise its own earlier words
	// when a platform quotes them back — an email client's quoted trailer
	// otherwise reads to the model as a third party's statement (incident
	// 2026-07-28). Empty means "unknown"; no identity claim is made.
	ChannelIdentity string

	// NoLaterDelivery: the originating channel cannot send the person a
	// message after this reply (it does not implement
	// conversation.LaterDeliveryChannel as true), so the prompt tells the
	// lead not to promise a follow-up (web-chat-design.md §4.2).
	NoLaterDelivery bool

	// ContextTier signals the session's context-budget headroom
	// (PEAK / GOOD / DEGRADING / POOR). Zero-value (TierPeak) means
	// "no degradation signal" — defaults apply. When the caller
	// computes a DEGRADING-or-worse tier (75%+ of context window
	// consumed), the dispatcher forces deferred tool loading
	// regardless of the configured catalog-size threshold, shrinking
	// the visible schema to the bare minimum + tool_search. Lets
	// chat sessions degrade gracefully before context exhaustion
	// turns into a hard truncation or a runaway tool loop.
	ContextTier chat.ContextTier

	// ContextHeadroomPct is the remaining-budget percentage that
	// produced ContextTier — [0, 100]. The dispatcher records it
	// against the vornik_chat_context_headroom_pct histogram so
	// operators can tune tier thresholds off the observed
	// distribution. Zero means "no signal" by convention — the
	// channel didn't compute headroom (e.g. tests, sub-agent
	// paths). Callers that compute the tier from a real (used,
	// limit) pair should set this via chat.HeadroomPct so the
	// histogram is meaningful.
	ContextHeadroomPct float64

	// OperatorView is true only when the channel established, by its
	// authoritative check, that this turn's audience is one admin-linked
	// principal alone (process-spawn-law design, "Amendment 2026-10-21
	// (#480)", J3 and J4). The task tools then hand the model a task's
	// stored error text raw; otherwise they hand it the scrubbed view. The
	// zero value is the scrubbed view.
	OperatorView bool

	// TaskPrincipal is the created_by_actor create_task stamps on a task
	// this turn creates (GitHub #499): the channel's own attribution of the
	// speaker, e.g. `user:<id>` for a speaker linked to an admin account in
	// a direct conversation. Empty records no principal.
	TaskPrincipal string
	// AuditUser is the account or key behind the turn ("user:<id>",
	// "api_key:<id>"), for the audit row's user_id, on a channel whose speaker
	// id names a browser and nobody (web chat, GitHub #1398). Empty: OperatorID.
	AuditUser string
}

// Result is returned by Process after the tool-calling loop completes.
type Result struct {
	// Text is the final assistant response.
	Text string

	// NewProject is the project that switch_project chose in this turn, and
	// empty when the tool did not run. A store that keeps conversations by
	// project starts the next turn there, unless a person chose since the turn
	// began. The turn itself belongs to Began (GitHub #1473).
	NewProject string

	// Began is where the turn began. The ChannelReceiver fills it in from the
	// Session before it stores the turn.
	Began TurnStart

	// Messages contains the full updated conversation history (without system prompt).
	// The caller should replace the session's conversation state with this slice.
	Messages []chat.Message

	// GuardWarnings is the list of output-guard findings recorded
	// on tool RESULTS during this Process call. Empty when the
	// guard is disabled or saw no findings. The dispatcher does
	// not block on findings — operators retain agency; it surfaces
	// them so the UI / Telegram bot can render a non-jargon banner
	// alongside the assistant reply.
	GuardWarnings []GuardWarning

	// ModelFallback is set when the chat model was unavailable and its
	// configured twin answered (the turn's first fail-over), so the channel
	// can tell the user. Nil when the primary answered. GitHub #620.
	ModelFallback *ModelFallback

	// Err is non-nil when the dispatcher encountered a fatal error.
	Err error
}

// TurnStart is the conversation in which a turn began.
type TurnStart struct {
	// Project is the project of the conversation, empty for none.
	Project string
	// Choice is the store's own count of the times that a project was chosen
	// for the session. A higher count at the end of the turn is a newer choice.
	Choice uint64
}

// ModelFallback names the unavailable chat model and the twin that answered.
type ModelFallback struct {
	From string
	To   string
}

// Agent is the dispatcher. It owns the tool-calling loop and system prompt.
type Agent struct {
	// firstValue marks the first assistant answer (WithFirstValue, #587).
	firstValue    *firstvalue.Tracker
	chatClient    chat.Provider
	toolExecutor  *ToolExecutor
	logger        zerolog.Logger
	metrics       *Metrics
	mcpManager    MCPExecutor
	maxIterations int
	// sandboxRunner runs render_document's pandoc in the pinned agent image
	// (WithSandboxRunner; process-spawn law S4/S5a).
	sandboxRunner *sandboxtool.Runner
	// aiMarker is passed to the tool executor (render_document, #117).
	aiMarker *aimark.Marker
	// deferredToolThreshold overrides DefaultDeferredToolThreshold for
	// the F12 deferred-tool-loading gate. 0 = package default (20);
	// negative = never defer (full MCP catalog always visible). Set via
	// WithDeferredToolThreshold from chat.deferred_tool_threshold.
	deferredToolThreshold int
	watchFunc             TaskWatchFunc
	// errorScrub is the line scrubber the task tools apply to a stored
	// error text on a turn that is not an operator-view turn
	// (WithErrorTextScrubber; #480). Nil withholds every line.
	errorScrub      report.LineScrubber
	credentialNote  func(ctx context.Context, chatID int64, taskID string) string // WithCredentialNote
	auditRepo       AuditRepository
	memory          MemorySearcher
	graphSearcher   GraphSearcher
	memoryCorrector MemoryCorrector
	// spend BILLS chat turns; llmUsageRepo is the same table READ for budget
	// enforcement in the tool executor (budget.Check / ForecastTask). Two fields
	// because they are two different jobs — conflating them is what made the
	// billing wiring look optional.
	spend        llmspend.Recorder
	llmUsageRepo persistence.TaskLLMUsageRepository
	reservRepo   persistence.BudgetReservationRepository
	// operatorProfiles (optional) DB-backs the per-operator
	// preferences + notes the dispatcher injects into the
	// system prompt at the start of every turn. Nil keeps the
	// pre-feature behaviour (no <operator_profile> block).
	operatorProfiles persistence.OperatorProfileRepository
	// operatorIdentityLinks (optional) collapses a channel-
	// specific speaker id (tg:N / web:hash / slack:U…) onto a
	// canonical operator id so an operator who's linked their
	// Telegram + webchat identities sees one profile in both
	// surfaces. Nil falls back to "speaker id IS canonical id"
	// (the pre-link-feature behaviour).
	// See https://docs.vornik.io
	operatorIdentityLinks persistence.OperatorIdentityLinkRepository
	// profileUseAudit (optional) writes one row per turn whose
	// dispatcher injected a non-empty <operator_profile> block,
	// recording which keys + whether notes influenced the
	// prompt. Powers `vornikctl operator audit`. Nil disables
	// the audit; the read-side citation markers still tell the
	// operator which key shaped which reply.
	profileUseAudit persistence.ProfileUseAuditRepository
	pricing         *pricing.Table
	rateLimiter     ratelimit.ProjectLimiter
	budgetNotifier  budget.Notifier
	artifactStore   InputArtifactStore
	// channelThreads backs get_channel_thread. Set via
	// SetChannelThreadReader after construction, because the channel session
	// stores are built after the dispatcher agent.
	channelThreads ChannelThreadReader
	// problemReports (optional) backs the report_problem tool, letting a
	// customer file an anonymised bug report from a chat channel instead of
	// needing shell access to the host. Nil omits the tool.
	problemReports ProblemReportBuilder
	// memoryWrite (optional) gates the chat memory-write capability per channel.
	// Nil means the capability is absent. See tool_remember.go.
	memoryWrite MemoryWriteGate
	// memoryConfirms + memoryAudit (optional) back the shared-scope memory-write
	// confirmation two-step (chat memory-write design §5.3). Nil leaves the tool
	// reporting shared writes as not-yet-built. See tool_remember.go and
	// SetMemoryWriteConfirmations.
	memoryConfirms persistence.ChatMemoryWriteConfirmationRepository
	memoryAudit    persistence.ChatMemoryWriteAuditRepository
	// chatMemory + dataSubjects back the personal-scope memory-write (slice 5):
	// chatMemory persists a chat_memory chunk, dataSubjects links it to the
	// operator's own data subject for Art 17. Both nil leaves the personal path
	// reporting "not built" and skips linkage. See tool_remember.go and
	// SetChatMemoryWriter.
	chatMemory   ChatMemoryWriter
	dataSubjects DataSubjectLinker
	// sharedNED (optional) is the shared-scope pre-commit named-entity
	// resolution gate (slice 4, §6). Nil leaves shared writes reporting
	// "not built"; personal scope never touches it. See SetChatMemoryNED.
	sharedNED *ned.Gate
	// projectWorkspacePath — base dir for per-project workspaces;
	// lets the ToolExecutor allow-list the per-project uploads/ dir
	// channel attachments land in. See ToolExecutor.projectWorkspacePath.
	projectWorkspacePath string
	// attachmentAutoExtractor is the seam between the dispatcher's
	// input-file snapshot path and the document-extraction
	// pipeline. When wired, every snapshotted input artifact runs
	// through the extractor on create_task so the worker container
	// sees the extracted text via document_* tools instead of
	// blowing context on raw bytes. nil disables — covers tests +
	// deployments without the extractor wiring; behaviour matches
	// pre-Phase-3 (raw path passed through).
	attachmentAutoExtractor AttachmentAutoExtractor
	// turnStatus (optional) receives coarse in-flight progress so the
	// originating channel can show the human that work is happening. See
	// turn_status.go. Late-bound because channels outlive construction order.
	turnStatusMu sync.RWMutex
	turnStatus   TurnStatusReporter

	// followupRegistrar receives RegisterFollowup calls when the
	// dispatcher schedules a task with await_completion=true. The
	// bot uses these to auto-resume the chat conversation when
	// the task reaches a terminal status. Optional — nil disables
	// the auto-resume path (tests, deployments without a chat).
	followupRegistrar FollowupRegistrar
	// outputGuard scans tool-call RESULTS for adversarial content
	// (prompt injection, credential leakage, encoded payloads)
	// before they enter conversation context. HIGH-severity
	// findings are redacted in place; lower severities pass
	// through with a Result.GuardWarnings entry so the UI /
	// Telegram bot can render a banner. nil disables the layer.
	// The dispatcher passes scanned + maybe-redacted content
	// onward to the LLM, not the raw tool output.
	outputGuard *outputGuardConfig
	// intentJudge wires the two-tier risk judge: a sub-ms
	// heuristic verdict fires before every tool call; an async
	// LLM refiner re-evaluates and persists the refined verdict
	// for later calibration. nil disables both tiers.
	intentJudge *intentJudgeConfig
	// hallucinationDetector scans the dispatcher's final reply text
	// against a chat-side grounding context (recent tool-call
	// outputs from THIS turn + registry / task snapshots). On
	// High signals, the agent appends a system retry prompt and
	// re-runs the tool loop ONCE; if the retry also hallucinates,
	// the offending claims are surfaced to the user via a warning
	// banner in the reply. nil disables the layer.
	hallucinationDetector *hallucination.Detector
	// pts are the agent's pipeline points (pipeline_points.go), built on
	// first use by points().
	pts        *agentPoints
	pointsOnce sync.Once
	// hallucinationMetrics observes Phase 1 detector emissions for
	// the dispatcher's chat-side scan. Nil disables — the detector
	// still fires; signals just don't bump counters.
	hallucinationMetrics *hallucination.Metrics
	// taskRepoForGrounding lets the detector hydrate KnownTaskIDs
	// from the recent-tasks snapshot. Distinct from the
	// ToolExecutor's taskRepo because we want a small, read-only
	// surface here — unrelated to task creation.
	taskRepoForGrounding persistence.TaskRepository
	// defaultModel is the daemon's VORNIK_LLM_MODEL fallback,
	// used by cost-forecasting when neither the role nor the swarm
	// pins a model. Optional — empty string disables the
	// forecast's pricing-fallback path for unmodelled steps.
	defaultModel string
	// billingProjectID, when non-empty, overrides the per-call
	// project attribution in recordLLMUsage. Without this, every
	// dispatcher call lands on whichever project the chat is
	// pinned to (the active project) — meaning chat overhead
	// pollutes per-project cost dashboards on projects that may
	// have no automation enabled. Setting this to a dedicated
	// "assistant" project routes all chat-driven LLM cost to
	// that project regardless of which project the conversation
	// was about.
	//
	// MCP / memory / budget / autonomy decisions still flow from
	// the active project — only the cost attribution moves.
	// Empty preserves the legacy behaviour for back-compat.
	billingProjectID string
	// chatAuditRepo persists one row per dispatcher turn so
	// operators can answer "why did the bot do (or not do) X
	// this turn?" without grepping journald. nil disables the
	// layer cleanly — every turn still runs; just no audit row.
	// Shipped as "Chat-layer observability" (closed 2026-05-25,
	// 1a54803b9); retention and redaction design:
	// https://docs.vornik.io
	chatAuditRepo persistence.ChatAuditRepository

	// emailSender backs the send_email tool. nil disables the
	// tool cleanly (it returns "not configured"). The service
	// container builds an adapter over the per-project email
	// channels and supplies it via WithEmailSender at construction
	// or SetEmailSender afterwards — the latter is needed because
	// the email channels are wired after the dispatcher agent is
	// built (chicken-and-egg: dispatcher feeds the channel
	// receiver, channels feed the email sender).
	emailSender EmailSender

	// apiClient backs the query_api tool (authenticated third-party APIs
	// LLD). nil disables the tool cleanly (handler returns "not
	// configured"). Wired via WithAPIClient; the container builds the
	// DialGuard-pinned gateway client from config.Gateway.
	apiClient apigateway.Client

	// reminderRepo + reminderKicker back the set_reminder tool
	// (2026.7.0 — scheduled-reminders LLD). Both nil-safe; the
	// tool handler degrades to a "not configured on this daemon"
	// message when the repo isn't wired, and skips the kick when
	// the kicker is nil.
	reminderRepo   persistence.ReminderRepository
	reminderKicker ReminderKicker

	// adminAuditRepo wires the set_reminder admin-audit emit
	// (Phase B). Mirrors the runner's reminder.fired audit so
	// operators see the full set→fire→(cancel?) chain in
	// /ui/admin/audit. nil disables.
	adminAuditRepo persistence.AdminAuditRepository

	// composer + composerEnabled back the compose_automation tool
	// (task 1.4). Late-bound via SetComposerBridge — same chicken-
	// and-egg reason as SetEmailSender: the container builds the
	// *projectwizard.Wizard (and wraps it in the ComposerBridge
	// adapter) at HTTP-server wiring time, which runs after the
	// dispatcher agent itself is constructed. nil composer disables
	// the tool cleanly regardless of composerEnabled.
	composer        ComposerBridge
	composerEnabled bool

	// scraperWriteClient + webWriteRepo + webWrites back
	// the web_submit tool (supervised web write actions LLD). All nil-safe:
	// without the scraper client and the store the tool is a nil-wiring HARD
	// gate ("not configured"). webWrites is the daemon tri-state toggle.
	scraperWriteClient ScraperWriteClient
	webWriteRepo       persistence.WebWriteRepo
	webWrites          config.WebDaemonConfig
	webPendingNotify   WebWritePendingNotifier
	// webWriteTokenStore is the operator-chat-driven approval-token delivery
	// channel: the inbox approve handler Puts the minted token, web_submit
	// (mode=submit) Takes it when the assistant submits without a token arg.
	webWriteTokenStore *WebWriteTokenStore
}

// SetEmailSender wires (or replaces) the email-sender after Agent
// construction. The service container uses this because the
// per-project email channels are built after the dispatcher agent
// itself, and we can't bind in advance. Safe to call before any
// concurrent Process call lands — wiring happens during boot, well
// ahead of inbound dispatch. Nil clears the sender; the send_email
// tool then reverts to "not configured."
func (a *Agent) SetEmailSender(es EmailSender) {
	if a == nil {
		return
	}
	a.emailSender = es
	if a.toolExecutor != nil {
		a.toolExecutor.emailSender = es
	}
}

// SetComposerBridge wires (or replaces) the automation-composer
// bridge after Agent construction, and sets whether the tool is
// currently enabled (mirrors config.ComposerConfig.Enabled — default
// false during the Phase 3 soak). Same late-binding pattern as
// SetEmailSender. Passing a nil bridge disables the compose_automation
// tool cleanly (it returns a "not configured" message) regardless of
// enabled; a non-nil bridge with enabled=false returns a graceful
// "not enabled yet" message instead of running a turn — flipping
// composer.enabled later needs no rewiring, just a fresh
// SetComposerBridge(bridge, true) call (or a config reload that redoes
// the same wiring).
func (a *Agent) SetComposerBridge(bridge ComposerBridge, enabled bool) {
	if a == nil {
		return
	}
	a.composer = bridge
	a.composerEnabled = enabled
	if a.toolExecutor != nil {
		a.toolExecutor.composer = bridge
		a.toolExecutor.composerEnabled = enabled
	}
}

// InputArtifactStore is the narrow interface the dispatcher needs to
// snapshot user-supplied input files (Telegram uploads, API
// attachments) into durable storage. Defined as an interface — not a
// concrete *artifacts.Store dependency — so unit tests can stub it
// without dragging the full filesystem-backed store into the test
// binary, and so a deployment that disables the artifacts subsystem
// gets a clean nil-check rather than a runtime panic.
//
// Retrieve was added when the read_artifact tool started routing
// through the backend-aware Store (phase-4 storage abstraction
// follow-up). The same interface now covers both write and read
// because the dispatcher's two artifact paths sit close enough
// that a separate interface added more noise than value.
type InputArtifactStore interface {
	StoreInput(ctx context.Context, projectID, name, sourcePath string) (*persistence.Artifact, error)
	Retrieve(ctx context.Context, artifactID string) ([]byte, error)
}

// AttachmentAutoExtractor is the dispatcher-side seam to the
// document-extraction pipeline. createTask invokes this per
// snapshotted input artifact so non-email channels (Telegram,
// webchat, API) get the same extraction-at-arrival behaviour the
// email channel already enjoys. Same shape as
// email.AttachmentAutoExtractor by intent — the service container
// builds one adapter and wires it to both seams. Defining the
// interface here (rather than importing email's) keeps the
// dispatcher package free of an email-package dependency.
type AttachmentAutoExtractor interface {
	AutoExtract(ctx context.Context, in AutoExtractRequest) (*AttachmentExtraction, error)
}

// AutoExtractRequest mirrors email.AutoExtractRequest. Kept here
// so dispatcher consumers don't import the email package.
type AutoExtractRequest struct {
	ProjectID   string
	ArtifactID  string
	Name        string
	MimeType    string
	StoragePath string
}

// AttachmentExtraction is the dispatcher-facing summary of a
// successful extraction. The dispatcher folds this into the task
// payload context so the worker's enrich step sees the same
// "↳ ingested into project memory" trailer the email channel
// produces.
type AttachmentExtraction struct {
	ExtractedDocumentID string
	Title               string
	Author              string
	SectionCount        int
	ChunksIngested      int
}

// MCPExecutor routes tool calls to MCP servers, scoped per project.
// Implemented by mcp.Manager. Tools(projectID) returns only the tools
// available to that project — the operator's gmail MCP is not visible
// to a different project even if both happen to declare a server named
// "gmail".
type MCPExecutor interface {
	Tools(projectID string) []chat.Tool
	Execute(ctx context.Context, projectID, qualifiedName, argsJSON string) (string, error)
}

// SetMetrics sets the Prometheus metrics for the dispatcher.
func (a *Agent) SetMetrics(m *Metrics) {
	if a != nil {
		a.metrics = m
	}
}

// SetHallucinationMetrics wires the Phase 1 Prometheus sink so the
// dispatcher's chat-side scan bumps a counter per emitted signal.
// Nil-safe.
func (a *Agent) SetHallucinationMetrics(m *hallucination.Metrics) {
	if a != nil {
		a.hallucinationMetrics = m
	}
}

// NewAgent creates a dispatcher Agent.
// The repos and registry are used by the tool executor; all may be nil (tools
// will return appropriate errors when nil).
func NewAgent(
	chatClient chat.Provider,
	taskRepo persistence.TaskRepository,
	execRepo persistence.ExecutionRepository,
	artifactRepo persistence.ArtifactRepository,
	reg *registry.Registry,
	opts ...AgentOption,
) *Agent {
	a := &Agent{
		chatClient: chatClient,
		// Default 10. Was 30 historically, but a tool-using chat
		// turn that fires 30 LLM calls is almost always a runaway
		// loop, not legitimate work — the dispatcher's tool set
		// is small and most useful turns finish in 3-5
		// iterations. Operators can raise via WithMaxIterations.
		maxIterations: 10,
		logger:        zerolog.Nop(),
	}
	for _, opt := range opts {
		opt(a)
	}
	a.toolExecutor = &ToolExecutor{
		registry:                     reg,
		sandboxRunner:                a.sandboxRunner,
		taskRepo:                     taskRepo,
		execRepo:                     execRepo,
		artifactRepo:                 artifactRepo,
		artifactStore:                a.artifactStore,
		channelThreads:               a.channelThreads,
		problemReports:               a.problemReports,
		memoryWrite:                  a.memoryWrite,
		memoryConfirms:               a.memoryConfirms,
		memoryAudit:                  a.memoryAudit,
		chatMemory:                   a.chatMemory,
		dataSubjects:                 a.dataSubjects,
		sharedNED:                    a.sharedNED,
		projectWorkspacePath:         a.projectWorkspacePath,
		attachmentAutoExtractor:      a.attachmentAutoExtractor,
		attachmentAutoExtractTimeout: 60 * time.Second,
		watchFunc:                    a.watchFunc,
		errorScrub:                   a.errorScrub,
		credentialNote:               a.credentialNote,
		mcpManager:                   a.mcpManager,
		auditRepo:                    a.auditRepo,
		memory:                       a.memory,
		graphSearcher:                a.graphSearcher,
		memoryCorrector:              a.memoryCorrector,
		llmUsageRepo:                 a.llmUsageRepo,
		reservRepo:                   a.reservRepo,
		rateLimiter:                  a.rateLimiter,
		budgetNotifier:               a.budgetNotifier,
		pricing:                      a.pricing,
		defaultModel:                 a.defaultModel,
		followupRegistrar:            a.followupRegistrar,
		// 2026.7.0 F12 — per-chat expanded-tool store. Always
		// allocated so deferred loading kicks in automatically
		// once the MCP catalog grows past the threshold; tests
		// can short-circuit via chatID=0.
		expanded:              newExpandedToolStore(),
		emailSender:           a.emailSender,
		apiClient:             a.apiClient,
		reminderRepo:          a.reminderRepo,
		reminderKicker:        a.reminderKicker,
		adminAuditRepo:        a.adminAuditRepo,
		operatorProfiles:      a.operatorProfiles,
		operatorIdentityLinks: a.operatorIdentityLinks,
		scraperWriteClient:    a.scraperWriteClient,
		webWriteRepo:          a.webWriteRepo,
		webWrites:             a.webWrites,
		webPendingNotify:      a.webPendingNotify,
		webWriteTokenStore:    a.webWriteTokenStore,
		logger:                a.logger,
	}
	a.toolExecutor.SetAIMarker(a.aiMarker)
	return a
}

// SetTaskTeardown wires the executor that cancel_task hands to the shared
// cancel primitive, so a chat cancel stops the running execution, unblocks a
// waiting parent and cascades to children (05-scheduler.md §4.11, GitHub
// #300). Writes through to the tool executor, which NewAgent built from a copy
// of the agent's fields. Nil leaves the cancel as the row write only.
func (a *Agent) SetTaskTeardown(td taskcancel.Teardown) {
	if a == nil || a.toolExecutor == nil {
		return
	}
	a.toolExecutor.taskTeardown = td
}

// SetTaskHints wires the store behind adjust_task. Nil leaves the tool
// answering that it is not available.
func (a *Agent) SetTaskHints(h TaskHints) {
	if a == nil || a.toolExecutor == nil {
		return
	}
	a.toolExecutor.taskHints = h
}

// SetChannelThreadReader wires the reader backing get_channel_thread. Late-bound
// setter for the same reason as SetChannelFollowupRegistrar: the per-channel
// session stores are constructed after the dispatcher agent, so
// construction-time wiring isn't available.
//
// Passing nil leaves the tool disabled; it then reports the capability as
// unavailable rather than failing the turn.
func (a *Agent) SetChannelThreadReader(r ChannelThreadReader) {
	if a == nil {
		return
	}
	a.channelThreads = r
	if a.toolExecutor != nil {
		a.toolExecutor.channelThreads = r
	}
}
