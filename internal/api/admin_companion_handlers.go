package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/companiontools"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// Companion-plugin surface (LLD 21).
//
//   POST /api/v1/companion/grant   — mint a scoped bearer key
//   GET  /api/v1/companion/keys    — list companion keys for a project
//
// Both gate on project scope via requestAllowsProject — companion key minting
// is a per-project self-service action so it works in Community Edition (which
// has no admin surface). The caller must be allowed the target project; admin /
// unscoped keys and auth-off deployments pass. (Moved off requireAdminGate
// 2026-07-03 — CE stripped the admin surface, which 404'd the mint path.)
// The minted key never has admin scope itself; it's a regular DB-backed
// bearer with extra scope columns set.
//
// The grant handler returns the raw secret exactly once. Subsequent
// list calls (and the existing /api/v1/projects/{id}/keys list) return
// only the prefix. Operators capture the secret at grant time and feed
// it to the host LLM client's plugin store.

// knownCompanionClients lists the host-LLM clients Vornik ships an adapter
// for. It no longer gates a grant (companionClientKindRe does, GitHub #86):
// it names the known clients in the refusal's error text.
var knownCompanionClients = map[string]bool{
	"claude-code": true,
	"codex":       true,
	"gemini-cli":  true,
	"opencode":    true,
	// Front-agent harnesses that use Vornik as a privileged-work broker
	// and memory backend (broker design 2026-09-29 §9).
	"hermes":   true,
	"openclaw": true,
	// Claude Desktop / claude.ai reach Vornik through vornikctl agent
	// mcp-bridge (agent-administered Vornik plan P6.4).
	"claude-desktop": true,
}

