package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// GitHub #1565: the Helm chart documents its keys as one Secret value, a JSON
// list, and an environment variable can only fill one entry of api.api_keys.
// An entry that is a JSON list after expansion stands for the keys in it.
func TestLoad1565_AKeyEntryMayBeAList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	doc := "api:\n  auth_enabled: true\n  api_keys: [\"${K1565}\", \"plain-key\"]\nadmin:\n  enabled: true\n  allowed_keys: [\"${K1565}\"]\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, value string
		keys, admin []string
		refusal     string
	}{
		{name: "a list", value: `["one-key","two-key"]`, keys: []string{"one-key", "two-key", "plain-key"}, admin: []string{"one-key", "two-key"}},
		{name: "one key", value: "one-key", keys: []string{"one-key", "plain-key"}, admin: []string{"one-key"}},
		{name: "an empty key in the list", value: `["one-key",""]`, refusal: "must not contain empty values"},
		{name: "an empty list", value: `[]`, refusal: "holds an empty list"},
		{name: "a broken list", value: `["one-key"`, refusal: "is not a JSON list of strings"},
		{name: "no value", value: "", refusal: "must not contain empty values"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("K1565", tc.value)
			cfg, err := LoadFromPath(path)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("got %v, want a refusal with %q", err, tc.refusal)
				}
				if strings.Contains(err.Error(), "one-key") {
					t.Fatalf("the refusal shows the key: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.API.APIKeys, tc.keys) || !slices.Equal(cfg.Admin.AllowedKeys, tc.admin) {
				t.Fatalf("keys %q admin %q", cfg.API.APIKeys, cfg.Admin.AllowedKeys)
			}
		})
	}
}
