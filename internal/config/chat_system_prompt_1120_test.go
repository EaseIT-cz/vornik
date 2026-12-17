package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// GitHub #1120: chat.system_prompt had no reader anywhere in the daemon, so a
// value set there did nothing while reading as a setting. The field is
// removed; a file that still sets the key loads, and the key is reported as
// undeclared, so the daemon warns at start and the doctor lists it (the #869
// convention for a removed key).
//
// Found at: review (#1118's description audit), observed at production as a
// configured prompt that never takes effect. Regression test at: unit. Lower
// because: whether a key is declared is decided here; the daemon only logs
// what UnknownKeys returns (#869).
func TestChatSystemPrompt_IsUndeclared_1120(t *testing.T) {
	raw := []byte("chat:\n  max_tokens: 1024\n  system_prompt: be brief\n")
	got, err := UnknownKeys(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"chat.system_prompt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("UnknownKeys = %v, want %v", got, want)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, append([]byte("api:\n  auth_enabled: false\n"), raw...), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromPath(path)
	if err != nil {
		t.Fatalf("a file that sets the removed key must still load: %v", err)
	}
	if got := cfg.UndeclaredKeys(); !reflect.DeepEqual(got, []string{"chat.system_prompt"}) {
		t.Fatalf("UndeclaredKeys = %v", got)
	}
}
