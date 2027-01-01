package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"vornik.io/vornik/internal/aimark"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/controlplane"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/featuredoctor"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/mcpconnect"
	"vornik.io/vornik/internal/modelcheck"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/retention"
	"vornik.io/vornik/internal/version"
)

// DoctorCheck is a single diagnostic finding.
type DoctorCheck struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"` // OK, WARNING, ERROR
	Message string   `json:"message"`
	Items   []string `json:"items,omitempty"`
	Fixed   int      `json:"fixed,omitempty"`
	// Kept counts rows a check deliberately keeps although they match its
	// pattern (orphan_fk_rows: cost-ledger rows whose task was deleted).
	Kept int `json:"kept,omitempty"`
	// Removed names the "<project>/<taskID>" worktrees an orphan_worktrees fix
	// deleted, so `vornikctl doctor --fix` can clean git's side of each on the
	// host (process-spawn law, S2: the daemon no longer runs git for it).
	Removed []string `json:"removed,omitempty"`
}

// DoctorReport is the full doctor response.
type DoctorReport struct {
	Timestamp string        `json:"timestamp"`
	Checks    []DoctorCheck `json:"checks"`
	Summary   string        `json:"summary"`
	// DaemonRevision is the commit this daemon was built from (build info; no
	// spawn). vornikctl's host image-freshness check compares the host's
	// images against it rather than against its own build.
	DaemonRevision string `json:"daemon_revision,omitempty"`
	// DaemonVersion and DaemonUID let `vornikctl doctor --fix` install the
	// agent image of this daemon's release into the store of the user the
	// daemon runs as (GitHub #1291).
	DaemonVersion string `json:"daemon_version,omitempty"`
	DaemonUID     *int   `json:"daemon_uid,omitempty"`
}

// stampDaemon fills in what identifies this daemon.
func (h *DoctorHandlers) stampDaemon(r *DoctorReport) {
	uid := os.Getuid()
	r.DaemonRevision, r.DaemonUID = h.resolveDaemonRevision(), &uid
	if h != nil && h.server != nil {
		r.DaemonVersion = strings.TrimSpace(h.server.BuildVersion())
	}
}

// hostChecksNotice replaces the doctor checks that must run a program on the
// host (podman_config, agent_images, agent_image_uid, image_freshness). They
// ran inside this handler until the process-spawn law, S2
// (https://docs.vornik.io): a REST
// request must not reach a process spawn, so they run in `vornikctl doctor`,
// on the host, and are merged into the same report there. SKIPPED, not OK: the
// daemon has not examined them.
func hostChecksNotice() DoctorCheck {
	return DoctorCheck{
		Name:    "host_checks",
		Status:  "SKIPPED",
		Message: "host checks (podman, agent images, image freshness, systemd) run on the host: vornikctl doctor",
	}
}

