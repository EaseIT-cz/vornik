package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

type health1184 struct {
	Ready  bool               `json:"ready"`
	Checks []setupHealthCheck `json:"checks"`
}

// GitHub #1184 (found at production, operator, first setup 2026-12-19): "Say
// hello" opened a chat that could not work yet. Each check alone closes it.
func TestSetupHealth1184_EachCheckAloneClosesHello(t *testing.T) {
	const secret = "sk-1184 at db.internal"
	for name, c := range map[string]struct {
		change func(*Server)
		failed string
	}{
		"healthy": {func(*Server) {}, ""},
		"a readiness check fails": {func(s *Server) {
			s.readinessChecks = []ReadinessCheck{{Name: "chat_provider", Check: func(context.Context) error { return errors.New(secret) }}}
		}, "daemon"},
		"draining":                   {func(s *Server) { s.draining.Store(true) }, "daemon"},
		"held":                       {func(s *Server) { s.held.Store(true) }, "daemon"},
		"a save waits for a restart": {func(s *Server) { s.setupSaved.Store(true) }, "applied"},
		"no model":                   {func(s *Server) { s.config.Chat = config.ChatConfig{} }, "model"},
		"the model does not answer":  {func(s *Server) { s.setupValidator = stubValidator{} }, "model"},
		"a router has no one probe":  {func(s *Server) { s.config.Chat.Provider = "router"; s.setupValidator = stubValidator{} }, ""},
		"embedding does not answer":  {func(s *Server) { s.setupMemoryValidator = stubMemoryValidator{} }, "memory"},
		"bedrock does not answer": {func(s *Server) {
			s.config.Memory.EmbeddingEndpoint = ""
			s.config.Memory.EmbeddingProvider = "bedrock"
			s.setupMemoryValidator = stubMemoryValidator{}
		}, "memory"},
		"keyword-only memory": {func(s *Server) {
			s.config.Memory.EmbeddingEndpoint = ""
			s.setupMemoryValidator = stubMemoryValidator{}
		}, ""},
		"memory off":   {func(s *Server) { s.config.Memory.Enabled = false; s.setupMemoryValidator = stubMemoryValidator{} }, ""},
		"no assistant": {func(s *Server) { s.config.Telegram.DispatcherProjectID = "" }, "assistant"},
	} {
		cfg := &config.Config{}
		cfg.Chat.Enabled, cfg.Chat.Endpoint, cfg.Chat.Model = true, "http://m/v1", "m"
		cfg.Memory.Enabled, cfg.Memory.EmbeddingEndpoint = true, "http://e/v1"
		cfg.Telegram.DispatcherProjectID = "assistant-project"
		srv := NewServer(WithSetupValidator(stubValidator{result: onboarding.ChatValidationResult{PingOK: true}}),
			WithSetupMemoryValidator(stubMemoryValidator{result: onboarding.MemoryValidationResult{EmbeddingOK: true}}))
		srv.config = cfg
		c.change(srv)
		rec := httptest.NewRecorder()
		srv.SetupHealth(rec, httptest.NewRequest(http.MethodGet, "/api/v1/setup/health", nil))
		var got health1184
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		failed := []string{}
		for _, ch := range got.Checks {
			if !ch.OK {
				failed = append(failed, ch.Name)
				if ch.Detail == "" {
					t.Errorf("%s: %s fails and does not say what to do", name, ch.Name)
				}
			}
		}
		if strings.Join(failed, ",") != c.failed || got.Ready != (c.failed == "") {
			t.Errorf("%s: ready %v, failed %v, want %q", name, got.Ready, failed, c.failed)
		}
		if strings.Contains(rec.Body.String(), "sk-1184") || strings.Contains(rec.Body.String(), "db.internal") {
			t.Errorf("%s: the answer carries an upstream error", name)
		}
	}
}
