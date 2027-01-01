package ui

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/svcunit"
)

// SetupPageData is the server-rendered payload for /ui/setup.
type SetupPageData struct {
	Title                string
	CurrentPage          string
	Status               onboarding.Status
	ChatConfigured       bool
	MemoryConfigured     bool
	DispatcherConfigured bool
	// DispatcherProjectID backs the final say-hello step's deep link into
	// the dispatcher project's chat once the dispatcher is pinned.
	DispatcherProjectID string
	ProjectOptions      []SetupProjectOption
	// ChatSaved: an unfinished setup saved the model, and the daemon has not
	// restarted with it yet. The steps after it are open (GitHub #1354).
	ChatSaved bool
	// Resumed: the model fields hold what was entered in an unfinished setup.
	Resumed bool
	// Prefill carries the current chat config so completed setup stays
	// editable without exposing env-placeholder secrets.
	Prefill       onboarding.ChatConfigProposal
	MemoryPrefill onboarding.MemoryConfigProposal
	// UseCases backs step 2, "Choose what it is for" (#758 W2).
	UseCases []SetupUseCase
	// RestartCommand and LogsCommand name the unit this daemon runs
	// under, for the page's shell fallback (GitHub #1162).
	RestartCommand string
	LogsCommand    string
	// The "Connect AI apps" step (GitHub #1164): the address apps reach, the
	// connector address once app sign-in is on, and whether people sign in
	// with their own account (Enterprise) or approve with a companion key.
	AppsPublicURL    string
	AppsConnectorURL string
	AppsAccounts     bool
	// AppsEntrySet: config.yaml already says what an app may do; the step
	// keeps it.
	AppsEntrySet bool
}

type SetupProjectOption struct {
	ID          string
	DisplayName string
}

