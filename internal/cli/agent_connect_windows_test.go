//go:build windows

package cli

// GitHub #672 stage 2: a key directory whose owner cannot be verified is
// refused on Windows, never trusted.

import (
	"strings"
	"testing"
)

func TestAgentDir672_RefusesOnWindows(t *testing.T) {
	err := agentDir(t.TempDir(), 0)
	if err == nil || !strings.Contains(err.Error(), "cannot verify the owner") {
		t.Errorf("agentDir: %v", err)
	}
}
