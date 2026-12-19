package service

// GitHub #1163 (found at production: demo.vornik.cloud, 2026-12-18): on a
// fresh Enterprise install /ui/admin/, /ui/admin/control-plane and
// /ui/admin/agents answered 404 for the instance's admin. The shipped
// example config, which a package install starts from, has no admin block,
// and admin.enabled defaulted to false, so the admin gate hid every page.
// This drives the real gate chain with the admin settings that file
// produces.

import (
	"net/http"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/config"
)

func TestAdminConsoleOnAFreshInstall_1163(t *testing.T) {
	raw, err := os.ReadFile("../../configs/vornik.yaml.example")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		t.Fatalf("the shipped example must parse: %v", err)
	}
	if !cfg.Admin.Enabled {
		t.Fatal("a fresh install's config leaves the admin console off")
	}
	var served string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})
	h := api.AuthMiddleware(api.AuthConfig{
		Enabled:        true,
		StaticAPIKeys:  map[string][]string{"plain-key": {"proj-a"}},
		SessionBackend: &gateStubSessionBackend{token: "tok", role: "admin"},
	})(wrapUIAdminGate(zerolog.Nop(), cfg.Admin, inner))

	for _, path := range []string{"/ui/admin/", "/ui/admin/control-plane", "/ui/admin/agents"} {
		served = ""
		if rec := gateGet(h, path, "", "tok"); rec.Code != http.StatusOK || served == "" {
			t.Errorf("%s as the instance admin: %d, want 200 (body %q)", path, rec.Code, rec.Body.String())
		}
	}
	// The gate still refuses anyone else.
	if rec := gateGet(h, "/ui/admin/", "plain-key", ""); rec.Code != http.StatusForbidden {
		t.Errorf("a project key on /ui/admin/: %d, want 403", rec.Code)
	}
}
