package config

import (
	"strings"
	"testing"
)

// GitHub #1218 (onboarding hardening design D8; found at production
// 2026-12-21: keep-id:uid=1000,gid=1000 was refused at load). The loader
// accepts what agentuser.ParseKeepID accepts, and host and private.
func TestRuntimeUserNSMode1218_KeepIDOptions(t *testing.T) {
	for _, mode := range []string{"host", "private", "keep-id", "Keep-Id", "keep-id:uid=1000,gid=1000", "keep-id:gid=1000", "keep-id:uid=1000"} {
		cfg := DefaultConfig()
		cfg.API.APIKeys = []string{"test-key"}
		cfg.Runtime.UserNSMode = mode
		if err := cfg.Validate(); err != nil {
			t.Errorf("%q refused: %v", mode, err)
		}
	}
	for _, mode := range []string{"keep-id:", "keep-id:uid=abc", "keep-id:uid=1,uid=2", "keep-id:size=10", "auto", "keep-idx"} {
		cfg := DefaultConfig()
		cfg.API.APIKeys = []string{"test-key"}
		cfg.Runtime.UserNSMode = mode
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "runtime userns_mode") {
			t.Errorf("%q: %v", mode, err)
		}
	}
}
