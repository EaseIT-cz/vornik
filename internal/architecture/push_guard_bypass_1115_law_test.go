package architecture

// GitHub #1115: companionpush.DialForTest replaces the push loop's dialer,
// which skips the outbound reach guard (AGENTS.md §8: a new outbound path
// dials through the guard). It exists only for a cross-package e2e test
// whose receiver is on loopback. This law keeps it a test hook: no non-test
// Go file may reference it except its definition.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

func TestPushGuardBypassOnlyInTests_1115(t *testing.T) {
	root := moduleRoot(t)
	const def = "internal/companionpush/client.go"
	examined := 0
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		examined++
		if filepath.ToSlash(rel) == def {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Kicked is the other test seam of companionpush (GitHub #1150 B3-F9):
		// it consumes a pending kick, so a production caller would swallow one.
		if strings.Contains(string(b), "DialForTest") || strings.Contains(string(b), "companionpush.Kicked(") {
			offenders = append(offenders, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if examined < 100 {
		t.Fatalf("examined only %d non-test Go files; the walk is broken", examined)
	}
	if len(offenders) > 0 {
		t.Fatalf("non-test code references companionpush.DialForTest (it bypasses the reach guard) or calls companionpush.Kicked (it swallows a kick): %v", offenders)
	}
	t.Logf("examined %d non-test Go files; none references DialForTest or calls Kicked", examined)
}
