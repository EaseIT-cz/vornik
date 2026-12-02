//go:build windows

package artifacts

// GitHub #672 stage 2: no O_NOFOLLOW on Windows, so no open is offered.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSource672_RefusesOnWindows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenRegularNoFollow(p); err == nil {
		_ = f.Close()
		t.Errorf("opened %s on Windows", p)
	}
}
