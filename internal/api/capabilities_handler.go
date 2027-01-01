package api

import (
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/opsapi"
	"vornik.io/vornik/internal/version"
)

// CapabilitiesResponse is the wire shape of GET /api/v1/capabilities.
//
// Companion plugins (Claude Code today, Codex / opencode / Gemini CLI
// tomorrow) call this on first connect to discover what the daemon
// supports without hard-coding versions or feature names. The shape
// is deliberately additive: never rename a feature flag once it ships;
// flip a bool, or add a new key.
//
// AllowedProjects and AllowedWorkflows are filtered to the calling
// key's scope when auth is enabled (same semantics as ListProjects /
// ListWorkflows). When auth is disabled (single-operator dev mode),
// both fields are nil and the client should treat that as "no scope
// filter, full registry visible".
type CapabilitiesResponse struct {
	Version string `json:"version"`
	// Edition is the daemon's build edition, normalized ("community" or
	// "enterprise"). Added 2026-09-04 for the support bundle's version
	// provenance rule: a bundle collected locally states WHOSE version it
	// carries, and reporting the daemon's version beside the CLI's edition
	// would be a mixed answer to the one field a support engineer trusts
	// first (support-bundle-in-CE design §4.1).
	Edition    string          `json:"edition"`
	APIVersion string          `json:"apiVersion"`
	Transports []string        `json:"transports"`
	Features   map[string]bool `json:"features"`
	// OperationsAPI lists the operations API majors this release serves,
	// for a hosting control plane (GitHub #575). Unrelated to APIVersion,
	// which names the data-plane path version (/api/v1).
	OperationsAPI    []string          `json:"operationsAPI"`
	AllowedProjects  []ProjectSummary  `json:"allowedProjects"`
	AllowedWorkflows []WorkflowSummary `json:"allowedWorkflows"`
	ServerTime       time.Time         `json:"serverTime"`
	// Host is shown to an admin-class caller only: the facts vornikctl
	// agent connect checks before it connects a shell-capable harness
	// (agent-administered Vornik design §3; plan P6 amendment F1).
	Host *DaemonHostFacts `json:"host,omitempty"`
}

// DaemonHostFacts is the daemon's OS context. StoreKeyPath is a path, never
// the key: connect tries to open it for reading as the user the harness runs
// as, which is the readability check of plan P6 amendment F2.
type DaemonHostFacts struct {
	DaemonUID           int    `json:"daemon_uid"`
	DaemonContainerized bool   `json:"daemon_containerized"`
	StoreKeyPath        string `json:"store_key_path"`
}

// DaemonHost is what the service container knows about the daemon's host.
type DaemonHost struct {
	UID           int
	Containerized bool
	StoreKeyPath  string
}

// WithDaemonHost wires the host facts the capabilities response shows an
// admin-class caller.
func WithDaemonHost(h DaemonHost) ServerOption {
	return func(srv *Server) { srv.daemonHost = &h }
}

// GetCapabilities handles GET /api/v1/capabilities. Read-only,
// passes through the same auth middleware as the rest of /api/v1
// (so an unauthenticated request 401s when auth is on, and an
// authenticated request sees only its scoped projects/workflows).
//
// Adding a new capability:
//   - For boolean knobs, append a key to Features. Existing clients
//     that don't recognise it ignore it; clients that need it check
//     for true. Never rename a key once shipped.
//   - For richer surfaces (e.g. companion MCP endpoint path), add a
//     new sibling field on CapabilitiesResponse. Old clients ignore
//     unknown fields by default in encoding/json.
func (s *Server) GetCapabilities(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use GET")
		return
	}

	// The daemon's real build version, not the fallback constant. Clients use
	// this field to gate on server capability, so answering with a hardcoded
	// constant made every deployment look like the same ancient build.
	reportedVersion := s.BuildVersion()
	if strings.TrimSpace(reportedVersion) == "" {
		reportedVersion = version.Default
	}

	resp := CapabilitiesResponse{
		Version: reportedVersion,
		// adminSurfacePresent is the honest edition signal on the Server —
		// the service container sets it only inside its Enterprise providers
		// gate — so this cannot disagree with the surface actually served.
		Edition:       editionFromAdminSurface(s.adminSurfacePresent),
		APIVersion:    "v1",
		Transports:    []string{"http", "sse"},
		Features:      s.featureFlags(),
		OperationsAPI: opsapi.Served(),
		ServerTime:    time.Now().UTC(),
	}
	if s.daemonHost != nil && s.isAdminClassRequest(r) {
		resp.Host = &DaemonHostFacts{DaemonUID: s.daemonHost.UID, DaemonContainerized: s.daemonHost.Containerized, StoreKeyPath: s.daemonHost.StoreKeyPath}
	}

	if s.projectRegistry != nil {
		allowedProjects, scoped := requestScopedProjectSet(r)

		projects := s.projectRegistry.ListProjects()
		projSummaries := make([]ProjectSummary, 0, len(projects))
		for _, p := range projects {
			if p == nil {
				continue
			}
			if scoped && !allowedProjects[p.ID] {
				continue
			}
			projSummaries = append(projSummaries, projectSummaryFrom(p))
		}
		resp.AllowedProjects = projSummaries

		workflows := s.projectRegistry.ListWorkflows()
		visibleWFs := visibleWorkflowIDs(r, s.projectRegistry)
		wfSummaries := make([]WorkflowSummary, 0, len(workflows))
		for _, wf := range workflows {
			if wf == nil {
				continue
			}
			if visibleWFs != nil && !visibleWFs[wf.ID] {
				continue
			}
			wfSummaries = append(wfSummaries, workflowSummaryFrom(wf))
		}
		resp.AllowedWorkflows = wfSummaries
	}

	respondJSON(w, http.StatusOK, resp)
}

