package api

// POST /api/v1/setup/connect-apps turns on app sign-in (companion.oauth) from
// the setup page (GitHub #1164; installation-onboarding-guide-design.md,
// Amendment 2026-12-23).

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/featuredoctor"
)

// setupAppsBudgetMax bounds the budget the page can give a connected app.
const setupAppsBudgetMax = 10000

type setupConnectAppsRequest struct {
	PublicURL string `json:"public_url"`
	// The rest is read on Enterprise only, where a person's first connection
	// mints a key from companion.oauth.member_default.
	ProjectID string `json:"project_id"`
	Remember  bool   `json:"remember"`
	StartWork bool   `json:"start_work"`
	BudgetUSD int    `json:"budget_usd"`
}

// SetupConnectApps handles POST /api/v1/setup/connect-apps. The answer names
// the address an app is given; the surface is live after the restart.
func (s *Server) SetupConnectApps(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}
	if s.setupConfigPath == "" {
		respondError(w, http.StatusServiceUnavailable, "SETUP_NOT_CONFIGURED", "setup config writer not wired")
		return
	}
	var req setupConnectAppsRequest
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "BAD_BODY", "invalid JSON body")
		return
	}
	if on, _ := s.companionOAuthState(); on {
		respondError(w, http.StatusConflict, "APPS_ALREADY_ON", "app sign-in is already on; change it under companion.oauth in config.yaml")
		return
	}
	origin, msg := publicAppsOrigin(req.PublicURL)
	if msg != "" {
		respondError(w, http.StatusBadRequest, "PUBLIC_URL_INVALID", msg)
		return
	}
	patches := []configPatch{{"companion.oauth.enabled", true}, {"companion.oauth.public_url", origin}}
	saved, err := savedMemberEntries(s.setupConfigPath)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "CONFIG_READ", "config read failed: "+err.Error()+" (config unchanged)")
		return
	}
	// An entry someone wrote by hand keeps its rights: this step turns the
	// surface on over it and never edits it (review 5331 F2).
	if s.oauthMembers != nil && saved.Default == nil {
		if saved.lists(req.ProjectID) {
			respondError(w, http.StatusBadRequest, "PROJECT_LISTED", "this project already has an entry under companion.oauth.member_projects; choose another, or set member_default in config.yaml")
			return
		}
		member, code, msg := s.setupMemberDefault(req)
		if msg != "" {
			respondError(w, http.StatusBadRequest, code, msg)
			return
		}
		patches = append(patches, member...)
	}
	if err := patchSetupConfig(r.Context(), s.setupConfigPath, patches); err != nil {
		respondSetupWriteError(w, err)
		return
	}
	s.setupSaved.Store(true) // applies at the next start (GitHub #1184)
	s.logger.Info().Str("public_url", origin).Str("project_id", req.ProjectID).Bool("start_work", req.StartWork).
		Msg("setup: app sign-in turned on; it applies at the next start")
	respondJSON(w, http.StatusOK, map[string]any{
		"committed": true, "restart_required": true, "connector_url": origin + companionMCPPath,
	})
}

// CompanionOAuthAccounts reports whether people connect apps with their own
// account (Enterprise) rather than by pasting a companion key.
func (s *Server) CompanionOAuthAccounts() bool { return s.oauthMembers != nil }

// memberEntries is what config.yaml says now about who may connect an app.
type memberEntries struct {
	Default  *yaml.Node `yaml:"member_default"`
	Projects []struct {
		Project string `yaml:"project"`
	} `yaml:"member_projects"`
}

func (m memberEntries) lists(project string) bool {
	for _, e := range m.Projects {
		if strings.TrimSpace(e.Project) == strings.TrimSpace(project) {
			return true
		}
	}
	return false
}

func savedMemberEntries(configPath string) (memberEntries, error) {
	var saved struct {
		Companion struct {
			OAuth memberEntries `yaml:"oauth"`
		} `yaml:"companion"`
	}
	content, err := os.ReadFile(configPath)
	if err == nil {
		err = yaml.Unmarshal(content, &saved)
	}
	return saved.Companion.OAuth, err
}

// publicAppsOrigin is the https origin apps reach, or why raw is not one.
func publicAppsOrigin(raw string) (origin, problem string) {
	origin = strings.TrimRight(strings.TrimSpace(raw), "/")
	if check := featuredoctor.CheckMCPOAuthPublicURL(origin); !check.OK {
		return "", "apps need a public https address: " + strings.ReplaceAll(check.Detail, "companion.oauth.public_url", "the address")
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "the address must be https:// and a host, with an optional port and nothing after it"
	}
	return origin, ""
}

// setupMemberDefault is what a person's app may do: recall, optionally
// remember, and start work only when asked for, and then always with a budget
// (a budget of 0 would mean none).
func (s *Server) setupMemberDefault(req setupConnectAppsRequest) (patches []configPatch, code, problem string) {
	id := strings.TrimSpace(req.ProjectID)
	if id == "" || s.projectRegistry == nil {
		return nil, "PROJECT_REQUIRED", "choose the project apps connect to"
	}
	project := s.projectRegistry.GetProject(id)
	if project == nil {
		return nil, "PROJECT_UNKNOWN", "project_id is not loaded in the project registry"
	}
	workflows, budget := []string{}, 0
	if req.StartWork {
		if req.BudgetUSD < 1 || req.BudgetUSD > setupAppsBudgetMax {
			return nil, "BUDGET_REQUIRED", "an app that starts work needs a budget from 1 to 10000 USD"
		}
		workflows, budget = s.projectRegistry.WorkflowsUsedBy(project), req.BudgetUSD
		if len(workflows) == 0 {
			return nil, "NO_WORKFLOWS", "this project has no workflow an app could start"
		}
	}
	const md = "companion.oauth.member_default."
	return []configPatch{
		{md + "project", id}, {md + "workflows", workflows}, {md + "budget_usd", budget},
		{md + "memory_read", true}, {md + "memory_write", req.Remember},
	}, "", ""
}
