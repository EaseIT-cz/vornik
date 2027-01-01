package api

// GET /api/v1/setup/health: can the running daemon answer a first question?
// The setup page opens "Say hello" on it (GitHub #1184;
// installation-onboarding-guide-design.md, Amendment 2026-12-23).

import (
	"context"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// setupHealthCheck is one line of the answer. Detail says what to do, in fixed
// words: never a key, a host or an upstream's error text.
type setupHealthCheck struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// SetupHealth handles GET /api/v1/setup/health. It reads the running config,
// not the saved one, and makes at most one chat call and one embedding
// call.
func (s *Server) SetupHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use GET")
		return
	}
	if s.config == nil {
		respondError(w, http.StatusServiceUnavailable, "SETUP_NOT_CONFIGURED", "setup health not wired")
		return
	}
	checks := []setupHealthCheck{
		s.setupDaemonHealth(r.Context()),
		check1184("applied", "Saved settings are in use", !s.setupSaved.Load(), "Settings were saved after Vornik started. Restart Vornik to use them."),
		check1184("model", "The model answers", s.setupModelAnswers(r.Context()), "The model did not answer. Check step 1 with Test connection."),
	}
	if s.config.Memory.Enabled {
		checks = append(checks, s.setupMemoryHealth(r.Context()))
	}
	checks = append(checks, check1184("assistant", "An assistant is chosen", s.setupAssistantLoaded(), "Choose what Vornik is for in step 2."))

	ready := true
	for _, c := range checks {
		ready = ready && c.OK
	}
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, map[string]any{"ready": ready, "checks": checks})
}

// check1184 keeps the detail only on a check that failed.
func check1184(name, label string, ok bool, detail string) setupHealthCheck {
	if ok {
		detail = ""
	}
	return setupHealthCheck{Name: name, Label: label, OK: ok, Detail: detail}
}

func (s *Server) setupDaemonHealth(ctx context.Context) setupHealthCheck {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, failures := s.runReadinessChecks(ctx, false)
	names := make([]string, 0, len(failures))
	for _, f := range failures {
		names = append(names, f.Name)
	}
	if len(failures) > 0 {
		s.logger.Warn().Interface("failures", failures).Msg("setup health: readiness check failed")
	}
	ok := len(failures) == 0 && !s.draining.Load() && !s.held.Load()
	detail := "Vornik is not ready yet."
	if len(names) > 0 {
		detail = "Vornik reports a problem with: " + strings.Join(names, ", ") + "."
	}
	return check1184("daemon", "Vornik is running", ok, detail)
}

// setupModelAnswers probes an HTTP provider with the running settings. The
// router and the CLI providers have no single endpoint to probe; the
// chat_provider readiness check covers their reach.
func (s *Server) setupModelAnswers(ctx context.Context) bool {
	c := s.config.Chat
	if !c.Enabled || !c.ProviderConfigured() {
		return false
	}
	if !httpChatProvider(c) || s.setupValidator == nil {
		return true
	}
	return s.setupValidator.Validate(ctx, onboarding.ChatConfigProposal{Endpoint: c.Endpoint, APIKey: c.APIKey, Model: c.Model}).PingOK
}

// httpChatProvider names the exceptions, as ChatConfig.ProviderConfigured
// does, so a provider added later is probed, not passed (review 5c0f F1).
func httpChatProvider(c config.ChatConfig) bool {
	switch strings.TrimSpace(c.Provider) {
	case "router", "claude-cli", "codex-cli":
		return false
	}
	return true
}

func (s *Server) setupMemoryHealth(ctx context.Context) setupHealthCheck {
	ok := check1184("memory", "Memory works", true, "")
	m := s.config.Memory
	bedrock := strings.EqualFold(strings.TrimSpace(m.EmbeddingProvider), "bedrock")
	if !bedrock && strings.TrimSpace(m.EmbeddingEndpoint) == "" {
		return ok // keyword search only (GitHub #940)
	}
	if s.setupMemoryValidator == nil {
		return ok
	}
	problem := setupMemoryProblem(s.setupMemoryValidator.Validate(ctx, onboarding.MemoryConfigProposal{
		Enabled: true, EmbeddingProvider: m.EmbeddingProvider, EmbeddingEndpoint: m.EmbeddingEndpoint,
		EmbeddingAPIKey: m.EmbeddingAPIKey, EmbeddingModel: m.EmbeddingModel,
		BedrockRegion: m.Bedrock.Region, EmbeddingDimension: m.EmbeddingDimension,
		Shortening: m.EmbeddingShorten, // what runs, not what a save could do
	}))
	return check1184("memory", "Memory works", problem == "", problem)
}

// setupMemoryProblem says what is wrong with the embedding setup, "" when
// nothing is. A width that does not fit is not a silent service (#1191).
func setupMemoryProblem(res onboarding.MemoryValidationResult) string {
	for _, f := range res.Failures {
		if f.Name == onboarding.FailureEmbeddingWidth {
			return f.Message + ". " + f.Remediation
		}
	}
	if res.EmbeddingOK {
		return ""
	}
	return "The embedding service did not answer. Check it in Long-term memory with Test embedding."
}

func (s *Server) setupAssistantLoaded() bool {
	id := strings.TrimSpace(s.config.Telegram.DispatcherProjectID)
	return id != "" && (s.projectRegistry == nil || s.projectRegistry.GetProject(id) != nil)
}