// resolveDaemonRevision returns the commit this daemon was built from, or ""
// for a build that carries no VCS stamp.
func (h *DoctorHandlers) resolveDaemonRevision() string {
	if h.daemonRevisionFunc != nil {
		return h.daemonRevisionFunc()
	}
	rev, dirty, ok := version.BuildRevision()
	if !ok || rev == "" {
		return ""
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

// DoctorHandlers provides the /api/v1/doctor endpoint.
type DoctorHandlers struct {
	// undeclaredConfigKeys: config.yaml keys this daemon does not read
	// (SetUndeclaredConfigKeys, GitHub #869).
	undeclaredConfigKeys []string
	configWarnings       func() []string // SetConfigWarnings, GitHub #1472
	// healingJudge reports whether the config assistant is wired as the
	// healing producer and, if so, why its judge cannot judge it ("" when it
	// can). SetHealingJudge, GitHub #891.
	healingJudge              func() (wired bool, problem string)
	healingTriggerOpen        func(context.Context) (bool, error)
	writeJudge                func() WriteJudgeState
	liveRegistry              *registry.Registry
	setupModel                func() string
	agentImageStatus          func() AgentImageStatus // #1291
	undeclaredConfigKeysWired bool
	// lastReport keeps the last report's error checks for the overview
	// (GitHub #603); set by RunReportReadOnly and RunDoctor.
	lastReport doctorLastReport
	// buildRevision reports the running binary's revision for
	// config_template_drift's baseline-currency test; nil means
	// version.BuildRevision. A seam because a test binary carries no VCS stamp.
	buildRevision func() (rev string, dirty, ok bool)

	// thresholds holds the resolved doctor bounds — the operator's
	// doctor.thresholds folded over the compiled defaults, each value carrying
	// which of the two supplied it. thresholdsKnown distinguishes "no config
	// was ever wired" from "config was wired and set nothing", because the
	// second is a statement and the first is not; doctorThresholds() resolves
	// the first to the defaults so a handler built without config still checks
	// against the shipped numbers rather than against zero.
	thresholds      config.ResolvedDoctorThresholds
	thresholdsKnown bool

	// modelRefs maps a daemon-scope config SURFACE to the model id it names —
	// "chat.model" → "glm-5.2" and so on. Snapshotted at boot beside
	// secretFields and retentionWindows, and for the same reason
	// SetServerConfig gives: the handler must not hold a live *config.Config,
	// because config.Load() calls flag.Parse() and panics on every request past
	// the first.
	//
	// Backs checkPricingCoverage, which could otherwise only see swarm role
	// models — 11 of the 28 ids this deployment references — while reporting
	// "all N models have pricing entries". Boot-time, so a hot-reloaded model
	// change is not seen until restart; the check's message says so.
	modelRefs map[string]string

	// callStats is the live per-(model, call_site) outcome tally backing
	// checkModelCallsLive. Optional: nil means the check reports "nothing to
	// assess" rather than failing. See doctor_model_calls.go for why this exists.
	callStats *chat.CallStats

	// slashCommands supplies each Slack channel's configured command and the
	// commands it refused, for checkSlackSlashCommand. Optional: nil means the
	// check reports that nothing is wired, which is a different statement from
	// "no mismatches" and is made as one.
	slashCommands SlashCommandReporter
	// projectChannels: see SetProjectChannels.
	projectChannels func() (running int, off []ChannelOff)
	// emailStrictAuthUntrusted: see SetEmailStrictAuthUntrusted.
	emailStrictAuthUntrusted func() []string

	// depsInventory supplies each project's resolved dependency manifest
	// for checkProjectDependencies. Optional: nil means the check reports
	// SKIPPED, because an unmaterialised cache and a project with no
	// dependencies are indistinguishable from inside an agent and must
	// not be indistinguishable here.
	depsInventory DependencyInventory

	// gitConfigComposition is the daemon's startup composition of its git
	// config (process-spawn law S6-D4), for checkGitConfigComposition. nil
	// means not wired: the check reports SKIPPED.
	gitConfigComposition *GitConfigComposition

	db        *sql.DB
	configDir string

	textDamageOnce sync.Once
	textDamage     *memoryTextDamageSweeps // checkMemoryTextDamage
	// workflowProposals is the applied-proposal ledger config_template_drift
	// consults to explain hunks an approved remove/reorder deleted (slice E).
	workflowProposals workflowProposalLedger
	configPath        string // path config.yaml was loaded from, for checkConfigSecretHygiene
	serverAddress     string
	apiAuthEnabled    bool
	apiKeys           []string
	// dbCreds and secretRefs back the #412 checks db_credential_strength,
	// db_listen_exposure and credential_reuse (doctor_db_credentials.go);
	// procNetReadFunc, interfaceAddrsFunc and lookupHostFunc are their seams
	// (nil ⇒ /proc, net.InterfaceAddrs, the default resolver).
	dbCreds            dbCredentialSnapshot
	secretRefs         []secretRef
	procNetReadFunc    func(path string) ([]byte, error)
	interfaceAddrsFunc func() ([]net.IP, error)
	lookupHostFunc     func(ctx context.Context, host string) ([]string, error)
	pricingPath        string
	artifactsRoot      string
	workspacesRoot     string
	workspacesShared   bool                              // runtime.project_workspace_shared
	clusterNodes       persistence.ClusterNodeRepository // nil: one daemon (#1543)
	gatewayURL         string
	// agentLLMEndpoint and unixSocketPath back checkAgentLLMTopology, the
	// fresh-install "Invalid API key" guard (F2b): agents mint per-task keys
	// that only the daemon's own /api/v1 proxy accepts, and an empty
	// agent_llm.endpoint silently falls back to the real upstream.
	agentLLMEndpoint string
	// defaultNetwork backs checkAgentDaemonReach (runtime.default_network,
	// the network a role without its own network field gets; design D6).
	defaultNetwork string
	unixSocketPath string
	// chatEndpoint and chatAPIKey back checkAgentLLMAPIKey, the
	// upstream-credential guard (F2c): a present-but-rejected chat.api_key
	// (or an empty one against a real, non-loopback chat.endpoint) makes
	// every job 401 just like the fresh-install "Invalid API key" incident
	// checkAgentLLMTopology guards against, but from the credential side
	// rather than the routing side. chat.api_key is ALSO snapshotted into
	// secretFields below for the hygiene check; this is a dedicated copy.
	chatEndpoint string
	// agentTiers and agentRoles are runtime.agent_llm.tiers and .roles, for
	// the model_tiers check (GitHub #880).
	agentTiers, agentRoles map[string]config.ModelChoice
	// agentMaxTokens (runtime.agent_llm.max_tokens, else chat.max_tokens),
	// agentModel, agentModelLimits and chatRouteMaxTokens feed
	// role_output_cap (GitHub #1074) and role_thinking_cap (#1259).
	agentMaxTokens     int
	agentModel         string
	agentModelLimits   map[string]executor.ModelLimit
	chatRouteMaxTokens func(route string) int
	// modelChecker probes a model before a save (GitHub #881). Nil: saves
	// are not checked.
	modelChecker     *modelcheck.Checker
	managedCatalogue func() []string
	chatAPIKey       string
	// chatProvider is cfg.Chat.Provider. When it delegates to sub-providers
	// ("router"), the top-level chat.api_key/chat.endpoint are NOT the
	// credential path — each sub-provider carries its own — so the
	// upstream-credential check must not read their emptiness as a fault.
	chatProvider string
	// probeFunc is the injectable live-probe seam for checkAgentLLMAPIKey.
	// nil ⇒ liveProbe (real HTTP GET to <endpoint>/models); tests set this
	// so the check never touches the network.
	probeFunc func(ctx context.Context, endpoint, key string) (int, error)
	// webWritesMode is the resolved daemon web.writes mode (off|on|insecure) at
	// boot. "insecure" surfaces a persistent degraded doctor signal (LLD I2).
	webWritesMode string
	// agentSecrets and agentSecretKeyPath back the secret_store_key check
	// (agent-administered Vornik design §8.1).
	agentSecrets       persistence.AgentSecretRepository
	agentSecretKeyPath string
	// signInsOpened counts the stored MCP sign-ins and those a key opens (#1507).
	signInsOpened func(ctx context.Context, key []byte) (total, opened int, err error)
	// approverDevices and approverPush back the approver_devices check
	// (agent-administered Vornik design §9.2).
	approverDevices persistence.ApproverDeviceRepository
	approverPush    bool
	// approverWebPush backs the Web Push part of approver_devices (GitHub
	// #163); nil when Web Push is off.
	approverWebPush persistence.ApproverPushRepository
	// agentBudgets backs agent_namespace_budget (agent-administered design
	// §18.4 F10): each agent namespace's budget sum, ceiling and waiting
	// cover request, read per doctor run. Nil leaves the check SKIPPED.
	agentBudgets func(ctx context.Context) ([]AgentNamespaceBudgetStatus, error)
	// agentRefusalCounts backs agent_refusal_burst (agent-administered design
	// §23.2): per-namespace refusal counts since a time. Nil: SKIPPED.
	agentRefusalCounts func(ctx context.Context, since time.Time) (map[string]int, error)
	// a2aKeyRetrieval backs a2a_corpus_walk (federation design, slice 2 of
	// #617): per caller key, A2A tasks and distinct chunks since a time.
	// Nil: SKIPPED.
	a2aKeyRetrieval func(ctx context.Context, since time.Time) ([]persistence.A2AKeyRetrieval, error)
	// sensitivityCapRoles backs memory_sensitivity_cap (#618 C4; firewall
	// design, "Amendment 2026-11-06 (#618)"). Nil leaves the check SKIPPED.
	sensitivityCapRoles func(ctx context.Context) ([]SensitivityCapRole, error)
	// agentReadVerdicts backs agent_read_tools_rejudged (agent-administered
	// design §6.5, GitHub #413). Nil: SKIPPED.
	agentReadVerdicts func() ([]mcp.ReadEntryVerdict, []string)
	// agentReadHolds is the held set's store and re-list state (amendment
	// #481); nil omits it from the check.
	agentReadHolds func() mcp.ReadHoldState
	// unconfirmedReload backs control_plane_restore_reload (GitHub #859).
	unconfirmedReload func() *controlplane.UnconfirmedReload
	// reminderLister backs reminders_undelivered (GitHub #861).
	reminderLister func(ctx context.Context, f persistence.ReminderListFilter) ([]*persistence.Reminder, error)
	// chatAllowlistSenders backs chat_senders_without_access (GitHub #1472).
	chatAllowlistSenders func(context.Context) (ChatAllowlistSenders, error)
	// agentRollbackFailures backs agent_change_stays_applied
	// (agent-administered design §23.9). Nil: SKIPPED.
	agentRollbackFailures func(ctx context.Context) (AgentRollbackFailures, error)
	// agentModels classifies agent_admin.models now (agent_model_catalogue,
	// agent-administered design §18.6 item 2).
	agentModels func() AgentModelCatalogueStatus
	// agentCGNAT backs agent_connections_cgnat (agent-administered design
	// part 06 §6.11, GitHub #893). Nil: SKIPPED.
	agentCGNAT func(ctx context.Context) (AgentCGNATStatus, error)
	// agentPrivateHosts backs agent_private_hosts_unused (part 06 §6.12,
	// GitHub #403). Nil: SKIPPED.
	agentPrivateHosts func(ctx context.Context) (AgentPrivateHostsStatus, error)
	// provenanceClones reports the daemon-only provenance clones
	// (memory_provenance_clone, GitHub #499). Nil = SKIPPED.
	provenanceClones func() []ProvenanceCloneStatus
	// provenanceForgeNotes reports the configured forges and the scopes the
	// automatic clones refused in the last day (GitHub #508 F6). Nil = none.
	provenanceForgeNotes func() (forges, refusals []string)

	// systemHandlerNames is the set of system-step handler names the
	// role-library doctor check accepts as valid tool entries. Wired
	// from executor.SystemHandlerRegistry.Names() at boot via
	// SetSystemHandlerNames; nil means built-in + mcp names only.
	systemHandlerNames []string

	// server is a back-reference to the API server used to build
	// featuredoctor.Deps. Set via SetServer; nil-safe (feature
	// endpoints return empty Deps).
	server *Server
	// featureDepsFunc allows tests to inject stub Deps without
	// wiring a full Server. When non-nil, overrides server.featureDeps().
	featureDepsFunc func() featuredoctor.Deps

	// enableApplierFunc allows tests to inject a fake enable applier so
	// the handler's apply=true path can be exercised without a real
	// config file or reloader. When non-nil, overrides the real path.
	// Signature matches ApplyEnable.
	enableApplierFunc func(ctx context.Context, f featuredoctor.Feature, deps featuredoctor.Deps,
		plan *featuredoctor.EnablePlan, w featuredoctor.ConfigWriter, r featuredoctor.Reloader,
	) (featuredoctor.PrereqResult, error)

	// snapshot of sensitive-field values captured at boot. Holding
	// them here avoids re-invoking config.Load() at request time,
	// which redefines the package-global `--config` flag and panics
	// on the second doctor call.
	secretFields map[string]string

	// how the container wired the tool-audit redaction seam, captured at
	// boot by SetToolAuditRedaction. Known=false means the snapshot was
	// never taken, which the check reports as SKIPPED rather than OK.
	toolAuditRedactionKnown  bool
	toolAuditRedactionReason auditredact.Reason
	toolAuditRedactionAction string

	// how the container wired the content-store redaction seams, and where to
	// read their live census (SetRedactionSeams, GitHub #395).
	redactionSeamsKnown bool
	redactionSeamReason auditredact.Reason
	redactionSeamStores []string
	redactionSeamCensus func() map[string]auditredact.SeamCount

	// dispatcherProjectID is telegram.dispatcher_project_id at boot.
	// When non-empty, checkDispatcherRole validates the chosen
	// project's swarm has a "dispatcher" role for clean dashboard
	// role+model aggregation. Empty disables the check.
	dispatcherProjectID string
	// dispatcherChatModel is the daemon's configured chat model,
	// used by the --fix path to populate the patched dispatcher
	// role's model field. Empty falls back to a documented
	// placeholder so the role is still added.
	dispatcherChatModel string

	// apiMetrics is the registered cost-attribution counter set
	// (see metrics.go). The per-project-API-key migration doctor
	// check reads the live counter values to compute the
	// "% of cost rows came from a DB-backed key" KPI.
	// Nil-safe — the check downgrades to a "metrics not wired"
	// OK when absent.
	apiMetrics *APIMetrics

	// leaderLockRepo backs the daemon_leader_locks_health
	// check. Nil-safe — the check returns OK with
	// "leader-election not wired" when absent (SQLite branch
	// or any deployment that hasn't migrated to 57).
	leaderLockRepo persistence.DaemonLeaderLockRepository

	// verificationRepo backs verification_sources (GitHub #1062). Nil →
	// SKIPPED. verificationNow is the clock, swapped by tests.
	verificationRepo persistence.VerificationEvidenceRepository
	verificationNow  func() time.Time

	// brokerActions backs stuck_broker_actions (broker write-actions design
	// §5.4). Nil → the check reports SKIPPED.
	brokerActions persistence.BrokerActionRepository
	// companionSubs and companionSubRequests back companion_subscriptions
	// (GitHub #1115 stage 3).
	// abandonedPushes backs companion_push_abandoned (GitHub #1149).
	abandonedPushes      persistence.AbandonedPushLister
	companionSubs        persistence.CompanionSubscriptionRepository
	companionSubRequests persistence.ApproverDeviceRepository
	// schedulePushes backs push_credential_not_sent (GitHub #1759).
	schedulePushes func(context.Context) ([]SchedulePush, error)
	// brokerTargets backs broker_audit_channel (trading-broker-design.md,
	// amendment 2026-10-23). Nil leaves the check SKIPPED.
	brokerTargets func() []BrokerTarget

	// mcpPending backs mcp_project_connections (MCP failed-connect recovery
	// design, D4); mcpNow is its clock seam, set only by tests (nil means
	// time.Now). Nil source → SKIPPED.
	mcpPending func() (int, []mcp.PendingServer)
	// mcpCallHealth backs mcp_call_failures (GitHub #1010).
	mcpCallHealth func() []mcp.CallHealth
	// toolCredentials backs tool_credential_names (GitHub #1383).
	toolCredentials func() (mappings, offered []string)
	// mcpWithheld lists servers withheld at config resolution.
	mcpWithheld func() []string
	// mcpNoGrant lists oauth servers withheld for want of a grant (auth
	// design §14): current state, read by mcp_project_connections and
	// connector_auth.
	mcpNoGrant func() []mcpconnect.NoGrant
	mcpNow     func() time.Time

	// wiredWorkerIDs reports the singleton workers THIS process actually
	// constructed an elector for. It is what lets daemon_leader_locks_health
	// tell "a leader is missing and one should be there" (ERROR) from "no
	// leader should be there, by configuration" (ORPHANED) — issue #60, where
	// a CE box ERRORed forever on six rows it structurally cannot reacquire.
	//
	// A FUNC, never a materialised slice: electors registered after wiring —
	// RegisterExtraElector extras, which include the EE clustering electors —
	// would be missing from a snapshot taken at construction, and their rows
	// would then read as orphaned. This codebase has shipped that init-order
	// bug before.
	//
	// nil means the wiring set is unknown, and the check then keeps its old
	// conservative ERROR severity rather than calling everything orphaned.
	wiredWorkerIDs func() []string

	// configReloader is the daemon's config reload trigger. Used by
	// the feature-enable endpoint's real Reloader implementation.
	// Nil-safe — the enable endpoint returns 503 when absent.
	configReloader *config.ConfigReloader
	// daemonMCPServerNames: the live daemon-wide MCP server names
	// (mcp_role_unreachable, GitHub #1216).
	daemonMCPServerNames func() []string
	// scraperBaseURL overrides where scraper_registered looks (tests).
	scraperBaseURL string
	// scraperEntry: the live daemon-wide scraper entry (scraper_token, #1711).
	scraperEntry func() *ScraperEntry

	// chatRouteResolver is the live chat router's Resolves — the router's own
	// routing decision, so model_route_coverage cannot disagree with dispatch.
	// Nil when the chat provider is not the router (the check then SKIPs).
	chatRouteResolver func(model string) (route string, matched bool)
	// chatRouteOf is the live router's RouteOf, for chat_model_fallback
	// (nonswarm-llm-fallback design §11.2(b), #620). Nil: the check SKIPs.
	chatRouteOf func(model string) string
	// chatModel and chatModelFallbacks are snapshotted from config.yaml.
	chatModel          string
	chatModelFallbacks map[string]string

	// modelHealthSource supplies recent per-model runtime health
	// statistics for checkModelHealth. Defaults to a DB-backed query
	// over execution_step_outcomes + task_llm_usage; tests inject a
	// fake so the check is exercisable without a database.
	modelHealthSource func(ctx context.Context) ([]modelHealthStat, error)

	// modelCircuits reports the LIVE per-(route, model) circuit-breaker
	// state (checkModelCircuits). Wired from the chat router via
	// SetChatProvider when the router implements chat.ModelHealthReporter;
	// nil (plain client / breaker disabled / tests) skips the check.
	modelCircuits func() []chat.ModelHealthSnapshot

	// agentCircuits reports the LIVE per-model AGENT-container circuit-breaker
	// state (checkAgentModelCircuits) — a distinct breaker from modelCircuits.
	// Wired from the agenthealth registry via SetAgentHealthReporter; nil
	// (agent breaker disabled / tests) skips the check.
	agentCircuits func() []chat.ModelHealthSnapshot

	// scraperProfileRoot is the root directory of scraper browser-profile
	// trees, typically ~/.config/vornik/scraper/profiles/<project>/<profile>/.
	// Populated from SCRAPER_PROFILE_ROOT at construction. Empty disables
	// checkScraperProfileFreshness (returns OK "not configured").
	scraperProfileRoot string

	// loginRequired maps profile name → required re-login cadence. Loaded
	// from login-required.yaml in scraperProfileRoot. Nil-safe — when the
	// file is absent all profile intervals fall back to a default cadence.
	loginRequired map[string]time.Duration

	// retention* back checkRetentionEnabled. Snapshotted as values rather than a
	// config pointer for the same reason secretFields are: a later hot-reload
	// must not silently change what the doctor reports.
	retentionKnown   bool
	retentionEnabled bool
	retentionWindows map[string]int
	// embeddingCacheApplies is true when memory.embedding_cache_enabled is on
	// and the driver is not SQLite: only then is embedding_cache written, so
	// only then is an unset embedding_cache_days a finding (GDPR design §4.20).
	embeddingCacheApplies bool
	sqlite                bool // the configured database is SQLite
	// toolAuditFloorDays is the resolved tool_audit_log floor
	// (retention.ResolveToolAuditFloor); 0 → the six-month default. The
	// orphan probe never deletes an audit row younger than it.
	toolAuditFloorDays int
	// The podman / image seams moved to internal/hostdoctor with their checks
	// (process-spawn law, S2). daemonRevisionFunc stays: the report states the
	// daemon's revision for vornikctl's host image-freshness check.
	// daemonRevisionFunc reports the commit this daemon was built from.
	// Nil ⇒ version.BuildRevision with the -dirty suffix applied.
	daemonRevisionFunc func() string

	// subjectRequests backs checkSubjectRequestDeadlines (GDPR Art 12(3)).
	// Wired by the container on the resolved driver; nil → SKIPPED.
	subjectRequests SubjectRequestLedger
	// breachLedger backs checkBreachDeadlines (GDPR Art 33(1), GitHub #475).
	// Wired by the container on the resolved driver; nil → SKIPPED.
	breachLedger BreachLedger
	// credentialStoreAbsent: this edition has no operator credential store
	// (Community; GitHub #971), so the doctor does not advise storing one.
	credentialStoreAbsent bool
	// aiMarker backs checkAIOutputMarking (Art 50(2), GitHub #117).
	aiMarker    *aimark.Marker
	aiMarkerSet bool
	// syntheticVoice backs checkSyntheticVoiceReplies (GitHub #543).
	syntheticVoice syntheticVoiceDoctor
}

// SetAPIMetrics wires the registered APIMetrics so the
// cost-attribution doctor check can read live counter values.
// Called from the service container alongside the other doctor
// setters. Optional — the check returns OK when nil.
// SetChatCallStats wires the live per-(model, call_site) outcome tally backing
// checkModelCallsLive. Nil-safe on both sides: an unwired sink makes the check report
// "nothing to assess" rather than failing.
//
// Late-bound because the chat provider is wrapped when the container builds its chat
// client, after the API handlers exist.
func (h *DoctorHandlers) SetChatCallStats(s *chat.CallStats) {
	if h == nil {
		return
	}
	h.callStats = s
}

// SetSlashCommandReporter wires the Slack channels' own tally of refused slash
// commands into checkSlackSlashCommand. Late-bound for the same reason
// SetChatCallStats is: the channels are constructed after the API handlers.
func (h *DoctorHandlers) SetSlashCommandReporter(r SlashCommandReporter) {
	if h == nil {
		return
	}
	h.slashCommands = r
}

func (h *DoctorHandlers) SetAPIMetrics(m *APIMetrics) {
	if h == nil {
		return
	}
	h.apiMetrics = m
}

// SetLeaderLockRepository wires the leader-lock repo so the
// daemon_leader_locks_health check can enumerate active
// rows. Optional — single-process / SQLite deployments leave
// it nil.
func (h *DoctorHandlers) SetLeaderLockRepository(repo persistence.DaemonLeaderLockRepository) {
	if h == nil {
		return
	}
	h.leaderLockRepo = repo
}

// SetWiredWorkerIDs wires the accessor reporting which singleton workers this
// process constructed an elector for, so daemon_leader_locks_health can tell a
// missing leader from a lock row nothing will ever renew (issue #60).
//
// An ACCESSOR, not a slice: the set is only complete after
// RegisterExtraElector has run, and a value captured here would omit the EE
// clustering and per-project electors. Optional — left nil the check keeps its
// pre-#60 ERROR severity rather than guessing.
func (h *DoctorHandlers) SetWiredWorkerIDs(fn func() []string) {
	if h == nil {
		return
	}
	h.wiredWorkerIDs = fn
}

// SetServer wires the API server back-reference so the feature-doctor
// endpoints can build featuredoctor.Deps from live daemon components.
// Called once at boot from the service container after both the Server
// and the DoctorHandlers are constructed.
func (h *DoctorHandlers) SetServer(s *Server) {
	if h == nil {
		return
	}
	h.server = s
}

// NewDoctorHandlers creates doctor handlers backed by the given database.
func NewDoctorHandlers(db *sql.DB) *DoctorHandlers {
	return &DoctorHandlers{db: db}
}

// SetConfigDir sets the config directory for config validation checks.
func (h *DoctorHandlers) SetConfigDir(dir string) {
	h.configDir = dir
}

// SetServerConfig captures just the bits of the daemon config the
// security-posture and secret-hygiene checks need. Called once at
// boot from the service container. Avoiding a live reference to the
// whole config keeps the handler from drifting with hot-reload and,
// more importantly, avoids calling config.Load() at request time —
// that function calls flag.Parse() and panics with "flag redefined"
// on every request past the first.
func (h *DoctorHandlers) SetServerConfig(cfg *config.Config) {
	if cfg == nil {
		return
	}
	// Resolved ONCE here, not per check: the bounds are read on every run and
	// folding defaults in per call would give two checks sharing a threshold a
	// way to disagree about it.
	h.thresholds = cfg.Doctor.Thresholds.Resolve()
	h.thresholdsKnown = true
	h.serverAddress = cfg.Server.Address
	h.apiAuthEnabled = cfg.API.AuthEnabled
	h.apiKeys = append(h.apiKeys[:0], cfg.API.APIKeys...)
	h.snapshotDBCredentials(cfg)
	h.artifactsRoot = cfg.Storage.ArtifactsPath
	h.workspacesRoot = cfg.Runtime.ProjectWorkspacePath
	h.workspacesShared = cfg.Runtime.ProjectWorkspaceShared
	h.webWritesMode, _ = cfg.Web.WritesMode()            // invalid values fail Validate() at startup
	h.agentLLMEndpoint = cfg.AgentContainerLLMEndpoint() // what the executor injects (#786)
	h.defaultNetwork = cfg.Runtime.DefaultNetwork
	h.unixSocketPath = cfg.DaemonSocketPath()
	h.chatEndpoint = cfg.Chat.Endpoint
	h.agentTiers, h.agentRoles = cfg.Runtime.AgentLLM.Tiers, cfg.Runtime.AgentLLM.Roles
	agentLLM := cfg.ResolvedAgentLLM()
	h.agentMaxTokens, h.agentModel = agentLLM.MaxTokens, agentLLM.Model
	h.agentModelLimits = agentModelLimits(cfg.Runtime.AgentLLM.ModelLimits)
	h.chatRouteMaxTokens = cfg.Chat.RouteMaxTokens
	h.chatAPIKey = cfg.Chat.APIKey
	h.chatProvider = cfg.Chat.Provider
	h.chatModel = cfg.Chat.Model
	h.chatModelFallbacks = cfg.Chat.Router.ModelFallbacks

	// Retention posture for checkRetentionEnabled. Only NON-ZERO windows are
	// recorded: an unset window prunes nothing, so counting it as configured
	// would let a half-configured sweeper report as healthy.
	h.retentionKnown = true
	h.ConfigureSyntheticVoice(cfg)
	h.retentionEnabled = cfg.Retention.Enabled
	// The cache is written only when it is switched on, and only off SQLite
	// (an empty driver means postgres, the config default).
	h.sqlite = cfg.Database.Driver == "sqlite"
	h.embeddingCacheApplies = !h.sqlite && cfg.Memory.EmbeddingCacheEnabled
	h.toolAuditFloorDays, _ = retention.ResolveToolAuditFloor(cfg.Retention.ToolAuditFloorDays,
		cfg.Retention.ToolAuditFloorOverride, cfg.Retention.ToolAuditFloorOverrideBasis)
	h.retentionWindows = map[string]int{}
	for key, days := range map[string]int{
		"task_llm_usage_days":      cfg.Retention.TaskLLMUsageDays,
		"tool_audit_days":          cfg.Retention.ToolAuditDays,
		"chat_audit_days":          cfg.Retention.ChatAuditDays,
		"tasks_days":               cfg.Retention.TasksDays,
		"executions_days":          cfg.Retention.ExecutionsDays,
		"artifacts_days":           cfg.Retention.ArtifactsDays,
		"task_messages_days":       cfg.Retention.TaskMessagesDays,
		"memory_chunks_days":       cfg.Retention.MemoryChunksDays,
		"memory_ingest_audit_days": cfg.Retention.MemoryIngestAuditDays,
		"embedding_cache_days":     cfg.Retention.EmbeddingCacheDays,
	} {
		if days > 0 {
			h.retentionWindows[key] = days
		}
	}

	// Snapshot every daemon-scope model id for checkPricingCoverage. Surface
	// names are the yaml paths an operator would edit, so a finding tells them
	// where to go. An empty value is an unconfigured surface and is skipped at
	// check time rather than filtered here — the distinction between "unset"
	// and "set to something unpriced" is the check's to make.
	h.modelRefs = modelSettings(cfg)

	// Snapshot secret-bearing fields for checkConfigSecretHygiene.
	// Keep the VALUES (not the whole struct) so a future hot-reload
	// that mutates the pointer doesn't silently change what we lint.
	h.secretFields = map[string]string{
		"database.password":                   cfg.Database.Password,
		"chat.api_key":                        cfg.Chat.APIKey,
		"chat.router.http.api_key":            cfg.Chat.Router.HTTP.APIKey,
		"chat.router.anthropic.api_key":       cfg.Chat.Router.Anthropic.APIKey,
		"runtime.agent_llm.api_key":           cfg.Runtime.AgentLLM.APIKey,
		"telegram.bot_token":                  cfg.Telegram.BotToken,
		"memory.embedding_api_key":            cfg.Memory.EmbeddingAPIKey,
		"auth.providers.github.client_secret": githubClientSecret(cfg),
	}
	for name, ep := range cfg.Chat.Router.Endpoints { // GitHub #819
		h.secretFields[config.EndpointPath(name)+".api_key"] = ep.APIKey
	}

	h.dispatcherProjectID = cfg.Telegram.DispatcherProjectID
	// Prefer the agent_llm model (used by container agents) only as a
	// fallback because the bot's chat client typically uses chat.model.
	h.dispatcherChatModel = cfg.Chat.Model
	if h.dispatcherChatModel == "" {
		h.dispatcherChatModel = cfg.Runtime.AgentLLM.Model
	}
}

// githubClientSecret returns the resolved GitHub OAuth client_secret from
// the config, or "" when no GitHub provider is configured. Used to populate
// the secret-hygiene snapshot (auth.providers.github.client_secret).
// The operator should use client_secret_file rather than inlining the secret;
// the hygiene check steers them toward that path.
func githubClientSecret(cfg *config.Config) string {
	if cfg.Auth.Providers.GitHub == nil {
		return ""
	}
	return cfg.Auth.Providers.GitHub.ClientSecret
}

// SetChatRouteResolver hands model_route_coverage the live router's Resolves.
// It must be re-called after any router rebuild (the router is built once at
// startup today); nil reverts the check to SKIPPED. Model-route-coverage
// design, 2026-09-24.
func (h *DoctorHandlers) SetChatRouteResolver(resolve func(model string) (route string, matched bool)) {
	h.chatRouteResolver = resolve
}

// SetChatRouteOf hands chat_model_fallback the live router's RouteOf, under
// the same contract as SetChatRouteResolver (#620).
func (h *DoctorHandlers) SetChatRouteOf(routeOf func(model string) string) {
	h.chatRouteOf = routeOf
}

// SetConfigPath records the filesystem path config.yaml was loaded
// from. Used by checkConfigSecretHygiene to stat the file's
// permissions — without a real path the perm check silently skips.
func (h *DoctorHandlers) SetConfigPath(path string) {
	h.configPath = path
}

// SetConfigReloader wires the daemon's ConfigReloader so the feature-enable
// endpoint can trigger a reload after writing gate changes. Called from the
// service container alongside SetConfigHandlers. Optional — the enable endpoint
// returns 503 when the reloader is absent.
func (h *DoctorHandlers) SetConfigReloader(r *config.ConfigReloader) {
	if h == nil {
		return
	}
	h.configReloader = r
}

// WireDoctorServer wires the API server back-reference into the singleton
// DoctorHandlers so feature-doctor endpoints can build featuredoctor.Deps
// from live daemon components. Called from the service container after both
// NewServer and SetDoctorHandlers have run.
func WireDoctorServer(s *Server) {
	if doctorHandlers == nil {
		return
	}
	doctorHandlers.SetServer(s)
}

// WireDoctorReloader wires the daemon's ConfigReloader into the singleton
// DoctorHandlers. Called from the service container alongside SetConfigHandlers.
func WireDoctorReloader(r *config.ConfigReloader) {
	if doctorHandlers == nil {
		return
	}
	doctorHandlers.SetConfigReloader(r)
}

// SetPricingPath records where configs/pricing.yaml lives so the
// pricing-coverage check can load it fresh without needing the
// daemon's live table (avoids a shared-state dependency that would
// make the check surprising under hot-reload).
func (h *DoctorHandlers) SetPricingPath(path string) {
	h.pricingPath = path
}

// RunReportReadOnly runs the diagnostic checks in fix=false mode and
// returns the assembled report. It is the read-only collection path the
// support-report bundle builder embeds (support-report-design.md §4.1);
// it is shorter than fullReport because a bundle can be attached to a public
// issue, and it names what it leaves out (supportReportOmits). Read-only by
// construction — fix=false means no check mutates state.
func (h *DoctorHandlers) RunReportReadOnly(ctx context.Context) DoctorReport {
	const fix = false
	report := DoctorReport{Timestamp: time.Now().UTC().Format(time.RFC3339)}
	h.stampDaemon(&report)
	report.Checks = append(report.Checks, h.checkStaleLeases(ctx, fix))
	report.Checks = append(report.Checks, h.checkOrphanedWatchers(ctx, fix))
	report.Checks = append(report.Checks, h.checkStuckExecutions(ctx, fix))
	report.Checks = append(report.Checks, h.checkTaskStateAudit(ctx, fix))
	report.Checks = append(report.Checks, h.checkConfigValidation())
	report.Checks = append(report.Checks, h.checkWorkflowSwarmCompat())
	report.Checks = append(report.Checks, h.checkConfigClassCompat())
	report.Checks = append(report.Checks, h.checkSchemaGateDrift())
	report.Checks = append(report.Checks, h.checkProjectToolList())
	report.Checks = append(report.Checks, h.checkForgeFeatures())
	report.Checks = append(report.Checks, h.checkConfigTemplateDrift())
	report.Checks = append(report.Checks, h.checkDatabaseSchema(ctx))
	report.Checks = append(report.Checks, h.checkPostgresCollation(ctx))
	report.Checks = append(report.Checks, hostChecksNotice())
	report.Checks = append(report.Checks, h.checkGitConfigComposition())
	report.Checks = append(report.Checks, h.checkAgentLLMTopology())
	report.Checks = append(report.Checks, h.checkAgentDaemonReach())
	report.Checks = append(report.Checks, h.checkAPISecurityPosture())
	report.Checks = append(report.Checks, h.checkBudgetUtilisation(ctx, time.Now()))
	report.Checks = append(report.Checks, h.checkLeaderLocksHealth())
	report.Checks = append(report.Checks, h.checkVerificationSources(ctx))
	report.Checks = append(report.Checks, h.checkModelHealth(ctx))
	report.Checks = append(report.Checks, h.checkModelCallsLive())
	report.Checks = append(report.Checks, h.checkHealingJudgeFamily(ctx))
	report.Checks = append(report.Checks, h.checkWriteJudge())
	report.Checks = append(report.Checks, h.checkIndependentCheckers())
	report.Checks = append(report.Checks, h.checkModelCircuits())
	report.Checks = append(report.Checks, h.checkAgentModelCircuits())
	report.Checks = append(report.Checks, h.checkConnectorAuth(ctx))
	report.Checks = append(report.Checks, h.checkMCPOAuthTokensSealed(ctx))
	report.Checks = append(report.Checks, h.checkFallbackRungs(ctx))
	report.Checks = append(report.Checks, h.checkConfigCRLF(fix))
	report.Checks = append(report.Checks, h.checkLegacyImageNames())
	report.Checks = append(report.Checks, h.checkProjectConfigSkew(fix))
	report.Checks = append(report.Checks, h.checkSlackSlashCommand())
	report.Checks = append(report.Checks, h.checkProjectChannels())
	report.Checks = append(report.Checks, h.checkEmailStrictAuth())
	report.Checks = append(report.Checks, h.checkProjectDependencies())
	report.Checks = append(report.Checks, h.checkRetentionEnabled())
	report.Checks = append(report.Checks, h.checkSyntheticVoiceReplies())
	report.Checks = append(report.Checks, h.checkBreachDeadlines(ctx))
	report.Checks = append(report.Checks, h.checkSubjectRequestDeadlines(ctx))
	report.Checks = append(report.Checks, h.checkAIOutputMarking())
	report.Checks = append(report.Checks, h.checkModelRouteCoverage())
	report.Checks = append(report.Checks, h.checkChatModelFallback())
	report.Checks = append(report.Checks, h.checkScraperProfileFreshness(ctx, fix))
	report.Checks = append(report.Checks, h.checkGatewayHealthy(ctx, fix))
	report.Checks = append(report.Checks, h.checkWebWritesInsecure(ctx, fix))
	report.Checks = append(report.Checks, h.checkSecretStoreKey(ctx, fix))
	report.Checks = append(report.Checks, h.checkCredentialsInEnvFiles(ctx))
	report.Checks = append(report.Checks, h.checkApproverDevices(ctx, fix))
	report.Checks = append(report.Checks, h.checkAgentNamespaceBudget(ctx))
	report.Checks = append(report.Checks, h.checkAgentRefusalBurst(ctx))
	report.Checks = append(report.Checks, h.checkA2ACorpusWalk(ctx))
	report.Checks = append(report.Checks, h.checkRemindersUndelivered(ctx))
	report.Checks = append(report.Checks, h.checkChatSendersWithoutAccess(ctx))
	report.Checks = append(report.Checks, h.checkRestoreReload(ctx))
	report.Checks = append(report.Checks, h.checkMemorySensitivityCap(ctx))
	report.Checks = append(report.Checks, h.checkAgentChangeStaysApplied(ctx))
	report.Checks = append(report.Checks, h.checkAgentModelCatalogue())
	report.Checks = append(report.Checks, h.checkAgentCGNATConnections(ctx))
	report.Checks = append(report.Checks, h.checkAgentPrivateHostsUnused(ctx))
	report.Checks = append(report.Checks, h.checkProvenanceClone())
	report.Checks = append(report.Checks, h.checkStuckBrokerActions(ctx))
	report.Checks = append(report.Checks, h.checkCompanionSubscriptions(ctx))
	report.Checks = append(report.Checks, h.checkCompanionPushAbandoned(ctx))
	report.Checks = append(report.Checks, h.checkBrokerAuditChannel(ctx))
	report.Checks = append(report.Checks, h.checkMCPProjectConnections())
	report.Checks = append(report.Checks, h.checkMCPCallFailures(time.Now()))
	report.Checks = append(report.Checks, h.checkToolCredentialNames())
	report.Checks = append(report.Checks, h.checkModelTemplateRefusals())
	report.Checks = append(report.Checks, h.checkAgentReadRejudge())
	report.Checks = append(report.Checks, h.checkUnclassifiedShare(ctx))
	report.Checks = append(report.Checks, h.checkMemoryTextDamage(ctx))
	report.Checks = append(report.Checks, h.checkUndeclaredConfigKeys())
	report.Checks = append(report.Checks, h.checkStartHeld())
	report.Checks = append(report.Checks, h.checkAgentImageRelease())
	report.Checks = append(report.Checks, h.checkProjectFoldersShared(ctx))
	report.Checks = append(report.Checks, supportReportScope())
	appendTemplateDriftPointer(report.Checks)
	issues := 0
	for _, c := range report.Checks {
		if c.Status != "OK" && c.Status != "SKIPPED" {
			issues++
		}
	}
	if issues == 0 {
		report.Summary = "All checks passed"
	} else {
		report.Summary = fmt.Sprintf("%d issues found", issues)
	}
	h.lastReport.remember(report, time.Now())
	return report
}

// RunDoctor handles POST /api/v1/doctor?fix=true|false
//
// Admin-class only, with or without fix (GitHub #292; design
// 2026-08-26-doctor-skipped-vs-ok-design.md §E8): the repairs act on every
// project, and even the read-only report discloses other projects' task ids.
func (h *DoctorHandlers) RunDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}
	if !h.requireAdminClass(w, r) {
		return
	}

	fix := r.URL.Query().Get("fix") == "true"
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	respondJSON(w, http.StatusOK, h.fullReport(ctx, fix))
}

