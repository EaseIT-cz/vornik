package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// LLD 25 F4.1 A, the Claude Code plugin half (GitHub #1024): `vornikctl
// companion token --header-json` prints the object Claude Code's
// headersHelper reads, {"Authorization": "Bearer <token>"}, so the plugin's
// resolver builds no JSON itself.
func TestCompanionToken_HeaderJSON_1024(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	path, err := companionKeyFile("default")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sk-vornik-testkey123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prevName := companionDeskName
	companionDeskName = "default"
	companionTokenHeaderJSON = true
	t.Cleanup(func() { companionDeskName = prevName; companionTokenHeaderJSON = false })
	var out bytes.Buffer
	if err := runCompanionToken(context.Background(), &out); err != nil {
		t.Fatalf("token --header-json: %v", err)
	}
	var h map[string]string
	if err := json.Unmarshal(out.Bytes(), &h); err != nil {
		t.Fatalf("output %q is not a JSON object: %v", out.String(), err)
	}
	if len(h) != 1 || h["Authorization"] != "Bearer sk-vornik-testkey123" {
		t.Fatalf("header object %v", h)
	}
	companionTokenHeaderJSON = false
	out.Reset()
	if err := runCompanionToken(context.Background(), &out); err != nil || out.String() != "sk-vornik-testkey123\n" {
		t.Fatalf("plain token: %q %v", out.String(), err)
	}
}
