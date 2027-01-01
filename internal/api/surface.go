package api

import (
	"net/http"

	"vornik.io/vornik/internal/auth"
)

// Surface names one operator-surface gate site, so managed hosting's instance
// owner (tenant_admin) can be granted it by name (GitHub #560;
// 18-security-and-tenancy.md, "Amendment 2026-10-28 (#560, slice M1b)", B2
// and B3). The constants are a closed set: every surface-taking gate passes
// one, the completeness test pins that each is used, and tenantAdminSurfaces
// grants a closed subset. A surface not granted is refused to tenant_admin.
type Surface string

// The operator surfaces (B3), one per gate site.
const (
	SurfaceWizardConverse       Surface = "wizard_converse"
	SurfaceWizard               Surface = "wizard"
	SurfaceMCPOAuthConnect      Surface = "mcp_oauth_connect"
	SurfaceOperatorAudit        Surface = "operator_audit"
	SurfaceConfigReload         Surface = "config_reload"
	SurfaceConfigReloadStatus   Surface = "config_reload_status"
	SurfaceSetupStatus          Surface = "setup_status"
	SurfaceSetupModels          Surface = "setup_models"
	SurfaceSetupDispatcher      Surface = "setup_dispatcher"
	SurfaceSetupSession         Surface = "setup_session"
	SurfaceSetupSessionRouter   Surface = "setup_session_router"
	SurfaceSetupManaged         Surface = "setup_managed"
	SurfaceSetupApply           Surface = "setup_apply"        // GitHub #758; not granted
	SurfaceSetupHealth          Surface = "setup_health"       // GitHub #1184; not granted
	SurfaceSetupConnectApps     Surface = "setup_connect_apps" // GitHub #1164; not granted
	SurfaceConfigAssist         Surface = "config_assist"
	SurfaceConfigShow           Surface = "config_show"
	SurfaceInstinctRetireGlobal Surface = "instinct_retire_global"
	SurfaceMemoryFirewall       Surface = "memory_firewall"
	SurfaceOperatorAccounts     Surface = "operator_accounts"
	SurfaceOperatorLinks        Surface = "operator_links"
	SurfaceOperatorProposals    Surface = "operator_proposals"
	SurfaceOperators            Surface = "operators"
	SurfaceSkillSetGlobal       Surface = "skill_set_global"
	// GitHub #503: the last three admin-only routes that had their own gate
	// (requireAdminClassGate) now pass the one decision. None is granted to
	// tenant_admin.
	SurfaceConfigJournal Surface = "config_journal"
	SurfaceInflight      Surface = "inflight"
	SurfaceAgentGrant    Surface = "agent_grant"
	// SurfaceAccountTransitions is the account-transition recovery door
	// (design 22 §22.2.16b, GitHub #669 item 3). Not granted to tenant_admin.
	SurfaceAccountTransitions Surface = "account_transitions"
	// SurfaceOperatorCredentials is the console's credentials page
	// (/ui/credentials, GitHub #623; deliberately outside /ui/admin, which admin.Middleware reserves for admins): the operator, or a managed
	// instance's owner with no shell, enters the values that
	// un-namespaced secret:// references resolve to. Its gate is in the UI
	// package (api.OperatorSurfaceAccessFor).
	SurfaceOperatorCredentials Surface = "operator_credentials"
	// SurfaceProjectKeys is the console's per-project keys page mutations
	// (/ui/projects/{id}/keys POST: create, rotate, revoke, push toggles;
	// GitHub #754, 18-security-and-tenancy.md "Amendment 2026-11-14
	// (#754)"): the managed instance's owner, who has no shell, mints and
	// revokes their own project keys. Its gate is in the UI package.
	SurfaceProjectKeys Surface = "project_keys"
	// SurfaceMCPToolGrant is the project page that grants an MCP server's
	// tools to a project's roles and applies it in one step (GitHub #780,
	// control-plane hub design amendment 2026-11-15). Granted to the owner
	// while managed mode serves one customer, as SurfaceProjectKeys; Stage T
	// (multi-tenant) must revisit it.
	SurfaceMCPToolGrant Surface = "mcp_tool_grant"
	// SurfaceOperatorConsoleRead is the operator console's observation pages
	// read by the instance owner (/ui/admin/*, GET and HEAD; GitHub #787,
	// 18-security-and-tenancy.md amendment 2026-11-15). The decision is
	// OwnerConsoleRead.
	SurfaceOperatorConsoleRead Surface = "operator_console_read"
	// SurfaceModelProvider is the owner's model-provider page
	// (/ui/model-provider, managed instances only; GitHub #794,
	// 18-security-and-tenancy.md amendment 2026-11-16). Its gate is in the
	// UI package.
	SurfaceModelProvider Surface = "model_provider"
	// SurfaceApproverNotices is the console inbox's dismiss of a failed
	// apply and acknowledgement of a withheld-tools notice (GitHub #806,
	// agent-administered design part 22 §22.2.16d). It hides a card and
	// applies nothing. Its gate is in the UI package.
	SurfaceApproverNotices Surface = "approver_notices"
	// SurfaceGitHubApp is the console's GitHub page: create, see and forget
	// the instance's GitHub App (GitHub #802).
	SurfaceGitHubApp Surface = "github_app"
	// SurfaceProjectTemplates and SurfaceProjectFromTemplate are the template
	// gallery's list and create routes, which the setup guide's step 2 calls.
	// Templates are a Community feature, so these are operator surfaces in
	// both editions, not the Enterprise admin suite (GitHub #815). Neither is
	// granted to tenant_admin, like the setup surfaces.
	SurfaceProjectTemplates    Surface = "project_templates"
	SurfaceProjectFromTemplate Surface = "project_from_template"
	// SurfaceMCPServers, SurfaceMemoryCacheStats, SurfaceMemoryBackfillTitles
	// and SurfaceProjectDoctor are Community features that sat on the
	// Enterprise admin gate (GitHub #816). None is granted to tenant_admin.
	SurfaceMCPServers           Surface = "mcp_servers"
	SurfaceMemoryCacheStats     Surface = "memory_cache_stats"
	SurfaceMemoryBackfillTitles Surface = "memory_backfill_titles"
	SurfaceProjectDoctor        Surface = "project_doctor"
	// SurfaceMissions is every missions route (GitHub #1230): a mission starts
	// tasks nobody approves one by one. Not granted to tenant_admin.
	SurfaceMissions Surface = "missions"
	// SurfaceProjectLifecycle is archiving, restoring and deleting a project,
	// on the console and over REST (GitHub #1437,
	// 18-security-and-tenancy.md amendment 2026-12-26).
	SurfaceProjectLifecycle Surface = "project_lifecycle"
	// SurfaceProjectBrief is saving a project's brief and starting the setup
	// wizard that reads it (GitHub #1437, same amendment). Its gate is in the
	// UI package.
	SurfaceProjectBrief Surface = "project_brief"
	// SurfaceClusterStatus is GET /api/v1/cluster: the nodes with their
	// addresses (GitHub #1549). Not granted to tenant_admin.
	SurfaceClusterStatus Surface = "cluster_status"
)

