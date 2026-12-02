//go:build windows

package agentbridge

// GitHub #672 stage 2: on Windows a key file is never read; the error names
// the variable the Claude Desktop extension sets.

import (
	"strings"
	"testing"
)

func TestKey672_LoadKeyRefusesOnWindowsAndNamesTheVariable(t *testing.T) {
	key, err := LoadKey(`C:\Users\x\AppData\Roaming\vornik\companion\default.key`)
	if err == nil || key != "" || !strings.Contains(err.Error(), "VORNIK_COMPANION_TOKEN") {
		t.Errorf("LoadKey = %q, %v", key, err)
	}
}