// fullReport runs every doctor check. The HTTP doctor and the periodic gauge
// share it, so the gauge sees each check an operator sees (GitHub #1273).
//
//nolint:funlen // A flat list with one line per check; splitting it would hide what is in the report.
func (h *DoctorHandlers) fullReport(ctx context.Context, fix bool) DoctorReport {
	report := DoctorReport{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}
	h.stampDaemon(&report)

	report.Checks = append(report.Checks, h.checkStaleLeases(ctx, fix))
	report.Checks = append(report.Checks, h.checkOrphanedWatchers(ctx, fix))
	report.Checks = append(report.Checks, h.checkStuckExecutions(ctx, fix))
	report.Checks = append(report.Checks, h.checkTaskStateAudit(ctx, fix))
	report.Checks = append(report.Checks, h.checkConfigValidation())
	report.Checks = append(report.Checks, h.checkWorkflowSwarmCompat())
	report.Checks = append(report.Checks, h.checkConfigClassCompat())
	report.Checks = append(report.Checks, h.checkSchemaGateDrift())
	report.Checks = append(report.Checks, h.checkProjectToolList())
	report.Checks = append(report.Checks, h.checkForgeFeatures())
	report.Checks = append(report.Checks, h.checkWorkflowOnFailMasking())
	report.Checks = append(report.Checks, h.checkConfigTemplateDrift())
	report.Checks = append(report.Checks, h.checkWorkflowMDShape())
	report.Checks = append(report.Checks, h.checkRolePromptSanity())
	report.Checks = append(report.Checks, h.checkRoleLibrary())
	report.Checks = append(report.Checks, h.checkEvalSuiteLint())
	report.Checks = append(report.Checks, h.checkDatabaseSchema(ctx))
	report.Checks = append(report.Checks, h.checkPostgresCollation(ctx))
	report.Checks = append(report.Checks, h.checkOrphanFKRows(ctx, fix))
	report.Checks = append(report.Checks, hostChecksNotice())
	report.Checks = append(report.Checks, h.checkGitConfigComposition())
	report.Checks = append(report.Checks, h.checkEnvFileFreshness())
	report.Checks = append(report.Checks, h.checkBuildProvenance())
	report.Checks = append(report.Checks, h.checkAgentLLMTopology())
	report.Checks = append(report.Checks, h.checkAgentDaemonReach())
	report.Checks = append(report.Checks, h.checkAgentLLMAPIKey(ctx))
	report.Checks = append(report.Checks, h.checkAPISecurityPosture())
	report.Checks = append(report.Checks, h.checkAPIKeyStrength())
	report.Checks = append(report.Checks, h.checkDBCredentialStrength())
	report.Checks = append(report.Checks, h.checkDBListenExposure(ctx))
	report.Checks = append(report.Checks, h.checkDBPoolHeadroom(ctx))
	report.Checks = append(report.Checks, h.checkCredentialReuse())
	report.Checks = append(report.Checks, h.checkPricingCoverage())
	report.Checks = append(report.Checks, h.checkPricingDrift(ctx))
	report.Checks = append(report.Checks, h.checkAutonomyBudgetGuard())
	report.Checks = append(report.Checks, h.checkMCPRoleUnreachable(fix))
	report.Checks = append(report.Checks, h.checkScraperUnregistered())
	report.Checks = append(report.Checks, h.checkScraperToken())
	report.Checks = append(report.Checks, h.checkPushCredentialNotSent(ctx))
	report.Checks = append(report.Checks, h.checkBudgetUtilisation(ctx, time.Now()))
	report.Checks = append(report.Checks, h.checkOrphanWorktrees(ctx, fix))
	report.Checks = append(report.Checks, h.checkPreservedWork())
	report.Checks = append(report.Checks, h.checkSecretsPermissions(fix))
	report.Checks = append(report.Checks, h.checkConfigSecretHygiene())
	report.Checks = append(report.Checks, h.checkToolAuditRedaction())
	report.Checks = append(report.Checks, h.checkRedactionSeams())
	report.Checks = append(report.Checks, h.checkDispatcherRole(fix))
	report.Checks = append(report.Checks, h.runModelTiersCheck())
	report.Checks = append(report.Checks, h.checkRoleOutputCap())
	report.Checks = append(report.Checks, h.checkRoleThinkingCap())
	report.Checks = append(report.Checks, h.checkWorkspaceCanonical())
	report.Checks = append(report.Checks, h.checkCostAttribution())
	report.Checks = append(report.Checks, h.checkLeaderLocksHealth())
	report.Checks = append(report.Checks, h.checkVerificationSources(ctx))
	report.Checks = append(report.Checks, h.checkModelHealth(ctx))
	report.Checks = append(report.Checks, h.checkModelCallsLive())
	report.Checks = append(report.Checks, h.checkHealingJudgeFamily(ctx))
	report.Checks = append(report.Checks, h.checkWriteJudge())
	report.Checks = append(report.Checks, h.checkIndependentCheckers())
	report.Checks = append(report.Checks, h.checkModelCircuits())
	report.Checks = append(report.Checks, h.checkAgentModelCircuits())
	report.Checks = append(report.Checks, h.checkConnectorAuth(ctx))
	report.Checks = append(report.Checks, h.checkMCPOAuthTokensSealed(ctx))
	report.Checks = append(report.Checks, h.checkFallbackRungs(ctx))
	report.Checks = append(report.Checks, h.checkConfigCRLF(fix))
	report.Checks = append(report.Checks, h.checkLegacyImageNames())
	report.Checks = append(report.Checks, h.checkProjectConfigSkew(fix))
	report.Checks = append(report.Checks, h.checkSlackSlashCommand())
	report.Checks = append(report.Checks, h.checkProjectChannels())
	report.Checks = append(report.Checks, h.checkEmailStrictAuth())
	report.Checks = append(report.Checks, h.checkProjectDependencies())
	report.Checks = append(report.Checks, h.checkRetentionEnabled())
	report.Checks = append(report.Checks, h.checkSyntheticVoiceReplies())
	report.Checks = append(report.Checks, h.checkBreachDeadlines(ctx))
	report.Checks = append(report.Checks, h.checkSubjectRequestDeadlines(ctx))
	report.Checks = append(report.Checks, h.checkAIOutputMarking())
	report.Checks = append(report.Checks, h.checkModelRouteCoverage())
	report.Checks = append(report.Checks, h.checkChatModelFallback())
	report.Checks = append(report.Checks, h.checkScraperProfileFreshness(ctx, fix))
	report.Checks = append(report.Checks, h.checkGatewayHealthy(ctx, fix))
	report.Checks = append(report.Checks, h.checkWebWritesInsecure(ctx, fix))
	report.Checks = append(report.Checks, h.checkSecretStoreKey(ctx, fix))
	report.Checks = append(report.Checks, h.checkCredentialsInEnvFiles(ctx))
	report.Checks = append(report.Checks, h.checkApproverDevices(ctx, fix))
	report.Checks = append(report.Checks, h.checkAgentNamespaceBudget(ctx))
	report.Checks = append(report.Checks, h.checkAgentRefusalBurst(ctx))
	report.Checks = append(report.Checks, h.checkA2ACorpusWalk(ctx))
	report.Checks = append(report.Checks, h.checkRemindersUndelivered(ctx))
	report.Checks = append(report.Checks, h.checkChatSendersWithoutAccess(ctx))
	report.Checks = append(report.Checks, h.checkRestoreReload(ctx))
	report.Checks = append(report.Checks, h.checkMemorySensitivityCap(ctx))
	report.Checks = append(report.Checks, h.checkAgentChangeStaysApplied(ctx))
	report.Checks = append(report.Checks, h.checkAgentModelCatalogue())
	report.Checks = append(report.Checks, h.checkAgentCGNATConnections(ctx))
	report.Checks = append(report.Checks, h.checkAgentPrivateHostsUnused(ctx))
	report.Checks = append(report.Checks, h.checkProvenanceClone())
	report.Checks = append(report.Checks, h.checkStuckBrokerActions(ctx))
	report.Checks = append(report.Checks, h.checkCompanionSubscriptions(ctx))
	report.Checks = append(report.Checks, h.checkCompanionPushAbandoned(ctx))
	report.Checks = append(report.Checks, h.checkBrokerAuditChannel(ctx))
	report.Checks = append(report.Checks, h.checkMCPProjectConnections())
	report.Checks = append(report.Checks, h.checkMCPCallFailures(time.Now()))
	report.Checks = append(report.Checks, h.checkToolCredentialNames())
	report.Checks = append(report.Checks, h.checkModelTemplateRefusals())
	report.Checks = append(report.Checks, h.checkAgentReadRejudge())
	report.Checks = append(report.Checks, h.checkUnclassifiedShare(ctx))
	report.Checks = append(report.Checks, h.checkMemoryTextDamage(ctx))
	report.Checks = append(report.Checks, h.checkUndeclaredConfigKeys())
	report.Checks = append(report.Checks, h.checkStartHeld())
	report.Checks = append(report.Checks, h.checkAgentImageRelease())
	report.Checks = append(report.Checks, h.checkProjectFoldersShared(ctx))
	appendTemplateDriftPointer(report.Checks)

	issues := 0
	fixed := 0
	for _, c := range report.Checks {
		if c.Status != "OK" && c.Status != "SKIPPED" {
			issues++
		}
		fixed += c.Fixed
	}

	if issues == 0 {
		report.Summary = "All checks passed"
	} else if fix && fixed > 0 {
		report.Summary = fmt.Sprintf("%d issues found, %d fixed", issues, fixed)
	} else {
		report.Summary = fmt.Sprintf("%d issues found (run with ?fix=true to repair)", issues)
	}

	h.lastReport.remember(report, time.Now())
	return report
}

