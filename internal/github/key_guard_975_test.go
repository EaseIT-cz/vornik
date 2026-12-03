package github

// GitHub #975: the #820 mint guard covers every registered App's key.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGuardKey975_EveryRegisteredAppsKeyIsRefused(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "github-app.pem"), filepath.Join(dir, "github-app-22.pem")
	_ = os.WriteFile(one, []byte("KEY-ONE"), 0o600)
	_ = os.WriteFile(two, []byte("KEY-TWO"), 0o600)
	SetInstanceAppKeyPaths(func() []string { return []string{one, two} })
	t.Cleanup(func() { SetInstanceAppKeyPath("") })
	for _, k := range []string{"KEY-ONE", "KEY-TWO"} {
		if err := GuardKey(KeyHash([]byte(k)), false); !errors.Is(err, ErrInstanceKeyRefused) {
			t.Errorf("hand-made mint with %s: err = %v", k, err)
		}
		if err := GuardKey(KeyHash([]byte(k)), true); err != nil {
			t.Errorf("an App-backed mint with %s was refused: %v", k, err)
		}
	}
	if err := GuardKey(KeyHash([]byte("OTHER")), false); err != nil {
		t.Errorf("an unrelated key was refused: %v", err)
	}
}

// Review c992 F5: a key file that cannot be read is skipped, and the others
// stay protected.
func TestGuardKey975_AnUnreadableKeyLeavesTheOthersProtected(t *testing.T) {
	dir := t.TempDir()
	two := filepath.Join(dir, "github-app-22.pem")
	_ = os.WriteFile(two, []byte("KEY-TWO"), 0o600)
	SetInstanceAppKeyPaths(func() []string { return []string{filepath.Join(dir, "absent.pem"), two} })
	t.Cleanup(func() { SetInstanceAppKeyPath("") })
	if err := GuardKey(KeyHash([]byte("KEY-TWO")), false); !errors.Is(err, ErrInstanceKeyRefused) {
		t.Fatalf("an unreadable first key disabled the guard for the second: %v", err)
	}
}