// featureFlags returns the daemon's capability flag map. Keep keys
// stable forever once shipped — clients pin behaviour on these.
// True means "fully wired and ready"; false means "not enabled in
// this build / config".
func (s *Server) featureFlags() map[string]bool {
	flags := map[string]bool{
		"tasks-v1":               true,
		"sse-events":             true,
		"registry-introspection": true,
		"project-templates":      true,
		"webhooks":               true,
		// Companion-plugin admin surface (LLD 21). True iff the
		// daemon has both the api-key persistence layer wired
		// AND a project registry to validate grants against.
		// The companion MCP server (companion-mcp) needs the
		// additional task-creator + task-repo dependencies to
		// actually serve delegate / status / result; the flag
		// stays honest so a half-wired daemon can advertise
		// admin-only mode without misleading the plugin.
		"companion-v1":  s.apiKeyRepo != nil && s.projectRegistry != nil,
		"companion-mcp": s.apiKeyRepo != nil && s.projectRegistry != nil && s.taskCreator != nil && s.taskRepo != nil,
		// A2A inbound — third parties posting tasks to vornik via
		// /a2a/v1/agents/. True only when the handler has been
		// explicitly wired in service.Container.
		"a2a-inbound": s.a2aHandler != nil,
		// Privileged-work broker (design 2026-09-29 §9). A front-agent plugin
		// offers broker workflows only when companion-broker is true, and
		// long-polls result() only when companion-result-wait is true; on an
		// older daemon both are absent and the plugin falls back to plain
		// delegate + polling. companion-result-wait needs the wait hub, since
		// without it wait_seconds is accepted and answered immediately.
		"companion-broker":        s.apiKeyRepo != nil && s.projectRegistry != nil && s.taskCreator != nil && s.taskRepo != nil,
		"companion-result-wait":   s.taskRepo != nil && s.taskWaitHub != nil,
		"companion-artifact-read": s.apiKeyRepo != nil && s.projectRegistry != nil && s.taskRepo != nil && s.executionRepo != nil && s.artifactRepo != nil && s.artifactOpener != nil,
		// GitHub #119 item 9 (live-task-observation design, "Change
		// 2026-10-08: progress while a task runs"): status and a non-terminal
		// result carry progress. It needs the execution repository; the
		// timestamps also need the live hub but the position does not.
		"companion-progress": s.taskRepo != nil && s.executionRepo != nil,
		// Broker design §6b (GitHub #119 item 9): delegate honours
		// max_age_seconds. Needs the reach hash a reuse is pinned to.
		"companion-result-reuse": s.taskRepo != nil && s.taskCreator != nil && s.reuseReachHash != nil,
		// Broker write-actions design §8: result/status carry actions and
		// catalog carries proposes; true only when writes are on and the
		// store is wired.
		"companion-broker-actions": s.brokerActionsCapable(),
		// Broker write-actions design §7a: delegate accepts notify and the
		// companion pusher runs (the store is wired only where it does).
		"companion-push": s.companionPushConfigs != nil,
		// Agent-administered Vornik (design §6; plan P6.4): an agent admin
		// key is offered the admin verbs. vornikctl agent connect refuses
		// early when this is false.
		"companion-admin": s.agentAdmin != nil && s.agentAdminEnabled != nil && s.agentAdminEnabled(),
		// GitHub #305 (LLD 21 §A): every companion tool refuses an argument
		// it does not declare, and list takes a project. A bundle sends
		// project to list only when companion-list-project is advertised;
		// an older daemon would drop it silently.
		"companion-strict-args":  s.apiKeyRepo != nil,
		"companion-list-project": s.apiKeyRepo != nil && s.taskRepo != nil,
		// GitHub #324 (LLD 21 §A, "list(project: \"*\")"): list takes "*",
		// every project the key covers. The Hermes digest sends it only when
		// advertised; an older daemon refuses "*" as an unknown project.
		"companion-list-all-projects": s.apiKeyRepo != nil && s.taskRepo != nil,
		// GitHub #1110: list {task_type} finds this key's task by task_type.
		"companion-list-task-type": s.apiKeyRepo != nil && s.taskRepo != nil,
		// GitHub #1114 part 2: reply answers the key's own waiting task;
		// status shows its open_question.
		"companion-reply": s.apiKeyRepo != nil && s.taskRepo != nil && s.taskMessageRepo != nil,
		// GitHub #1115 stage 3: subscribe/unsubscribe take a per-key event
		// webhook (agent admin keys; the push loop delivers it).
		"companion-subscribe": s.companionSubscriber != nil,
		// GitHub #1155: propose_schedule, list_schedules, remove_schedule for
		// a broker-project key; each schedule is approved on the paired phone.
		"companion-schedules": s.keySchedules.on(),
		// LLD 22, "Memory the user can see" (GitHub #119 item 6): memory_list
		// is served. Bundles fall back to recent_memory when it is absent.
		"companion-memory-list": s.memoryListAdapter() != nil,
		// Agent-administered design §22.2.9 (GitHub #119 item 8):
		// add_mcp_server and add_api accept an account; a bundle sends it
		// only when this is true.
		"agent-accounts": s.agentAdmin != nil && s.agentAdminEnabled != nil && s.agentAdminEnabled(),
	}
	return flags
}