// checkStaleLeases finds tasks stuck in LEASED status with expired leases.
func (h *DoctorHandlers) checkStaleLeases(ctx context.Context, fix bool) DoctorCheck {
	// The clock comes from Go, not from the database: NOW() is Postgres-only
	// and made this check report a driver error on every run of every SQLite
	// deployment (doctor design, Extension 2026-09-04 E2). A bound parameter
	// is portable, and it is also the form the rest of this file already uses.
	rows, err := h.db.QueryContext(ctx, `
		SELECT id, project_id, lease_expires_at
		FROM tasks
		WHERE status IN ('LEASED', 'RUNNING')
		  AND lease_expires_at IS NOT NULL
		  AND lease_expires_at < $1
		ORDER BY lease_expires_at ASC
		LIMIT 100
	`, time.Now().UTC())
	if err != nil {
		return DoctorCheck{Name: "stale_leases", Status: "ERROR", Message: fmt.Sprintf("query failed: %v", err)}
	}
	defer func() { _ = rows.Close() }()

	type staleTask struct {
		id        string
		projectID string
		expiresAt time.Time
	}
	var stale []staleTask
	for rows.Next() {
		var t staleTask
		if err := rows.Scan(&t.id, &t.projectID, &t.expiresAt); err != nil {
			continue
		}
		stale = append(stale, t)
	}
	if err := rows.Err(); err != nil {
		return DoctorCheck{Name: "stale_leases", Status: "ERROR", Message: fmt.Sprintf("row iteration failed: %v", err)}
	}

	if len(stale) == 0 {
		return DoctorCheck{Name: "stale_leases", Status: "OK", Message: "no stale leases"}
	}

	items := make([]string, len(stale))
	for i, t := range stale {
		age := time.Since(t.expiresAt).Truncate(time.Second)
		items[i] = fmt.Sprintf("%s (project=%s, expired %s ago)", t.id, t.projectID, age)
	}

	check := DoctorCheck{
		Name:    "stale_leases",
		Status:  "WARNING",
		Message: fmt.Sprintf("%d tasks stuck in LEASED/RUNNING with expired leases", len(stale)),
		Items:   items,
	}

	if fix {
		for _, t := range stale {
			_, err := h.db.ExecContext(ctx, `
				UPDATE tasks
				SET status = 'QUEUED',
				    lease_id = NULL, leased_at = NULL, leased_by = NULL, lease_expires_at = NULL,
				    updated_at = $2
				WHERE id = $1 AND status IN ('LEASED', 'RUNNING')
			`, t.id, time.Now().UTC())
			if err == nil {
				check.Fixed++
			}
		}
		if check.Fixed == len(stale) {
			check.Status = "OK"
			check.Message = fmt.Sprintf("released %d stale leases back to QUEUED", check.Fixed)
		}
	}

	return check
}

