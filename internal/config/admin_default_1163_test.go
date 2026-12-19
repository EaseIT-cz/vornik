package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1163 (found at production: demo.vornik.cloud): a fresh
// Enterprise install's config has no admin block, so admin.enabled was
// false and every /ui/admin/ page answered 404, including the console,
// the control plane and the coding-agent page the nav links to. The
// console is on unless the file turns it off; an explicit false still
// hides it.
func TestAdminEnabledByDefault_1163(t *testing.T) {
	for name, c := range map[string]struct {
		yaml string
		want bool
	}{
		"no admin block":        {"api:\n  auth_enabled: true\n", true},
		"admin without enabled": {"admin:\n  allowed_keys: [\"k\"]\n", true},
		"explicitly off":        {"admin:\n  enabled: false\n", false},
		"explicitly on":         {"admin:\n  enabled: true\n", true},
	} {
		cfg := DefaultConfig()
		if err := yaml.Unmarshal([]byte(c.yaml), cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Admin.Enabled != c.want {
			t.Errorf("%s: admin.enabled = %v, want %v", name, cfg.Admin.Enabled, c.want)
		}
	}
}