// companionClientKindRe is what a client kind must look like (GitHub #86): a
// lowercase name of 2 to 32 characters. The closed knownCompanionClients set
// used to be the check, so a typo failed loudly but a new harness needed a
// daemon release; the generic harness contract chose the second.
var companionClientKindRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// knownCompanionClientsList is the operator-facing enumeration in error
// messages, derived so it cannot drift from the map.
func knownCompanionClientsList() string {
	out := make([]string, 0, len(knownCompanionClients))
	for k := range knownCompanionClients {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// companionGrantRequest is the body shape for POST /api/v1/companion/grant.
//
// AllowedWorkflows is the most ergonomically dangerous field — an
// explicit empty array means "no workflows" (effectively a useless
// key); a missing field means "every workflow the project permits".
// We require non-empty IF the field is present, and reject duplicates
// at validation time so an operator review of the list isn't misled.
type companionGrantRequest struct {
	ProjectID        string     `json:"projectId"`
	SessionLabel     string     `json:"sessionLabel"`
	ClientKind       string     `json:"clientKind"`
	AllowedWorkflows []string   `json:"allowedWorkflows,omitempty"`
	BudgetCapUSD     *float64   `json:"budgetCapUsd,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	// LLD 22 companion RAG capabilities. Default false; the CLI
	// surfaces --memory-read / --memory-write / --memory-all.
	MemoryRead  bool `json:"memoryRead,omitempty"`
	MemoryWrite bool `json:"memoryWrite,omitempty"`
	// Knowledge-skill capabilities (LLD 2026-07-07-knowledge-skill-store).
	// CLI: --skill-read / --skill-write / --skill-admin / --skill-all.
	// skill_write implies skill_read; skill_admin (the approval gate) is
	// independent and deliberately opt-in.
	SkillRead  bool `json:"skillRead,omitempty"`
	SkillWrite bool `json:"skillWrite,omitempty"`
	SkillAdmin bool `json:"skillAdmin,omitempty"`
	// DefaultRepoScope (migration 110) is the repo_scope the companion
	// MCP memory surface stamps on calls that omit it. Set it for
	// clients without a SessionStart scope injector (e.g. Codex) so
	// their deposits can't silently land NULL-scoped. Empty = no
	// default. CLI flag: --repo-scope.
	DefaultRepoScope string `json:"defaultRepoScope,omitempty"`
	// DelegateDisabled refuses every companion task tool for this key —
	// the shape of a front agent's MEMORY key (broker design §8). CLI flag:
	// --no-delegate.
	DelegateDisabled bool `json:"delegateDisabled,omitempty"`
	// AllowedTools is the key's tool allowlist (GitHub #1112; LLD 26 §6).
	// nil is no list. CLI flag: --tools.
	AllowedTools []string `json:"allowedTools,omitempty"`
	// RememberDefaultTTLDays is the expiry, in days, remember uses when a
	// call passes no ttl_days (GitHub #1109); 0 keeps the class default.
	// CLI flag: --remember-ttl-days.
	RememberDefaultTTLDays int `json:"rememberDefaultTtlDays,omitempty"`
	// AgentAdmin mints the agent admin key of Namespace (agent-administered
	// Vornik design §5). ProjectID is ignored: the key is bound to the
	// namespace's home project, which the grant creates.
	AgentAdmin bool   `json:"agentAdmin,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
}

// companionGrantResponse carries the one-time-visible secret back.
// Mirrors the createAPIKeyResponse shape for visual consistency with
// the existing CLI, plus the companion-scope echo so operators can
// confirm the grant landed with the intended scope.
type companionGrantResponse struct {
	ID               string     `json:"id"`
	ProjectID        string     `json:"projectId"`
	SessionLabel     string     `json:"sessionLabel,omitempty"`
	ClientKind       string     `json:"clientKind"`
	Secret           string     `json:"secret"`
	KeyPrefix        string     `json:"keyPrefix"`
	AllowedWorkflows []string   `json:"allowedWorkflows,omitempty"`
	BudgetCapUSD     *float64   `json:"budgetCapUsd,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	MemoryRead       bool       `json:"memoryRead,omitempty"`
	MemoryWrite      bool       `json:"memoryWrite,omitempty"`
	SkillRead        bool       `json:"skillRead,omitempty"`
	SkillWrite       bool       `json:"skillWrite,omitempty"`
	SkillAdmin       bool       `json:"skillAdmin,omitempty"`
	DefaultRepoScope string     `json:"defaultRepoScope,omitempty"`
	DelegateDisabled bool       `json:"delegateDisabled,omitempty"`
	AllowedTools     []string   `json:"allowedTools,omitempty"`
	AgentAdmin       bool       `json:"agentAdmin,omitempty"`
	Namespace        string     `json:"namespace,omitempty"`
	// RememberDefaultTTLDays echoes the key's default remember expiry (#1109).
	RememberDefaultTTLDays int `json:"rememberDefaultTtlDays,omitempty"`
}

// CompanionGrant handles POST /api/v1/companion/grant. Mints a
// per-session bearer scoped to one project + an optional workflow
// allowlist + an optional USD budget cap. Returns the raw secret
// EXACTLY ONCE — the caller must capture it.
//
// Validation, in order (every failure surfaces a distinct error code
// so the CLI/UI can pinpoint the operator's mistake):
//   - clientKind matches companionClientKindRe (any client, GitHub #86)
//   - projectId references a loaded project
//   - allowedWorkflows (if present) is non-empty + each ID resolves
//     in the project registry
//   - budgetCapUsd (if present) is > 0
//
// The handler is intentionally strict about workflow IDs even when
// the operator could omit the field. We'd rather fail at grant time
// than at the first delegate() call when the plugin user is mid-flow.
func (s *Server) CompanionGrant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}

	body, err := readLimitedBody(w, r, 8192)
	if err != nil {
		respondError(w, http.StatusBadRequest, "READ_FAILED", err.Error())
		return
	}
	var req companionGrantRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.ClientKind = strings.TrimSpace(req.ClientKind)
	req.SessionLabel = strings.TrimSpace(req.SessionLabel)
	// The one repo-scope rule, shared with consent and the scope editors
	// (CheckRepoScope, GitHub #1032).
	scope, err := CheckRepoScope(req.DefaultRepoScope)
	if err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			fmt.Sprintf("defaultRepoScope must be <= %d bytes", rememberMaxRepoScopeBytes))
		return
	}
	req.DefaultRepoScope = scope
	// GitHub #1109: the same 0 to 3650 bound remember puts on ttl_days.
	if req.RememberDefaultTTLDays < 0 || req.RememberDefaultTTLDays > rememberMaxTTLDays {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			fmt.Sprintf("rememberDefaultTtlDays must be between 0 and %d", rememberMaxTTLDays))
		return
	}

	// Client kind first — cheap check, narrows further validation
	// to known shapes.
	if req.ClientKind == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "clientKind is required")
		return
	}
	// Any pattern-valid kind is accepted (GitHub #86; LLD 21 §D2 "The generic
	// harness contract"): a new harness needs no daemon change. An unlisted
	// kind is classed shell_capable (agentadmin.HarnessClassOf), which claims
	// less, never more. The known list stays for the error text.
	if !companionClientKindRe.MatchString(req.ClientKind) {
		respondError(w, http.StatusBadRequest, "UNKNOWN_CLIENT",
			"clientKind must match "+companionClientKindRe.String()+" (known: "+knownCompanionClientsList()+")")
		return
	}
	if req.AgentAdmin {
		s.companionGrantAgentAdmin(w, r, &req)
		return
	}

	if req.ProjectID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId is required")
		return
	}
	// Companion key minting is a per-project self-service action (moved off
	// the admin gate so it works in Community Edition, which has no admin
	// surface). The caller must be allowed the target project; admin /
	// unscoped keys and auth-off deployments pass. 404 (not 403) so a scoped
	// caller can't probe foreign-project existence — matches the /ui and
	// data-plane scope convention.
	if !requestAllowsProject(r, req.ProjectID) {
		respondError(w, http.StatusNotFound, "PROJECT_NOT_FOUND",
			"project not found: "+req.ProjectID)
		return
	}
	if s.projectRegistry == nil {
		respondError(w, http.StatusServiceUnavailable, "REGISTRY_UNAVAILABLE",
			"project registry not initialised")
		return
	}
	project := s.projectRegistry.GetProject(req.ProjectID)
	if project == nil {
		respondError(w, http.StatusNotFound, "PROJECT_NOT_FOUND",
			"project not found: "+req.ProjectID)
		return
	}

	// skill_admin approves instructions for agents and, with a global skill,
	// for every project's agents: it is the operator's to give, as the REST
	// twin POST /api/v1/skills/{id}/global already is (GitHub #1699).
	if req.SkillAdmin && s.operatorSurfaceAccess(r, SurfaceSkillSetGlobal) != OperatorSurfaceAllowed {
		respondError(w, http.StatusForbidden, "OPERATOR_CAPABILITY_REQUIRED",
			"only an administrator may grant skill_admin: use an admin session or a key listed in admin.allowed_keys, or ask for a key without it")
		return
	}

	// AllowedWorkflows — empty-but-present is rejected (footgun);
	// missing entirely means "no workflow filter, project default
	// applies". Each non-empty entry must resolve in the registry
	// so an operator typo doesn't produce a dead key.
	if err := companiontools.ValidateList(req.AllowedTools); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "allowedTools: "+err.Error())
		return
	}
	if req.AllowedWorkflows != nil {
		if len(req.AllowedWorkflows) == 0 {
			respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
				"allowedWorkflows is empty; omit the field entirely to allow all project workflows")
			return
		}
		seen := make(map[string]bool, len(req.AllowedWorkflows))
		for _, wfID := range req.AllowedWorkflows {
			wfID = strings.TrimSpace(wfID)
			if wfID == "" {
				respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
					"allowedWorkflows contains an empty entry")
				return
			}
			if seen[wfID] {
				respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
					"allowedWorkflows contains duplicate entry: "+wfID)
				return
			}
			seen[wfID] = true
			if s.projectRegistry.GetWorkflow(wfID) == nil {
				respondError(w, http.StatusBadRequest, "UNKNOWN_WORKFLOW",
					"workflow not found in registry: "+wfID)
				return
			}
		}
	}

	if code, msg := validateBrokerGrant(project, &req, s.projectRegistry); code != "" {
		respondError(w, http.StatusBadRequest, code, msg)
		return
	}

	if req.BudgetCapUSD != nil && *req.BudgetCapUSD <= 0 {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"budgetCapUsd must be > 0 when set (omit the field for uncapped)")
		return
	}

	// Generate + persist. apikey.Generate rejects empty/hyphen-
	// problematic IDs, but the registry lookup above already
	// narrowed us to a real project, so this branch is purely
	// defensive.
	secret, err := apikey.Generate(req.ProjectID)
	if err != nil {
		respondError(w, http.StatusBadRequest, "INVALID_PROJECT",
			"project id is not key-compatible: "+err.Error())
		return
	}

	now := time.Now().UTC()
	name := req.SessionLabel
	if name == "" {
		// The DB column is NOT NULL on name; for a companion grant
		// where the operator didn't set a label we fall back to a
		// time-stamped one. Keeps existing list-view rendering
		// consistent without breaking the schema.
		name = "companion-" + req.ClientKind + "-" + now.Format("20060102-150405")
	}

	// LLD 22: memory_write implies memory_read so the caller can
	// always verify a deposit landed via recall(). Honour the
	// implication server-side too (the CLI also enforces it) so
	// future callers that POST directly can't end up in the
	// nonsensical write-without-read state.
	memoryRead := req.MemoryRead || req.MemoryWrite
	// skill_write implies skill_read (a writer must be able to read
	// back what it proposed); skill_admin is independent.
	skillRead := req.SkillRead || req.SkillWrite
	row := &persistence.APIKey{
		ID:                     persistence.GenerateID("akey"),
		ProjectID:              req.ProjectID,
		Name:                   name,
		KeyHash:                apikey.Hash(secret),
		KeyPrefix:              apikey.DisplayPrefix(secret),
		CreatedAt:              now,
		ExpiresAt:              req.ExpiresAt,
		CreatedBy:              callerForAudit(r),
		AllowedWorkflows:       req.AllowedWorkflows,
		BudgetCapUSD:           req.BudgetCapUSD,
		ClientKind:             req.ClientKind,
		SessionLabel:           req.SessionLabel,
		DefaultRepoScope:       req.DefaultRepoScope,
		MemoryRead:             memoryRead,
		MemoryWrite:            req.MemoryWrite,
		SkillRead:              skillRead,
		SkillWrite:             req.SkillWrite,
		SkillAdmin:             req.SkillAdmin,
		DelegateDisabled:       req.DelegateDisabled,
		AllowedTools:           req.AllowedTools,
		RememberDefaultTTLDays: req.RememberDefaultTTLDays,
	}
	if err := s.apiKeyRepo.Create(r.Context(), row); err != nil {
		s.logger.Warn().Err(err).
			Str("project", req.ProjectID).
			Str("client_kind", req.ClientKind).
			Msg("companion grant: db create failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to create companion key")
		return
	}
	if err := s.bindCompanionKey(r, row.ID); err != nil {
		s.logger.Warn().Err(err).Str("project", req.ProjectID).Str("key", row.ID).
			Msg("companion grant: the key could not be tied to the account; revoking it")
		if err := s.apiKeyRepo.Revoke(r.Context(), row.ID); err != nil {
			s.logger.Warn().Err(err).Str("key", row.ID).Msg("companion grant: revoke failed; the key is live and nobody has its secret")
		}
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to create companion key")
		return
	}

	respondJSON(w, http.StatusCreated, companionGrantResponse{
		ID:                     row.ID,
		ProjectID:              row.ProjectID,
		SessionLabel:           row.SessionLabel,
		ClientKind:             row.ClientKind,
		Secret:                 secret,
		KeyPrefix:              row.KeyPrefix,
		AllowedWorkflows:       row.AllowedWorkflows,
		BudgetCapUSD:           row.BudgetCapUSD,
		CreatedAt:              row.CreatedAt,
		ExpiresAt:              row.ExpiresAt,
		MemoryRead:             row.MemoryRead,
		MemoryWrite:            row.MemoryWrite,
		SkillRead:              row.SkillRead,
		SkillWrite:             row.SkillWrite,
		SkillAdmin:             row.SkillAdmin,
		DefaultRepoScope:       row.DefaultRepoScope,
		DelegateDisabled:       row.DelegateDisabled,
		AllowedTools:           row.AllowedTools,
		RememberDefaultTTLDays: row.RememberDefaultTTLDays,
	})
}

// companionKeyEntry is the per-row shape for the list endpoint.
// Mirrors apiKeyListEntry plus the companion-scope echo. Never
// includes the secret or the hash.
type companionKeyEntry struct {
	ID               string   `json:"id"`
	ProjectID        string   `json:"projectId"`
	SessionLabel     string   `json:"sessionLabel,omitempty"`
	ClientKind       string   `json:"clientKind"`
	KeyPrefix        string   `json:"keyPrefix"`
	AllowedWorkflows []string `json:"allowedWorkflows,omitempty"`
	BudgetCapUSD     *float64 `json:"budgetCapUsd,omitempty"`
	// BudgetSpentUSD is the spend the cap counts (keySpend), for a live key
	// whose use the reader may see (CredentialUse);
	// absent when it cannot be read (GitHub #1222).
	BudgetSpentUSD   *float64   `json:"budgetSpentUsd,omitempty"`
	DefaultRepoScope string     `json:"defaultRepoScope,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	LastUsedAt       *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	CreatedBy        string     `json:"createdBy,omitempty"`
	// The key's grants (GitHub #846), so a listing shows what each key may
	// do; a managed instance's owner has no other place to see them.
	MemoryRead       bool `json:"memoryRead"`
	MemoryWrite      bool `json:"memoryWrite"`
	SkillRead        bool `json:"skillRead"`
	SkillWrite       bool `json:"skillWrite"`
	SkillAdmin       bool `json:"skillAdmin"`
	DelegateDisabled bool `json:"delegateDisabled"`
	// MayManage: the reader may revoke this key and change its cap (GitHub #1714).
	MayManage bool `json:"mayManage"`
}

type companionKeyListResponse struct {
	Keys []companionKeyEntry `json:"keys"`
}

// CompanionKeysList handles GET /api/v1/companion/keys.
// Required query param: projectId. Returns every companion-scoped
// key for the project (including revoked rows) newest-first.
//
// The existing `vornikctl key revoke` flow handles revocation
// uniformly across all api_keys rows — no companion-specific
// revoke endpoint needed.
func (s *Server) CompanionKeysList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use GET")
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := strings.TrimSpace(r.URL.Query().Get("projectId"))
	if projectID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"projectId query parameter is required")
		return
	}
	// Per-project scope gate (moved off the admin gate — see CompanionGrant).
	if !requestAllowsProject(r, projectID) {
		respondError(w, http.StatusNotFound, "PROJECT_NOT_FOUND",
			"project not found: "+projectID)
		return
	}
	keys, err := s.apiKeyRepo.ListCompanionByProject(r.Context(), projectID)
	if err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).
			Msg("companion list: db query failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to list companion keys")
		return
	}

	use := s.credentialUse(r) // what a key spent is its holder's and the administrators' (#1407)
	out := make([]companionKeyEntry, 0, len(keys))
	for _, k := range keys {
		if k == nil {
			continue
		}
		out = append(out, companionKeyEntry{
			ID:               k.ID,
			ProjectID:        k.ProjectID,
			SessionLabel:     k.SessionLabel,
			ClientKind:       k.ClientKind,
			KeyPrefix:        k.KeyPrefix,
			AllowedWorkflows: k.AllowedWorkflows,
			BudgetCapUSD:     k.BudgetCapUSD,
			DefaultRepoScope: k.DefaultRepoScope,
			CreatedAt:        k.CreatedAt,
			LastUsedAt:       k.LastUsedAt,
			ExpiresAt:        k.ExpiresAt,
			RevokedAt:        k.RevokedAt,
			CreatedBy:        k.CreatedBy,
			MemoryRead:       k.MemoryRead,
			MemoryWrite:      k.MemoryWrite,
			SkillRead:        k.SkillRead,
			SkillWrite:       k.SkillWrite,
			SkillAdmin:       k.SkillAdmin,
			DelegateDisabled: k.DelegateDisabled,
			MayManage:        mayManageKey(r, k, use),
		})
		if k.RevokedAt == nil && use.Sees(k.ID) {
			out[len(out)-1].BudgetSpentUSD = s.keySpendView(r.Context(), k)
		}
	}
	respondJSON(w, http.StatusOK, companionKeyListResponse{Keys: out})
}