// checkOrphanedWatchers finds watchers for tasks already in terminal status.
func (h *DoctorHandlers) checkOrphanedWatchers(ctx context.Context, fix bool) DoctorCheck {
	rows, err := h.db.QueryContext(ctx, `
		SELECT tw.task_id, tw.chat_id, t.status
		FROM task_watchers tw
		JOIN tasks t ON tw.task_id = t.id
		WHERE t.status IN ('COMPLETED', 'FAILED', 'CANCELLED')
	`)
	if err != nil {
		return DoctorCheck{Name: "orphaned_watchers", Status: "ERROR", Message: fmt.Sprintf("query failed: %v", err)}
	}
	defer func() { _ = rows.Close() }()

	type orphan struct {
		taskID string
		chatID int64
		status string
	}
	var orphans []orphan
	for rows.Next() {
		var o orphan
		if err := rows.Scan(&o.taskID, &o.chatID, &o.status); err != nil {
			continue
		}
		orphans = append(orphans, o)
	}
	if err := rows.Err(); err != nil {
		return DoctorCheck{Name: "orphaned_watchers", Status: "ERROR", Message: fmt.Sprintf("row iteration failed: %v", err)}
	}

	if len(orphans) == 0 {
		return DoctorCheck{Name: "orphaned_watchers", Status: "OK", Message: "no orphaned watchers"}
	}

	items := make([]string, len(orphans))
	for i, o := range orphans {
		items[i] = fmt.Sprintf("task=%s chat=%d (task is %s)", o.taskID, o.chatID, o.status)
	}

	check := DoctorCheck{
		Name:    "orphaned_watchers",
		Status:  "WARNING",
		Message: fmt.Sprintf("%d watchers for tasks already in terminal status", len(orphans)),
		Items:   items,
	}

	if fix {
		taskIDs := make(map[string]bool)
		for _, o := range orphans {
			taskIDs[o.taskID] = true
		}
		var failed []string
		for taskID := range taskIDs {
			if _, err := h.db.ExecContext(ctx, `DELETE FROM task_watchers WHERE task_id = $1`, taskID); err != nil {
				failed = append(failed, fmt.Sprintf("task=%s not removed: %v", taskID, err))
				continue
			}
			check.Fixed++
		}
		if len(failed) == 0 {
			check.Status = "OK"
			check.Message = fmt.Sprintf("removed watchers for %d terminal tasks", check.Fixed)
		} else { // GitHub #1532: this was OK as soon as one went
			sort.Strings(failed)
			check.Status, check.Items = "ERROR", failed
			check.Message = fmt.Sprintf("removed watchers for %d terminal tasks, %d failed", check.Fixed, len(failed))
		}
	}

	return check
}

// checkStuckExecutions finds executions in RUNNING/PENDING that have no
// recent activity (older than 1 hour without a state snapshot update).
func (h *DoctorHandlers) checkStuckExecutions(ctx context.Context, fix bool) DoctorCheck {
	// The one-hour horizon is computed in Go: `NOW() - INTERVAL '1 hour'` is
	// Postgres-only (design E2).
	rows, err := h.db.QueryContext(ctx, `
		SELECT e.id, e.task_id, e.project_id, e.status, e.created_at
		FROM executions e
		WHERE e.status IN ('RUNNING', 'PENDING')
		  AND e.created_at < $1
		ORDER BY e.created_at ASC
		LIMIT 100
	`, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		return DoctorCheck{Name: "stuck_executions", Status: "ERROR", Message: fmt.Sprintf("query failed: %v", err)}
	}
	defer func() { _ = rows.Close() }()

	type stuck struct {
		id        string
		taskID    string
		projectID string
		status    string
		createdAt time.Time
	}
	var stuckExecs []stuck
	for rows.Next() {
		var s stuck
		if err := rows.Scan(&s.id, &s.taskID, &s.projectID, &s.status, &s.createdAt); err != nil {
			continue
		}
		stuckExecs = append(stuckExecs, s)
	}
	if err := rows.Err(); err != nil {
		return DoctorCheck{Name: "stuck_executions", Status: "ERROR", Message: fmt.Sprintf("row iteration failed: %v", err)}
	}

	// Surface the watchdog gauge (audit R13). The scan queries the two
	// possible stuck statuses, so reset both each run — a status that
	// cleared since the last scan must drop back to 0 rather than stay
	// pinned at its prior count.
	byStatus := map[string]int{"RUNNING": 0, "PENDING": 0}
	for _, s := range stuckExecs {
		byStatus[s.status]++
	}
	h.apiMetrics.SetExecutionsStuck(byStatus)

	if len(stuckExecs) == 0 {
		return DoctorCheck{Name: "stuck_executions", Status: "OK", Message: "no stuck executions"}
	}

	items := make([]string, len(stuckExecs))
	for i, s := range stuckExecs {
		age := time.Since(s.createdAt).Truncate(time.Minute)
		items[i] = fmt.Sprintf("%s (task=%s, project=%s, status=%s, age=%s)", s.id, s.taskID, s.projectID, s.status, age)
	}

	check := DoctorCheck{
		Name:    "stuck_executions",
		Status:  "WARNING",
		Message: fmt.Sprintf("%d executions stuck in %s for >1 hour", len(stuckExecs), stuckExecs[0].status),
		Items:   items,
	}

	if fix {
		for _, s := range stuckExecs {
			_, err := h.db.ExecContext(ctx, `
				UPDATE executions SET status = 'FAILED', error_message = 'marked failed by vornikctl doctor', updated_at = $2
				WHERE id = $1 AND status IN ('RUNNING', 'PENDING')
			`, s.id, time.Now().UTC())
			if err == nil {
				check.Fixed++
			}
		}
		if check.Fixed > 0 {
			check.Status = "OK"
			check.Message = fmt.Sprintf("marked %d stuck executions as FAILED", check.Fixed)
		}
	}

	return check
}

