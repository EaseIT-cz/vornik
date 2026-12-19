package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1158: trading.rules.recovery_trial needs a paper project whose
// engine decides.
func TestTradingRecoveryTrial_1158(t *testing.T) {
	load := func(mode, authority string) (*Project, error) {
		yaml := "projectId: p1158\nswarmId: s\ndefaultWorkflowId: w\ntrading:\n  watchlist: [AAPL]\n  mode: \"" + mode +
			"\"\n  rules: {authority: " + authority + ", recovery_trial: true}\n"
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "projects"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "projects", "p.yaml"), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		ps, err := LoadProjects(dir)
		return ps["p1158"], err
	}
	p, err := load("paper", "engine")
	if err != nil || p == nil || !p.Trading.Rules.RecoveryTrial {
		t.Fatalf("paper and engine must load with the trial on: %v", err)
	}
	for _, bad := range [][2]string{{"live", "engine"}, {"", "engine"}, {"paper", "shadow"}} {
		if _, err := load(bad[0], bad[1]); err == nil || !strings.Contains(err.Error(), "trading.rules.recovery_trial") {
			t.Errorf("mode %q authority %q: want a load error naming the key, got %v", bad[0], bad[1], err)
		}
	}
}
