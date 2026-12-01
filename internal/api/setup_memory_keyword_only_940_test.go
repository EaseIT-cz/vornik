package api

// #940: keyword-only memory commits through the real validator, without
// force, and writes memory.enabled with no embedding keys; keyword_only with
// an embedding field is refused even with force.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#940).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/onboarding"
)

func TestSetupMemoryCommit940_KeywordOnlyEnablesMemory(t *testing.T) {
	mv := onboarding.NewMemoryValidatorWithProbe(func(context.Context, memory.Config) ([]float32, error) {
		t.Error("keyword-only memory probed an embedding endpoint")
		return nil, nil
	}, time.Second)
	srv, configPath, _ := newMemoryCommitServer(t, mv)
	router := NewRouter(srv, &config.Config{})

	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/memory/commit", `{"enabled":true,"keyword_only":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("keyword-only commit = %d %s, want 200", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	if !strings.Contains(cfg, "enabled: true") || strings.Contains(cfg, "embedding_endpoint") || strings.Contains(cfg, "embedding_model") {
		t.Errorf("keyword-only commit wrote:\n%s", cfg)
	}

	rec = httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/memory/commit",
		`{"enabled":true,"keyword_only":true,"embedding_endpoint":"http://e/v1","embedding_model":"m","force":true}`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "keyword_only_with_embedding") {
		t.Errorf("keyword_only with an embedding endpoint and force = %d %s, want 400 keyword_only_with_embedding", rec.Code, rec.Body.String())
	}
}
