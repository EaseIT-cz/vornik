package registry

// GitHub #975 (github-app-channel design, "Several Apps per install", item
// 1, review 2429 B2): the #812 guard covers every registered App's key, not
// only the first. A hand-made block naming the second App's key file is
// refused, by contents, and a key registered after boot is covered from the
// next load because the provider is read at every load.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceAppKeys975_TheSecondAppsKeyIsRefused(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "github-app.pem")
	second := filepath.Join(dir, "github-app-22.pem")
	copyOfSecond := filepath.Join(dir, "elsewhere.pem")
	for path, body := range map[string]string{first: "KEY-ONE", second: "KEY-TWO", copyOfSecond: "KEY-TWO"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{first}
	SetInstanceAppKeyPaths(func() []string { return paths })
	t.Cleanup(func() { SetInstanceAppKeyPath("") })

	p := &Project{}
	p.GitHub.PrivateKeyPath = copyOfSecond
	if err := validateInstanceAppKey("p.yaml", p); err != nil {
		t.Fatalf("before the second App is registered its key is not protected, got %v", err)
	}
	paths = []string{first, second} // registered after boot: seen at the next load
	err := validateInstanceAppKey("p.yaml", p)
	if err == nil || !strings.Contains(err.Error(), "github.private_key_path") {
		t.Fatalf("a hand-made block holding the second App's key bytes loaded: %v", err)
	}
	p.GitHub.PrivateKeyPath = first
	if err := validateInstanceAppKey("p.yaml", p); err == nil {
		t.Fatal("the first App's key is no longer protected")
	}
}

// Review c992 F5: an unreadable key path is skipped; the readable ones are
// still compared.
func TestInstanceAppKeys975_AnUnreadableKeyLeavesTheOthersProtected(t *testing.T) {
	dir := t.TempDir()
	two := filepath.Join(dir, "github-app-22.pem")
	if err := os.WriteFile(two, []byte("KEY-TWO"), 0o600); err != nil {
		t.Fatal(err)
	}
	SetInstanceAppKeyPaths(func() []string { return []string{filepath.Join(dir, "absent.pem"), two} })
	t.Cleanup(func() { SetInstanceAppKeyPath("") })
	p := &Project{}
	p.Forge.GitHub.PrivateKeyPath = two
	if err := validateInstanceAppKey("p.yaml", p); err == nil || !strings.Contains(err.Error(), "forge.github.private_key_path") {
		t.Fatalf("an unreadable first key disabled the guard for the second: %v", err)
	}
}
