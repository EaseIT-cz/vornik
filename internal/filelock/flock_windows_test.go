//go:build windows

package filelock

// GitHub #672 stage 2: LockFileEx is exclusive, and a second try-lock sees
// it busy rather than failing.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFlock672_LockFileExIsExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	a, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := os.OpenFile(p, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := lockFile(a); err != nil {
		t.Fatal(err)
	}
	if busy, err := tryLockFile(b); err == nil || !busy {
		t.Errorf("a second lock: busy %v, err %v; want busy", busy, err)
	}
	if err := unlockFile(a); err != nil {
		t.Fatal(err)
	}
	if _, err := tryLockFile(b); err != nil {
		t.Errorf("after unlock: %v", err)
	}
	_ = unlockFile(b)
}
