package github

// GitHub #820 (github-app-channel design, amendment 2026-11-19, change 4):
// the #812 check, run at every mint. A hand-made block may not mint with the
// instance App key's bytes; the registry refuses such a block at load, and
// this guard closes the window between a load that passed and the next
// reload (an instance key that first appears after a site was built).

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sync/atomic"
)

// ErrInstanceKeyRefused refuses a mint by a hand-made block with the
// instance App key.
var ErrInstanceKeyRefused = errors.New("github-app: this block's key is the instance's App key; a hand-made block may not use it (use use_registration)")

var instanceKeyPaths atomic.Pointer[func() []string]

// SetInstanceAppKeyPath names one instance App key file the guard compares
// against; "" turns the guard off.
func SetInstanceAppKeyPath(path string) {
	if path == "" {
		instanceKeyPaths.Store(nil)
		return
	}
	SetInstanceAppKeyPaths(func() []string { return []string{path} })
}

// SetInstanceAppKeyPaths sets the provider of every registered App's key path
// (GitHub #975), read at every mint; nil turns the guard off. The service sets
// it at boot beside registry.SetInstanceAppKeyPaths.
func SetInstanceAppKeyPaths(fn func() []string) {
	if fn == nil {
		instanceKeyPaths.Store(nil)
		return
	}
	instanceKeyPaths.Store(&fn)
}

// KeyHash is the SHA-256 of key bytes, hex.
func KeyHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// GuardKey refuses keyHash when it is the instance App key's and the block is
// hand-made. The instance key is read at call time, so a key registered after
// the site was built is seen at its next mint. No instance key (none
// registered, or unreadable) refuses nothing, as #812's load check does.
func GuardKey(keyHash string, appBacked bool) error {
	if appBacked || keyHash == "" {
		return nil
	}
	fn := instanceKeyPaths.Load()
	if fn == nil {
		return nil
	}
	for _, path := range (*fn)() {
		b, err := os.ReadFile(path) //nolint:gosec // the daemon's own key paths, set by the service
		if err != nil || len(b) == 0 {
			continue
		}
		if KeyHash(b) == keyHash {
			return ErrInstanceKeyRefused
		}
	}
	return nil
}