// Setup renders the installation onboarding landing page.
func (s *Server) Setup(w http.ResponseWriter, r *http.Request) {
	// GitHub #560 (M1b B2b): setup is the provisioner's in managed hosting,
	// so the instance owner (tenant_admin) is refused like a user.
	if role := api.SessionRoleFromContext(r.Context()); role == auth.RoleUser || role == auth.RoleTenantAdmin {
		if role == auth.RoleTenantAdmin {
			s.logger.Info().Str("surface", "ui_setup").Str("outcome", "refused").Str("path", r.URL.Path).
				Msg("operator surface: tenant_admin refused")
		}
		http.Error(w, "admin scope required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	status := s.setupStatus(r)
	data := SetupPageData{
		Title:         "Set up Vornik",
		CurrentPage:   "setup",
		Status:        status,
		Prefill:       s.setupPrefill(r),
		MemoryPrefill: s.setupMemoryPrefill(),
	}
	data.ChatConfigured, data.MemoryConfigured, data.DispatcherConfigured = s.setupStepState()
	s.resumeSetup(r, &data)
	if cfg := s.onboardingDetector.Config; cfg != nil {
		data.DispatcherProjectID = s.sayHelloProjectID(strings.TrimSpace(cfg.Telegram.DispatcherProjectID))
		if base := strings.TrimRight(strings.TrimSpace(cfg.Server.PublicBaseURL), "/"); strings.HasPrefix(base, "https://") {
			data.AppsPublicURL = base
		}
		data.AppsEntrySet = cfg.Companion.OAuth.MemberDefault != nil
		if o := cfg.Companion.OAuth; o.Enabled {
			data.AppsConnectorURL = strings.TrimRight(strings.TrimSpace(o.PublicURL), "/") + "/api/v1/mcp/companion"
		}
	}
	data.AppsAccounts = s.oauthAccounts != nil && s.oauthAccounts()
	cmds := detectUnit() // GitHub #1162: the unit this daemon runs under
	data.RestartCommand, data.LogsCommand = cmds.Restart, cmds.Logs
	data.ProjectOptions = s.setupProjectOptions()
	data.UseCases = s.setupUseCases(data.DispatcherProjectID)
	s.render(w, "setup.html", data)
}

// detectUnit reads the systemd unit this process runs under (GitHub #1162).
// A package variable so tests pin it: the unit a test process runs under is
// the host's (a user session here, a CI runner's service there), and a page
// test must not depend on it (main_test.go).
var detectUnit = svcunit.Detect

// setupStatus resolves the installation's onboarding state. When the
// detector's Sessions repo is nil or returns an error, Detect falls back
// to a conservative heuristic based on config fields. When Config is nil
// (should not happen in production — container_http.go always wires it),
// Detect reports FreshInstall=true with reason "config unavailable".
func (s *Server) setupStatus(r *http.Request) onboarding.Status {
	return s.onboardingDetector.Detect(r.Context())
}

// processStart tells a model that was saved for the next start from one that a
// start has already passed over, because somebody took it out of the config.
var processStart = time.Now()

// resumeSetup fills the form from the setup this operator has not finished
// (GitHub #1354), where the running config does not already have the answer.
// The session never holds a key (GitHub #1232), so that is entered again.
func (s *Server) resumeSetup(r *http.Request, data *SetupPageData) {
	if s.onboardingDetector.Sessions == nil {
		return
	}
	sess, err := onboarding.OpenSession(r.Context(), s.onboardingDetector.Sessions, api.SetupOwner(r, s.singleTenantOperatorID))
	if err != nil {
		s.logger.Warn().Err(err).Msg("setup: the unfinished setup could not be read; the form starts empty")
		return
	}
	if sess == nil {
		return
	}
	data.ChatSaved = !data.ChatConfigured && sess.CurrentStep == onboarding.StepChatSaved && sess.UpdatedAt.After(processStart)
	// The row keeps the last proposal, of the model step or the memory step.
	var chat onboarding.ChatConfigProposal
	if json.Unmarshal(sess.ProposedConfig, &chat) == nil && chat.Endpoint != "" && !data.ChatConfigured {
		// A key found on this machine belongs to the address it came with.
		if chat.Endpoint == data.Prefill.Endpoint {
			chat.APIKey = data.Prefill.APIKey
		}
		data.Prefill, data.Resumed = chat, true
	}
	var mem onboarding.MemoryConfigProposal
	if json.Unmarshal(sess.ProposedConfig, &mem) == nil && (mem.EmbeddingEndpoint != "" || mem.KeywordOnly) && !data.MemoryPrefill.Enabled {
		if mem.EmbeddingEndpoint == data.MemoryPrefill.EmbeddingEndpoint {
			mem.EmbeddingAPIKey = data.MemoryPrefill.EmbeddingAPIKey
		}
		data.MemoryPrefill = mem
	}
}

// setupPrefill loads current chat config so the form can be edited after a
// completed setup. Env-placeholder secrets are intentionally left blank.
func (s *Server) setupPrefill(_ *http.Request) onboarding.ChatConfigProposal {
	cfg := s.onboardingDetector.Config
	if cfg == nil {
		return onboarding.ChatConfigProposal{}
	}
	apiKey := strings.TrimSpace(cfg.Chat.APIKey)
	if strings.HasPrefix(apiKey, "${") {
		apiKey = ""
	}
	return onboarding.ChatConfigProposal{
		Endpoint: strings.TrimSpace(cfg.Chat.Endpoint),
		APIKey:   apiKey,
		Model:    strings.TrimSpace(cfg.Chat.Model),
	}
}

func (s *Server) setupMemoryPrefill() onboarding.MemoryConfigProposal {
	cfg := s.onboardingDetector.Config
	if cfg == nil {
		return onboarding.MemoryConfigProposal{}
	}
	apiKey := strings.TrimSpace(cfg.Memory.EmbeddingAPIKey)
	if strings.HasPrefix(apiKey, "${") {
		apiKey = ""
	}
	return onboarding.MemoryConfigProposal{
		Enabled:            cfg.Memory.Enabled,
		EmbeddingProvider:  strings.TrimSpace(cfg.Memory.EmbeddingProvider),
		EmbeddingEndpoint:  strings.TrimSpace(cfg.Memory.EmbeddingEndpoint),
		EmbeddingAPIKey:    apiKey,
		EmbeddingModel:     strings.TrimSpace(cfg.Memory.EmbeddingModel),
		BedrockRegion:      strings.TrimSpace(cfg.Memory.Bedrock.Region),
		EmbeddingDimension: cfg.Memory.EmbeddingDimension,
	}
}

// setupStepState derives the per-step completion flags the template gates
// on. The dispatcher step (and the create-project CTA) deliberately unlock
// on chatConfigured ALONE: memory is optional — SetupMemoryCommit supports
// committing enabled=false, and the server-side SetupDispatcherCommit never
// required memory either. The old UI-only chat+memory gate permanently
// dead-ended chat-only installs after the restart (regression test:
// TestSetupPage_MemoryOptOutStillUnlocksDispatcher). memoryConfigured is
// still reported so the memory step can show Completed vs Optional.
func (s *Server) setupStepState() (chatConfigured, memoryConfigured, dispatcherConfigured bool) {
	cfg := s.onboardingDetector.Config
	if cfg == nil {
		return false, false, false
	}
	// Family-aware chat readiness (router/CLI carry no top-level
	// endpoint/model/key) lives on config.ChatConfig so this and the
	// onboarding detector share one definition (2026-07-04).
	chatConfigured = cfg.Chat.Enabled && cfg.Chat.ProviderConfigured()
	memoryConfigured = cfg.Memory.Enabled &&
		strings.TrimSpace(cfg.Memory.EmbeddingModel) != "" &&
		strings.TrimSpace(cfg.Memory.EmbeddingEndpoint) != ""
	dispatcherConfigured = strings.TrimSpace(cfg.Telegram.DispatcherProjectID) != ""
	return chatConfigured, memoryConfigured, dispatcherConfigured
}

// sayHelloProjectIDPattern is deliberately tighter than what the registry
// accepts: alphanumeric start, then alphanumerics, dot, dash, underscore.
// It exists so a hand-edited telegram.dispatcher_project_id can never put
// HTML/URL metacharacters into the Step-5 href — defense-in-depth on top
// of html/template's contextual escaping (review-20260701-12e3.md).
var sayHelloProjectIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// sayHelloProjectID returns id only when it is shaped like a project ID
// and is currently loaded in the registry. Anything else returns "" so the
// Step-5 say-hello section renders its Waiting fallback instead of a chat
// link that would 404 (deleted or typo'd dispatcher project).
func (s *Server) sayHelloProjectID(id string) string {
	if id == "" || !sayHelloProjectIDPattern.MatchString(id) {
		return ""
	}
	if s.projectReg == nil || s.projectReg.GetProject(id) == nil {
		return ""
	}
	return id
}

func (s *Server) setupProjectOptions() []SetupProjectOption {
	if s.projectReg == nil {
		return nil
	}
	projects := s.projectReg.ListProjects()
	out := make([]SetupProjectOption, 0, len(projects))
	for _, p := range projects {
		if p == nil {
			continue
		}
		out = append(out, SetupProjectOption{ID: p.ID, DisplayName: p.DisplayName})
	}
	return out
}
