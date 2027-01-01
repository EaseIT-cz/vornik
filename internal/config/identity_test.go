package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestIdentityConfig_DefaultsAndValidate(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Identity.Enabled {
		t.Fatal("identity.enabled has no effect and stays unset")
	}
	if cfg.Identity.EffectiveChannelCompat() != IdentityCompatLegacy || cfg.Identity.ChannelCompat != "" {
		t.Fatalf("unset must stay unset and mean legacy (#1472), got %q", cfg.Identity.ChannelCompat)
	}
	if cfg.Identity.EffectiveLinkCodeTTL() != 10*time.Minute {
		t.Fatalf("link code ttl default 10m, got %s", cfg.Identity.EffectiveLinkCodeTTL())
	}
	if cfg.Identity.LinkCodeRatePerHour != IdentityDefaultLinkCodeRatePerHour {
		t.Fatalf("rate default, got %d", cfg.Identity.LinkCodeRatePerHour)
	}
	if err := cfg.Identity.Validate(); err != nil {
		t.Fatalf("default identity block must validate: %v", err)
	}

	bad := IdentityConfig{ChannelCompat: "permissive"}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "channel_compat") {
		t.Fatalf("unknown compat mode must be refused, got %v", err)
	}
	bad = IdentityConfig{LinkCodeTTL: "soon"}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "link_code_ttl") {
		t.Fatalf("bad ttl must be refused, got %v", err)
	}
	// Outside the bounds: accepted until 2027.1.0, so not refused (#1472).
	for ttl, want := range map[string]time.Duration{"1m": time.Minute, "1h": time.Hour, "59s": time.Minute,
		"24h": time.Hour, "0": time.Minute, "-5m": time.Minute} {
		c := IdentityConfig{LinkCodeTTL: ttl}
		if err := c.Validate(); err != nil || c.EffectiveLinkCodeTTL() != want {
			t.Errorf("link_code_ttl %q: %s, want %s; %v", ttl, c.EffectiveLinkCodeTTL(), want, err)
		}
		if warned := len(c.Warnings()) == 1; warned != (ttl != "1m" && ttl != "1h") {
			t.Errorf("link_code_ttl %q: warnings %q", ttl, c.Warnings())
		}
	}
	if got := (IdentityConfig{LinkCodeTTL: " 5m "}).EffectiveLinkCodeTTL(); got != 5*time.Minute {
		t.Errorf("a value that Validate accepts must be applied, got %s", got)
	}
	legacy := IdentityConfig{ChannelCompat: " Legacy "}
	if !legacy.LegacyCompat() {
		t.Fatal("compat mode is case/space-insensitive")
	}
}

func TestIdentityConfig_YAMLRoundTrip(t *testing.T) {
	src := "api:\n  auth_enabled: false\nidentity:\n  enabled: true\n  channel_compat: legacy\n  link_code_ttl: 5m\n"
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(src), cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Identity.Enabled || !cfg.Identity.LegacyCompat() || cfg.Identity.EffectiveLinkCodeTTL() != 5*time.Minute {
		t.Fatalf("yaml did not land: %+v", cfg.Identity)
	}
	if err := ValidateBytes([]byte(src)); err != nil {
		t.Fatalf("ValidateBytes: %v", err)
	}
	// The doctor gate key must resolve against the struct.
	if _, ok := LookupByPath(cfg, "identity.enabled"); !ok {
		t.Fatal("identity.enabled must resolve via LookupByPath")
	}
}
