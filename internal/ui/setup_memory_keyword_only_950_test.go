package ui

// #950: #940 made keyword-only memory a setup API choice; the page's memory
// step offered only an embedding endpoint. Script branches are pinned by
// string: there is no browser test harness here (#760).
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#950).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

func TestSetupPage950_MemoryStepOffersKeywordOnly(t *testing.T) {
	srv := NewServer(WithOnboardingDetector(onboarding.Detector{Config: &config.Config{}}))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`id="mem-keyword-only"`,
		"Keyword search only",
		`id="mem-embedding-fields"`,
		"keyword_only: keywordOnly",
		"res.keyword_only",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup page's memory step lacks %q", want)
		}
	}
}

// A revisit of a keyword-only install shows the choice it made, not empty
// embedding fields.
func TestSetupPage950_KeywordOnlyInstallPrefillsTheChoice(t *testing.T) {
	cfg := &config.Config{}
	cfg.Memory.Enabled = true
	srv := NewServer(WithOnboardingDetector(onboarding.Detector{Config: cfg}))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	body := rec.Body.String()
	for _, want := range []string{`id="mem-keyword-only" checked`, `id="mem-embedding-fields" class="hidden `} {
		if !strings.Contains(body, want) {
			t.Errorf("a keyword-only install's setup page lacks %q", want)
		}
	}
	cfg.Memory.EmbeddingEndpoint = "http://e/v1"
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if strings.Contains(rec.Body.String(), `id="mem-keyword-only" checked`) {
		t.Error("an install with an embedding endpoint shows keyword-only ticked")
	}
}