// checkTaskStateAudit detects terminal tasks with leaked lease fields.
func (h *DoctorHandlers) checkTaskStateAudit(ctx context.Context, fix bool) DoctorCheck {
	var leaked int64
	err := h.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE status IN ('COMPLETED', 'FAILED', 'CANCELLED')
		  AND lease_id IS NOT NULL
	`).Scan(&leaked)
	if err != nil {
		return DoctorCheck{Name: "task_state_audit", Status: "ERROR", Message: fmt.Sprintf("query failed: %v", err)}
	}

	if leaked == 0 {
		return DoctorCheck{Name: "task_state_audit", Status: "OK", Message: "no state leaks"}
	}

	check := DoctorCheck{
		Name:    "task_state_audit",
		Status:  "WARNING",
		Message: fmt.Sprintf("%d terminal tasks still have lease fields set (data leak)", leaked),
	}

	if fix {
		res, err := h.db.ExecContext(ctx, `
			UPDATE tasks
			SET lease_id = NULL, leased_at = NULL, leased_by = NULL, lease_expires_at = NULL, updated_at = $1
			WHERE status IN ('COMPLETED', 'FAILED', 'CANCELLED')
			  AND lease_id IS NOT NULL
		`, time.Now().UTC())
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				check.Fixed = int(n)
				check.Status = "OK"
				check.Message = fmt.Sprintf("cleaned lease fields from %d terminal tasks", n)
			}
		}
	}

	return check
}

// checkConfigValidation validates all swarm/project/workflow YAML configs.
func (h *DoctorHandlers) checkConfigValidation() DoctorCheck {
	name := "config_validation"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config directory configured, skipping validation"}
	}

	reg := registry.New()
	if err := reg.Stage(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf("failed to load configs: %v", err)}
	}
	var items []string
	if index := reg.StagedTreeIndex(); index != nil {
		for _, rejected := range index.Rejected {
			items = append(items, fmt.Sprintf("%s %s: %s", rejected.Kind, rejected.Path, rejected.Error))
		}
	}
	if err := reg.ValidateStaged(); err != nil {
		items = append(items, err.Error())
	}
	if len(items) > 0 {
		return DoctorCheck{
			Name: name, Status: "ERROR", Message: "config validation failed", Items: items,
		}
	}

	if lines, examined := registry.MisnamedProjectFiles(reg.StagedTreeIndex()); len(lines) > 0 {
		return DoctorCheck{Name: name, Status: "WARNING", Items: lines,
			Message: fmt.Sprintf("all configs valid, but %d of %d projects are in a file of another name", len(lines), examined)}
	}

	if lines := reg.StagedMissingRoles(); len(lines) > 0 { // GitHub #1538
		return DoctorCheck{Name: name, Status: "WARNING", Items: lines,
			Message: fmt.Sprintf("all configs valid, but %d workflow(s) need a role that a project running them does not have", len(lines))}
	}

	return DoctorCheck{Name: name, Status: "OK", Message: "all configs valid"}
}

// checkDatabaseSchema verifies that expected tables and indexes exist.
func (h *DoctorHandlers) checkDatabaseSchema(ctx context.Context) DoctorCheck {
	name := "database_schema"

	requiredTables := []string{
		"tasks", "executions", "artifacts",
		"tool_audit_log", "task_watchers", "migrations",
		"project_memory_chunks", // 2026.4.7
		"memory_embed_queue",    // 2026.4.7
		"task_llm_usage",        // 2026.4.11
		"webhook_events",        // 2026.4.15
	}
	requiredIndexes := []string{
		"idx_tasks_queue_lookup",
		"idx_tasks_project",
		"idx_tasks_status",
		"idx_tasks_lease_expired",
		"idx_executions_task",
		"idx_executions_project",
		"idx_executions_status",
		"idx_artifacts_execution",
		"idx_tool_audit_log_project",
		"idx_tool_audit_log_task",
		"idx_task_watchers_task",
		"idx_memory_project",              // 2026.4.7
		"idx_memory_hash",                 // 2026.4.7
		"idx_task_llm_usage_project_time", // 2026.4.11
		"idx_task_llm_usage_task",         // 2026.4.11
		"idx_task_llm_usage_role_model",   // 2026.4.11
	}

	var missing []string
	tableSQL := `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)`
	indexSQL := `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = $1)`
	if h.sqlite {
		// Postgres' catalogs do not exist here, so every table and index was
		// reported missing on every SQLite installation (GitHub #1381). Its
		// schema has no migrations table and no embedding queue, and its
		// indexes have other names.
		tableSQL = `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = $1)`
		requiredTables = slices.DeleteFunc(requiredTables, func(t string) bool { return t == "migrations" || t == "memory_embed_queue" })
		requiredIndexes = nil
	}

	for _, table := range requiredTables {
		var exists bool
		err := h.db.QueryRowContext(ctx, tableSQL, table).Scan(&exists)
		if err != nil || !exists {
			missing = append(missing, "table: "+table)
		}
	}

	for _, idx := range requiredIndexes {
		var exists bool
		err := h.db.QueryRowContext(ctx, indexSQL, idx).Scan(&exists)
		if err != nil || !exists {
			missing = append(missing, "index: "+idx)
		}
	}

	if len(missing) > 0 {
		return DoctorCheck{
			Name:    name,
			Status:  "ERROR",
			Message: fmt.Sprintf("%d missing tables/indexes (run migrations)", len(missing)),
			Items:   missing,
		}
	}

	if h.sqlite {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d of %d tables present (indexes are examined on Postgres only)",
			len(requiredTables), len(requiredTables))}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: "all tables and indexes present"}
}

// checkOrphanFKRows detects rows that reference tasks/executions which no
// longer exist. Schema ON DELETE CASCADE covers most paths, but rows can
// be orphaned when a table is populated AFTER its parent is deleted (e.g.
// a race between retention prune and a late in-flight write) or when an
// operator runs a raw DELETE outside the repo layer. Report what we find;
// --fix removes them.
func (h *DoctorHandlers) checkOrphanFKRows(ctx context.Context, fix bool) DoctorCheck {
	name := "orphan_fk_rows"
	type probe struct {
		label     string
		countSQL  string
		deleteSQL string
		args      []any
	}
	// tool_audit_log rows younger than the retention floor are the audit trail
	// outliving its task (tasks are pruned at tasks_days, typically well under
	// six months), not garbage — the same reasoning as the cost ledger below.
	// Without this bound --fix bypassed the six-month floor (AI Act Art 26(6);
	// audit 2026-10-12, https://docs.vornik.io §2.3).
	auditFloorCutoff := time.Now().UTC().AddDate(0, 0, -retention.EffectiveToolAuditFloor(h.toolAuditFloorDays))
	// A genuine orphan is a row that NAMES a task which no longer
	// exists — a dangling reference left behind by a delete. A row
	// whose task_id is NULL or '' is NOT task-scoped at all and must
	// be excluded: task_llm_usage carries dispatcher rows (session-
	// scoped, session_id populated, task_id NULL — see the column
	// comment) and background-maintenance rows (kg_extraction /
	// memory_narrative / memory_titler etc.) that have no task by
	// design. Without the `task_id IS NOT NULL AND task_id <> ''`
	// guard, `NOT EXISTS (... WHERE id = task_id)` is TRUE for every
	// NULL task_id (since `id = NULL` is never true), so the check
	// flagged — and --fix DELETED — legitimate task-less cost records,
	// which is why the count "regenerated" after every clean: those
	// workers run continuously. task_watchers gets the same guard
	// defensively (a watcher should always be task-scoped).
	// SQL is alias-free and table-qualified so it parses identically
	// on Postgres (production) and SQLite (tests) — SQLite rejects the
	// `DELETE FROM t alias` form Postgres tolerates.
	probes := []probe{
		{
			label: "tool_audit_log",
			// A companion row's task_id is the synthetic session id
			// "companion:<api_key_id>" by design (B-17): it never names a
			// task, so it can never dangle — excluded like NULL/'' (companion
			// tool-audit design, 2026-09-24; --fix would otherwise delete the
			// whole companion audit trail). Real task ids are GenerateID("task").
			countSQL: `SELECT COUNT(*) FROM tool_audit_log
			           WHERE tool_audit_log.task_id IS NOT NULL AND tool_audit_log.task_id <> ''
			             AND tool_audit_log.task_id NOT LIKE 'companion:%'
			             AND tool_audit_log.created_at < $1
			             AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = tool_audit_log.task_id)`,
			deleteSQL: `DELETE FROM tool_audit_log
			            WHERE tool_audit_log.task_id IS NOT NULL AND tool_audit_log.task_id <> ''
			              AND tool_audit_log.task_id NOT LIKE 'companion:%'
			              AND tool_audit_log.created_at < $1
			              AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = tool_audit_log.task_id)`,
			args: []any{auditFloorCutoff},
		},
		{
			label: "task_watchers",
			countSQL: `SELECT COUNT(*) FROM task_watchers
			           WHERE task_watchers.task_id IS NOT NULL AND task_watchers.task_id <> ''
			             AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = task_watchers.task_id)`,
			deleteSQL: `DELETE FROM task_watchers
			            WHERE task_watchers.task_id IS NOT NULL AND task_watchers.task_id <> ''
			              AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = task_watchers.task_id)`,
		},
	}

	var items []string
	totalOrphans := 0
	totalFixed := 0
	for _, p := range probes {
		var n int
		if err := h.db.QueryRowContext(ctx, p.countSQL, p.args...).Scan(&n); err != nil {
			items = append(items, fmt.Sprintf("%s: probe failed: %v", p.label, err))
			continue
		}
		if n == 0 {
			continue
		}
		totalOrphans += n
		if fix {
			res, err := h.db.ExecContext(ctx, p.deleteSQL, p.args...)
			if err != nil {
				items = append(items, fmt.Sprintf("%s: %d orphans (delete failed: %v)", p.label, n, err))
				continue
			}
			aff, _ := res.RowsAffected()
			totalFixed += int(aff)
			items = append(items, fmt.Sprintf("%s: %d orphans removed", p.label, aff))
		} else {
			items = append(items, fmt.Sprintf("%s: %d orphan row(s)", p.label, n))
		}
	}

	// The cost LEDGER, separately and with no delete statement at all
	// (orphan-FK ledger design, 2026-09-24): a task_llm_usage row whose task
	// was deleted is the record of money spent, not garbage.
	ledger, ledgerErr := h.countLedgerOrphans(ctx)
	var parts []string
	if ledgerErr == nil && ledger.recent > 0 {
		parts = append(parts, fmt.Sprintf("%d cost-ledger rows for tasks deleted in the last %d days — task deletes do "+
			"not cascade to cost rows; find what deleted them", ledger.recent, int(ledgerRecentWindow.Hours()/24)))
		items = append(items, fmt.Sprintf("task_llm_usage: %d recent row(s) for deleted tasks (kept, not removed)", ledger.recent))
	}
	switch {
	case totalOrphans == 0 && ledgerErr == nil && ledger.kept == 0:
		// Truly clean: the usage table has nothing naming a deleted task either.
		parts = append(parts, "no orphan rows across audit/usage/watchers")
	case totalOrphans == 0:
		parts = append(parts, "no orphan rows across audit/watchers")
	case fix:
		parts = append(parts, fmt.Sprintf("%d orphan rows cleaned up", totalFixed))
	default:
		parts = append(parts, fmt.Sprintf("%d orphan rows referencing missing tasks", totalOrphans))
	}
	if ledgerErr != nil {
		parts = append(parts, fmt.Sprintf("cost-ledger count unavailable: %v", ledgerErr))
	} else if ledger.kept > 0 {
		parts = append(parts, fmt.Sprintf("%d cost-ledger rows (%d deleted tasks) kept by design", ledger.kept, ledger.tasks))
	}

	status := "OK"
	if totalOrphans > 0 && (!fix || totalFixed != totalOrphans) {
		status = "WARNING"
	}
	// Recent ledger rows mean a task was deleted recently; that is a WARNING
	// whatever the orphan count, and the fix path's OK flip does not reset it.
	if ledgerErr == nil && ledger.recent > 0 {
		status = "WARNING"
	}
	return DoctorCheck{Name: name, Status: status, Message: strings.Join(parts, "; "),
		Items: items, Fixed: totalFixed, Kept: ledger.kept}
}

// ledgerRecentWindow bounds "recent" for cost-ledger rows whose task is gone:
// a row recorded within it means the task was deleted recently. 30 days — the
// window the doctor's other recency checks use for "is this still happening".
const ledgerRecentWindow = 30 * 24 * time.Hour

// ledgerOrphans is what the cost-ledger probe measures.
type ledgerOrphans struct {
	kept, tasks, recent int
}

// countLedgerOrphans counts task_llm_usage rows naming a task that no longer
// exists: all of them, the distinct tasks, and those recorded recently. One
// portable query — the cutoff is a parameter, so no dialect date arithmetic.
// Read-only; there is deliberately no delete counterpart.
func (h *DoctorHandlers) countLedgerOrphans(ctx context.Context) (ledgerOrphans, error) {
	var l ledgerOrphans
	err := h.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COUNT(DISTINCT task_llm_usage.task_id),
		       COALESCE(SUM(CASE WHEN task_llm_usage.recorded_at >= $1 THEN 1 ELSE 0 END), 0)
		  FROM task_llm_usage
		 WHERE task_llm_usage.task_id IS NOT NULL AND task_llm_usage.task_id <> ''
		   AND NOT EXISTS (SELECT 1 FROM tasks WHERE tasks.id = task_llm_usage.task_id)`,
		time.Now().UTC().Add(-ledgerRecentWindow),
	).Scan(&l.kept, &l.tasks, &l.recent)
	return l, err
}

