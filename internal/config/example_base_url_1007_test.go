package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GitHub #1007: gen-config seeds the live config from the example, which set
// auth.external_base_url to a LAN address. An operator who then set only
// server.public_base_url, the runbook's edit, was refused at start because
// the two origins disagreed (seen on a dedicated-instance setup, 2026-12-04).
func TestExampleConfig1007_SettingOnlyThePublicBaseURLLoads(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "vornik.yaml.example"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "\nserver:\n") {
		t.Fatal("the example has no top-level server block")
	}
	text = strings.Replace(text, "\nserver:\n", "\nserver:\n  public_base_url: \"https://vornik.example.com\"\n", 1)
	configPath := filepath.Join(t.TempDir(), "vornik.yaml")
	if err := os.WriteFile(configPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	resetFlags()
	origArgs := os.Args
	os.Args = []string{"vornik", "--config", configPath}
	defer func() { os.Args = origArgs }()
	cfg, _, err := Load()
	if err != nil {
		t.Fatalf("the example with only server.public_base_url set was refused: %v", err)
	}
	if got := cfg.PublicOrigin(); got != "https://vornik.example.com" {
		t.Fatalf("public origin %q", got)
	}
}

// The example carries no private address as a live value: a generated config
// inherits every uncommented line.
func TestExampleConfig1007_NoPrivateAddressAsALiveValue(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "vornik.yaml.example"))
	if err != nil {
		t.Fatal(err)
	}
	private := regexp.MustCompile(`https?://(10\.\d+|192\.168|172\.(1[6-9]|2\d|3[01]))\.\d+\.\d+`)
	for i, line := range strings.Split(string(data), "\n") {
		code := line
		if j := strings.Index(code, "#"); j >= 0 {
			code = code[:j]
		}
		if private.MatchString(code) {
			t.Errorf("line %d sets a private address: %s", i+1, strings.TrimSpace(line))
		}
	}
}