// validateBrokerGrant applies the broker design's grant-time rules (§8):
// every key on a broker project is broker-only, and broker workflows run in
// broker projects only. Returns ("", "") when the grant may proceed.
func validateBrokerGrant(project *registry.Project, req *companionGrantRequest, reg *registry.Registry) (string, string) {
	if req.DelegateDisabled && req.AllowedWorkflows != nil {
		return "VALIDATION_ERROR", "delegateDisabled and allowedWorkflows contradict each other; a no-delegate key runs no workflow"
	}
	if project.Broker {
		if req.MemoryRead || req.MemoryWrite || req.SkillRead || req.SkillWrite || req.SkillAdmin {
			return "BROKER_PROJECT", "project " + project.ID + " is a broker project: its keys get no memory and no skill access (grant memory on a separate memory project)"
		}
		if req.DelegateDisabled {
			return "BROKER_PROJECT", "project " + project.ID + " is a broker project: a key there exists to delegate broker workflows; --no-delegate would make it useless"
		}
		for _, wfID := range req.AllowedWorkflows {
			if wf := reg.GetWorkflow(strings.TrimSpace(wfID)); wf != nil && wf.Broker == nil {
				return "BROKER_PROJECT", "project " + project.ID + " is a broker project: workflow " + wfID + " is not a broker workflow"
			}
		}
		return "", ""
	}
	for _, wfID := range req.AllowedWorkflows {
		if wf := reg.GetWorkflow(strings.TrimSpace(wfID)); wf != nil && wf.Broker != nil {
			return "BROKER_WORKFLOW", "workflow " + wfID + " is a broker workflow and runs only in a broker project; project " + project.ID + " is not one"
		}
	}
	return "", ""
}