// checkAPISecurityPosture flags a deployment that listens on a non-loopback
// interface with API auth disabled — a classic "I set it up for local dev
// and forgot to turn auth on before exposing it" trap. The daemon refuses
// to start with auth_enabled=true and no keys, so the only way to reach
// production without auth is the explicit-disable path; this check makes
// that explicit.
func (h *DoctorHandlers) checkAPISecurityPosture() DoctorCheck {
	name := "api_security_posture"
	if h.serverAddress == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "server address not captured; skipping"}
	}
	// serverAddress is host:port; a bare ":port" listens everywhere.
	loopback := listensOnlyOnLoopback(h.serverAddress)
	if h.apiAuthEnabled {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("API auth enabled on %s", h.serverAddress)}
	}
	if loopback {
		return DoctorCheck{
			Name:    name,
			Status:  "OK",
			Message: fmt.Sprintf("API auth disabled but listening on loopback (%s) — acceptable for local dev", h.serverAddress),
		}
	}
	return DoctorCheck{
		Name:    name,
		Status:  "ERROR",
		Message: fmt.Sprintf("API auth is DISABLED and listening on non-loopback %s — set api.auth_enabled: true and configure api_keys", h.serverAddress),
	}
}

// checkAPIKeyStrength flags keys that are obviously weak (short, example
// placeholders) so they don't silently survive from a quickstart into a
// production deployment.
func (h *DoctorHandlers) checkAPIKeyStrength() DoctorCheck {
	name := "api_key_strength"
	if !h.apiAuthEnabled {
		return DoctorCheck{Name: name, Status: "OK", Message: "API auth disabled; no keys to check"}
	}
	if len(h.apiKeys) == 0 {
		return DoctorCheck{Name: name, Status: "ERROR", Message: "API auth enabled but no api_keys configured"}
	}
	weakPatterns := []string{"changeme", "test", "example", "dev-key", "secret", "password", "token", "123"}
	var problems []string
	for i, key := range h.apiKeys {
		lower := strings.ToLower(key)
		switch {
		case len(key) < 24:
			problems = append(problems, fmt.Sprintf("key #%d: too short (%d chars; need ≥24)", i+1, len(key)))
		case strings.ContainsAny(key, " \t\n"):
			problems = append(problems, fmt.Sprintf("key #%d: contains whitespace", i+1))
		default:
			for _, p := range weakPatterns {
				if strings.Contains(lower, p) {
					problems = append(problems, fmt.Sprintf("key #%d: contains weak substring %q", i+1, p))
					break
				}
			}
		}
	}
	if len(problems) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d API key(s) look strong", len(h.apiKeys))}
	}
	return DoctorCheck{
		Name:    name,
		Status:  "WARNING",
		Message: fmt.Sprintf("%d API key(s) look weak — rotate with strong random values", len(problems)),
		Items:   problems,
	}
}

// referencedModels is every model id the deployment references, with the
// SURFACE that named it so a finding says where to go. Deduped by id: a model
// used as both a role model and a daemon default is one gap, not two.
//
// Pre-2026-09-02 this walked role.Model alone — 11 ids of the 28 this
// deployment references — and then reported "all N models have pricing
// entries". An unpriced id does not fail; it silently inherits
// default{1.00, 3.00}, so the check that exists to catch a fabricated rate
// was reporting OK. See
// https://docs.vornik.io
func (h *DoctorHandlers) referencedModels(reg *registry.Registry) map[string][]string {
	refs := map[string][]string{} // model id → surfaces naming it
	add := func(model, surface string) {
		model = strings.TrimSpace(model)
		if model == "" {
			return // an unconfigured surface is not a gap
		}
		refs[model] = append(refs[model], surface)
	}
	for _, swarm := range reg.ListSwarms() {
		for _, role := range swarm.Roles {
			add(role.Model, fmt.Sprintf("swarm %q role %q model", swarm.ID, role.Name))
			add(role.ModelFallback, fmt.Sprintf("swarm %q role %q modelFallback", swarm.ID, role.Name))
		}
	}
	for _, project := range reg.ListProjects() {
		add(project.HallucinationJudge.Model, fmt.Sprintf("project %q hallucinationJudge.model", project.ID))
		add(project.TaintLineage.JudgeModel, fmt.Sprintf("project %q taint_lineage.judge_model", project.ID))
	}
	for surface, model := range h.modelRefs {
		add(model, surface)
	}
	return refs
}

// checkPricingCoverage verifies every model referenced in any swarm role
// has an explicit pricing.yaml entry. Missing entries mean cost metrics
// use the fallback `default` rate silently, which is usually conservative
// but sometimes wildly wrong.
func (h *DoctorHandlers) checkPricingCoverage() DoctorCheck {
	name := "pricing_coverage"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config dir; skipping"}
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v", err)}
	}

	path := h.pricingPath
	if path == "" {
		return DoctorCheck{Name: name, Status: "WARNING", Message: "pricing.yaml path not configured; cost metrics use default rate"}
	}
	table, err := pricing.Load(path)
	if err != nil {
		return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf("load pricing table: %v", err)}
	}

	refs := h.referencedModels(reg)

	// Priced ids indexed by their NORMALISED form, so a miss that is only a
	// spelling difference can be named as one. Built once, not per miss.
	pricedByNormal := map[string]string{}
	for _, id := range table.IDs() {
		if n := normaliseModelID(id); n != "" {
			// table.IDs() is sorted, so a collision resolves deterministically
			// to the first — the report is advisory, and a stable answer beats
			// an arbitrary one.
			if _, seen := pricedByNormal[n]; !seen {
				pricedByNormal[n] = id
			}
		}
	}

	var missing []string
	for model, surfaces := range refs {
		if _, known := table.Lookup(model); known {
			continue
		}
		sort.Strings(surfaces)
		// A SPELLING VARIANT IS A DIFFERENT FINDING WITH A DIFFERENT REMEDY.
		// Lookup is exact-match, so `DeepSeek-V4-Flash-0731` misses the priced
		// `deepseek-v4-flash:0731` and bills at the fabricated default — the
		// live 2026-08-23 case, ~15x input / ~17x output overstatement for
		// weeks. Telling the operator to "add it to pricing.yaml" is the WRONG
		// repair: it creates a second entry for one model and the two spellings
		// then drift. The fix is to align the id, so the finding says that.
		if priced, ok := pricedByNormal[normaliseModelID(model)]; ok {
			missing = append(missing, fmt.Sprintf(
				"%s — referenced by %s; NOT priced, but %q is: same id under a different spelling. "+
					"Align the id rather than adding a second pricing entry, or the two spellings drift apart",
				model, strings.Join(surfaces, ", "), priced))
			continue
		}
		missing = append(missing, fmt.Sprintf("%s — referenced by %s; bills at the default rate, which is fabricated",
			model, strings.Join(surfaces, ", ")))
	}
	sort.Strings(missing) // deterministic output

	// The message states WHAT WAS EXAMINED. "all N models" was the original
	// defect: it counted role models and claimed everything.
	set := 0
	for _, model := range h.modelRefs {
		if strings.TrimSpace(model) != "" {
			set++
		}
	}
	scope := fmt.Sprintf("swarm role models and fallbacks, project judges, and every model setting of the daemon's configuration as it was at start (%d, of which %d name a model; an empty one follows its default)", len(h.modelRefs), set)
	if len(missing) == 0 {
		return DoctorCheck{
			Name:    name,
			Status:  "OK",
			Message: fmt.Sprintf("%d model id(s) priced across %s", len(refs), scope),
		}
	}
	return DoctorCheck{
		Name:   name,
		Status: "WARNING",
		Message: fmt.Sprintf("%d of %d model id(s) missing from pricing.yaml — cost metrics for them use the default rate. Checked %s",
			len(missing), len(refs), scope),
		Items: missing,
	}
}

// normaliseModelID folds a model id to the form used ONLY to spot
// spelling variants of an already-priced id. It is never used for pricing
// lookup: billing stays exact-match, because guessing which entry an unknown id
// meant is how a wrong rate becomes invisible.
//
// Case and separators are folded because that is the observed failure —
// `DeepSeek-V4-Flash-0731` against the priced `deepseek-v4-flash:0731` differs
// in both. Folding aggressively is safe HERE and nowhere else: the only
// consequence is which advisory sentence the operator reads, and the id is
// reported as unpriced either way.
func normaliseModelID(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		switch r {
		case '-', '_', ':', '.', '/', ' ':
			// separator noise, not identity
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// checkAutonomyBudgetGuard warns on projects with autonomy enabled but
// no budget caps configured. The combination is a latent runaway-cost
// risk: autonomy schedules tasks on a timer, each task draws LLM tokens,
// and without a budget cap the only defence is the scheduler's rate
// limit (which only bounds frequency, not spend per task).
func (h *DoctorHandlers) checkAutonomyBudgetGuard() DoctorCheck {
	name := "autonomy_budget_guard"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config dir; skipping"}
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v; skipping", err)}
	}
	var unguarded []string
	for _, p := range reg.ListProjects() {
		if !p.Autonomy.Enabled {
			continue
		}
		b := p.Budget
		if b.DailyHardUSD == 0 && b.MonthlyHardUSD == 0 {
			unguarded = append(unguarded, fmt.Sprintf("%s: autonomy enabled, no hard $ cap", p.ID))
		}
	}
	if len(unguarded) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "all autonomous projects have at least one hard $ cap"}
	}
	return DoctorCheck{
		Name:    name,
		Status:  "WARNING",
		Message: fmt.Sprintf("%d autonomous project(s) have no $ cap — a misbehaving loop can accumulate cost unbounded", len(unguarded)),
		Items:   unguarded,
	}
}

// checkBudgetUtilisation lists projects at or near their hard cap. 80% of the
// cap triggers a warning: enough lead time to raise it or investigate before
// work is refused. The sums are budget.Spent, the ones the cap itself compares,
// so both count the day and the month in the project's own time zone (#1821).
func (h *DoctorHandlers) checkBudgetUtilisation(ctx context.Context, now time.Time) DoctorCheck {
	name := "budget_utilisation"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config dir; skipping"}
	}
	if h.server == nil || h.server.llmUsageRepo == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the cost ledger is not wired; no project's spend was examined"}
	}
	reg := registry.New()
	if _, err := reg.LoadUsable(h.configDir); err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("registry load failed: %v; skipping", err)}
	}

	var warnings, unread []string
	examined := 0
	worst := "OK"
	for _, p := range reg.ListProjects() {
		b := p.Budget
		if b.DailyHardUSD == 0 && b.MonthlyHardUSD == 0 {
			continue
		}
		daily, monthly, err := budget.Spent(ctx, h.server.llmUsageRepo, p, now)
		if err != nil {
			unread = append(unread, fmt.Sprintf("%s: spend not examined: %v", p.ID, err))
			continue
		}
		examined++
		checkWindow := func(label string, spend, hard float64) {
			if hard <= 0 {
				return
			}
			ratio := spend / hard
			if ratio >= 1.0 {
				warnings = append(warnings, fmt.Sprintf("%s: %s spend $%.2f / $%.2f (over cap)", p.ID, label, spend, hard))
				worst = "ERROR"
			} else if ratio >= 0.8 {
				warnings = append(warnings, fmt.Sprintf("%s: %s spend $%.2f / $%.2f (%.0f%%)", p.ID, label, spend, hard, ratio*100))
				if worst == "OK" {
					worst = "WARNING"
				}
			}
		}
		checkWindow("daily", daily, b.DailyHardUSD)
		checkWindow("monthly", monthly, b.MonthlyHardUSD)
	}
	scope := fmt.Sprintf("%d project(s) with a hard cap examined", examined)
	if len(unread) > 0 {
		scope += fmt.Sprintf(", %d could not be read", len(unread))
	}
	if len(warnings) > 0 {
		return DoctorCheck{
			Name:    name,
			Status:  worst,
			Message: fmt.Sprintf("%d project/window(s) at ≥80%% of hard cap; %s", len(warnings), scope),
			Items:   append(warnings, unread...),
		}
	}
	// A ledger that cannot be read is no proof of a low spend.
	if len(unread) > 0 {
		return DoctorCheck{Name: name, Status: "WARNING", Message: "no spend near a budget cap was seen, but not all was examined: " + scope, Items: unread}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: "no projects near a budget cap; " + scope}
}