// tenantAdminSurfaces is the closed allowlist of B3: granted surfaces only.
var tenantAdminSurfaces = map[Surface]bool{
	SurfaceWizardConverse:  true,
	SurfaceWizard:          true,
	SurfaceMCPOAuthConnect: true,
	SurfaceOperatorAudit:   true,
	// GitHub #623: valid while managed mode is single-customer
	// (tenant_admin = the instance's owner); a multi-tenant instance
	// (multi-tenancy design, Stage T) must revisit it.
	SurfaceOperatorCredentials: true,
	// GitHub #754: valid while managed mode is single-customer, as #623
	// above (the owner's ["*"] is that customer's projects); a multi-tenant
	// instance (Stage T) must revisit it.
	SurfaceProjectKeys: true,
	// GitHub #780: the owner grants MCP tools to their projects' roles.
	SurfaceMCPToolGrant: true,
	// GitHub #787: the owner reads the operator console's observation pages,
	// GET and HEAD only (OwnerConsoleRead). Valid while managed mode is
	// single-customer: the pages are instance-wide; a multi-tenant instance
	// (Stage T) must revisit it.
	SurfaceOperatorConsoleRead: true,
	// GitHub #794: the owner connects their own model provider. Valid while
	// managed mode is single-customer (tenant_admin is the instance's owner,
	// and the instance's model is theirs to choose); a multi-tenant instance
	// (Stage T) must revisit it.
	SurfaceModelProvider: true,
	// GitHub #806: the owner clears their own inbox's informational cards
	// (failed applies, withheld-tools notices); nothing is applied. Valid
	// while managed mode is single-customer, as #623; Stage T must revisit.
	SurfaceApproverNotices: true,
	// GitHub #802: the owner creates the instance's GitHub App. Valid while
	// managed mode is single-customer (the instance and its App are the
	// owner's); Stage T must revisit.
	SurfaceGitHubApp: true,
	// GitHub #1437: the owner archives and deletes their own projects, and
	// says what they are for. Valid while managed mode is single-customer, as
	// #754; Stage T must revisit.
	SurfaceProjectLifecycle: true,
	SurfaceProjectBrief:     true,
}

// TenantAdminMay reports whether a tenant_admin session may use surface.
func TenantAdminMay(surface Surface) bool { return tenantAdminSurfaces[surface] }

// logTenantAdminDecision records each operator-surface decision made for a
// tenant_admin session, so the allowlist's behaviour is observable (B2c).
func (s *Server) logTenantAdminDecision(r *http.Request, surface Surface, allowed bool) {
	if s == nil || SessionRoleFromContext(r.Context()) != auth.RoleTenantAdmin {
		return
	}
	outcome := "refused"
	if allowed {
		outcome = "allowed"
	}
	s.logger.Info().Str("surface", string(surface)).Str("outcome", outcome).Str("path", r.URL.Path).
		Msg("operator surface: tenant_admin " + outcome)
}