type orphanWorktreeFinding struct {
	project string
	taskID  string
	path    string
	reason  string
	keep    bool // report it, never remove it: whose work it is cannot be shown
}

// checkOrphanWorktrees scans every project workspace for <project>/.worktrees/
// subdirectories that don't correspond to an active task. Startup prune handles
// these, but a running deployment can accumulate them when tasks fail between
// worktree create and worktree remove. With --fix, remove only directories
// whose task this database knows to be terminal, as startup prune does. A task
// it does not know may be the running work of another daemon on this root
// (GitHub #357): that directory is reported and kept.
func (h *DoctorHandlers) checkOrphanWorktrees(ctx context.Context, fix bool) DoctorCheck {
	name := "orphan_worktrees"
	if h.workspacesRoot == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no workspaces root configured; skipping"}
	}
	findings, projectsChecked, unread, err := scanOrphanWorktrees(h.workspacesRoot, func(taskID string) (string, error) {
		var status string
		// No ::text cast: tasks.status is a Postgres enum, which database/sql
		// scans into a string with or without the coercion, and the cast is a
		// syntax error on SQLite (design E2).
		err := h.db.QueryRowContext(ctx,
			`SELECT status FROM tasks WHERE id = $1`, taskID,
		).Scan(&status)
		return status, err
	})
	if err != nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: fmt.Sprintf("workspaces root not readable: %v; skipping", err)}
	}
	if unread > 0 && len(findings) == 0 {
		return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("%d worktree dir(s) not examined: the task lookup failed", unread)}
	}
	if len(findings) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("no orphan worktree dirs across %d project(s)", projectsChecked)}
	}
	items := make([]string, 0, len(findings))
	check := DoctorCheck{
		Name:    name,
		Status:  "WARNING",
		Message: fmt.Sprintf("%d orphan worktree dir(s) found", len(findings)),
	}
	if fix {
		check.Fixed, items, check.Removed = fixOrphanWorktreeFindings(findings)
	} else {
		for _, finding := range findings {
			items = append(items, formatOrphanWorktreeFinding(finding))
		}
	}
	check.Items = items
	if fix {
		check.Message = fmt.Sprintf("removed %d orphan worktree dir(s)", check.Fixed)
		if left := len(findings) - check.Fixed; left > 0 {
			check.Message += fmt.Sprintf(", %d not removed", left)
		} else {
			check.Status = "OK"
		}
	}
	if unread > 0 {
		check.Status = "WARNING"
		check.Message += fmt.Sprintf("; %d not examined: the task lookup failed", unread)
	}
	return check
}

// fixOrphanWorktreeFindings removes the orphan worktree directories and
// reports each one it removed as "<project>/<taskID>".
//
// git's administrative side (`git worktree prune`, and `git branch -D
// worktree/<taskID>`, without which a later `git worktree add` for the same
// task fails with "already exists") is NOT done here any more: that is a
// process spawn, and this runs inside a REST request (process-spawn law, S2).
// `vornikctl doctor --fix` does it on the host for exactly the worktrees
// listed in the check's Removed field.
func fixOrphanWorktreeFindings(findings []orphanWorktreeFinding) (int, []string, []string) {
	items := make([]string, 0, len(findings))
	var removed []string
	fixed := 0
	for _, finding := range findings {
		rel := formatOrphanWorktreeFinding(finding)
		if finding.keep {
			items = append(items, rel+" not removed: when no other daemon uses this folder, delete it by hand")
			continue
		}
		if err := os.RemoveAll(finding.path); err != nil {
			items = append(items, fmt.Sprintf("%s; remove failed: %v", rel, err))
			continue
		}
		fixed++
		items = append(items, rel+" removed")
		removed = append(removed, finding.project+"/"+finding.taskID)
	}
	return fixed, items, removed
}

func formatOrphanWorktreeFinding(finding orphanWorktreeFinding) string {
	return fmt.Sprintf("%s (%s)", filepath.Join(finding.project, ".worktrees", finding.taskID), finding.reason)
}

// scanOrphanWorktrees returns the findings, the number of projects with a
// worktrees folder, and the number of worktrees whose task lookup failed.
func scanOrphanWorktrees(workspacesRoot string, taskStatus func(taskID string) (string, error)) (findings []orphanWorktreeFinding, projectsChecked, unread int, err error) {
	entries, err := os.ReadDir(workspacesRoot)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		wt := filepath.Join(workspacesRoot, e.Name(), ".worktrees")
		info, err := os.Lstat(wt)
		if err != nil {
			continue // no worktrees dir for this project — fine
		}
		if !info.IsDir() {
			// An agent can write in the project folder. Behind a link lies
			// somebody else's folder, and all in it looks like an orphan.
			findings = append(findings, orphanWorktreeFinding{project: e.Name(), path: wt, reason: "not a folder but a link or a file", keep: true})
			continue
		}
		wtEntries, err := os.ReadDir(wt)
		if err != nil {
			continue
		}
		projectsChecked++
		for _, w := range wtEntries {
			if !w.IsDir() {
				continue
			}
			taskID := w.Name()
			finding := orphanWorktreeFinding{project: e.Name(), taskID: taskID, path: filepath.Join(wt, taskID)}
			status, err := taskStatus(taskID)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				finding.reason, finding.keep = "task unknown to this daemon's database", true
				findings = append(findings, finding)
			case err != nil:
				unread++
			case status == "COMPLETED" || status == "FAILED" || status == "CANCELLED" || status == "CLOSED":
				finding.reason = fmt.Sprintf("task %s terminal", status)
				findings = append(findings, finding)
			}
		}
	}
	return findings, projectsChecked, unread, nil
}

// checkSecretsPermissions walks common secret locations and flags files
// that look like they carry credentials but have world-readable modes.
// OAuth tokens, bot tokens, API keys, SSH-style private keys, and session
// cookie jars should be 0600 / 0640 at worst.
//
// Intentionally name-pattern-driven rather than walking-every-file: the
// secrets/ tree on this deployment contains a ~622MB Chromium extraction
// for the LinkedIn MCP browser session (patchright-browsers/), all at
// mode 755 by design. Flagging every .pak and .dll is noise and hides
// the real findings.
//
// When fix=true, chmods each offending file to 0600 and each offending
// top-level dir to 0700. Conservative: doesn't touch anything outside
// the roots, doesn't descend into skipped subtrees.
func (h *DoctorHandlers) checkSecretsPermissions(fix bool) DoctorCheck {
	name := "secrets_permissions"

	// Search roots: $HOME/.config/vornik/secrets (operator-managed) and
	// any ./secrets relative to the config dir.
	var roots []string
	if home := os.Getenv("HOME"); home != "" {
		roots = append(roots, filepath.Join(home, ".config", "vornik", "secrets"))
	}
	if h.configDir != "" {
		roots = append(roots, filepath.Join(h.configDir, "secrets"))
	}

	// Skip subtrees that are known to be browser/runtime caches, not
	// credential material. Matched as a path substring so nested
	// installs are all caught.
	skipSubtreeSubstrings := []string{
		"/patchright-browsers/", // Patchright/Playwright Chromium extract
		"/chrome-linux",         // Chromium binary tree
		"/node_modules/",        // npm install output
		"/.cache/",              // generic cache convention
		"/__pycache__/",
	}

	// Files whose NAME matches these patterns are credential material
	// and must not be world-readable. Patterns are Boolean-OR — any
	// match marks the file as sensitive.
	isSensitiveName := func(base string) bool {
		lower := strings.ToLower(base)
		// Exact matches for well-known credential filenames.
		switch lower {
		case "credentials.json", "client_secret.json", "token.json",
			"cookies.json", "cookies.txt", "source-state.json",
			"gmail-token.json", "calendar-token.json",
			"browser-install.json",
			".env", "id_rsa", "id_ecdsa", "id_ed25519":
			return true
		}
		// Suffixes.
		for _, suffix := range []string{"-token.json", "_token.json", ".pem", ".key", ".keyfile"} {
			if strings.HasSuffix(lower, suffix) {
				return true
			}
		}
		// Substrings in filename. Also catches Google OAuth files like
		// "user@example.com.json" (workspace-mcp convention: one JSON per
		// authenticated user) — a .json file directly under a
		// workspace/ subtree is treated as credential material even
		// without a "token" substring in the name.
		for _, substr := range []string{"credential", "secret", "apikey", "api_key", "token"} {
			if strings.Contains(lower, substr) {
				return true
			}
		}
		// Heuristic catch-all: *.json that sits inside a path segment
		// like /workspace/, /gmail/, /oauth/, /linkedin/ (OAuth scope
		// dirs the operator creates under secrets/<project>/). Pass
		// the full path here so the caller can enable this path-based
		// check. We return false from the name-only check; the walker
		// calls a companion isSensitivePath for the extra heuristics.
		return false
	}
	isSensitivePath := func(path string) bool {
		if !strings.HasSuffix(strings.ToLower(path), ".json") {
			return false
		}
		for _, seg := range []string{"/workspace/", "/gmail/", "/oauth/", "/linkedin/", "/calendar/", "/google/"} {
			if strings.Contains(path, seg) {
				return true
			}
		}
		return false
	}

	var problems []string
	fixed := 0
	sensitiveScanned := 0

	for _, root := range roots {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			continue
		}
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			// Prune excluded subtrees — don't descend into browser caches.
			for _, skip := range skipSubtreeSubstrings {
				if strings.Contains(path, skip) {
					if info.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if info.IsDir() {
				// Warn on world-readable dirs ONLY when they're a direct
				// child of the secrets root — the per-project / per-service
				// container whose name is itself identifying (e.g.
				// secrets/assistant, secrets/family). Anything deeper is
				// organisational scaffolding (linkedin/, profile/, etc.)
				// and noisy to flag.
				perm := info.Mode().Perm()
				if perm&0o007 != 0 {
					rel, _ := filepath.Rel(root, path)
					if rel != "." && !strings.Contains(rel, string(filepath.Separator)) {
						if fix {
							if err := os.Chmod(path, 0o700); err == nil {
								fixed++
								problems = append(problems, fmt.Sprintf("%s (dir was mode %o → chmod 0700)", path, perm))
							} else {
								problems = append(problems, fmt.Sprintf("%s (dir mode %o, chmod failed: %v)", path, perm, err))
							}
						} else {
							problems = append(problems, fmt.Sprintf("%s (dir mode %o, should be 0o700)", path, perm))
						}
					}
				}
				return nil
			}
			if !isSensitiveName(filepath.Base(path)) && !isSensitivePath(path) {
				return nil
			}
			sensitiveScanned++
			perm := info.Mode().Perm()
			if perm&0o007 != 0 {
				if fix {
					if err := os.Chmod(path, 0o600); err == nil {
						fixed++
						problems = append(problems, fmt.Sprintf("%s (was mode %o → chmod 0600)", path, perm))
					} else {
						problems = append(problems, fmt.Sprintf("%s (mode %o, chmod failed: %v)", path, perm, err))
					}
				} else {
					problems = append(problems, fmt.Sprintf("%s (mode %o, should be 0o600)", path, perm))
				}
			}
			return nil
		})
	}
	if sensitiveScanned == 0 && len(problems) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "no credential files found under secrets/; nothing to check"}
	}
	if len(problems) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d credential file(s) all restricted", sensitiveScanned)}
	}
	status := "WARNING"
	msg := fmt.Sprintf("%d credential file(s)/dir(s) world-readable", len(problems))
	if fix {
		msg = fmt.Sprintf("%d permission issue(s) found, %d chmod'd to restricted mode", len(problems), fixed)
		if fixed == len(problems) {
			status = "OK"
		}
	}
	return DoctorCheck{Name: name, Status: status, Message: msg, Items: problems, Fixed: fixed}
}

// SecretFieldsSnapshot returns a copy of the boot-time secret-field
// snapshot (dotted key → post-expansion value), or nil when none was
// captured. The configuration assistant's hygiene gate re-evaluates it
// FRESH against config.yaml on every request (2026-09-13 design §7.3).
func (h *DoctorHandlers) SecretFieldsSnapshot() map[string]string {
	if h == nil || h.secretFields == nil {
		return nil
	}
	out := make(map[string]string, len(h.secretFields))
	for k, v := range h.secretFields {
		out[k] = v
	}
	return out
}

// SetModelChecker installs the check a save runs before writing a model, and
// on a managed instance the catalogue a model must be in (GitHub #881). Nil
// leaves saves unchecked; a nil catalogue means not managed.
func (h *DoctorHandlers) SetModelChecker(c *modelcheck.Checker, managedCatalogue func() []string) {
	h.modelChecker, h.managedCatalogue = c, managedCatalogue
}
