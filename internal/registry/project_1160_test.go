package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1160: sleeves and the hold-and-refresh baseline are paper-only,
// and two sleeves never share a symbol.
func TestTradingSleeves_1160(t *testing.T) {
	const policy = "    enabled: true\n    long_only: true\n    no_position_additions: true\n    max_risk_usd: 400\n    max_entries_per_tick: 11\n"
	baseline := func(mode, extra string) string {
		return "projectId: base\nswarmId: s\ndefaultWorkflowId: w\ntrading:\n  mode: \"" + mode + "\"\n  entry_policy:\n" + policy +
			"    sleeve: true\n    allowed_symbols: [AAPL, MSFT, SPY]\n  hold_refresh:\n    enabled: true\n    targets: [AAPL, MSFT]\n    slots: 10\n" +
			"    capital_usd: 15000\n    stop_pct: 0.25\n    filler: SPY\n    refreshed: \"2026-10-01\"\n" + extra
	}
	swing := func(sleeve bool, symbols string) string {
		y := "projectId: swing\nswarmId: s\ndefaultWorkflowId: w\ntrading:\n  mode: paper\n  entry_policy:\n" + policy + "    allowed_symbols: [" + symbols + "]\n"
		if sleeve {
			y += "    sleeve: true\n"
		}
		return y
	}
	load := func(files ...string) (map[string]*Project, error) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "projects"), 0o755); err != nil {
			t.Fatal(err)
		}
		for i, y := range files {
			if err := os.WriteFile(filepath.Join(dir, "projects", string(rune('a'+i))+".yaml"), []byte(y), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return LoadProjects(dir)
	}
	ps, err := load(baseline("paper", ""), swing(true, "JPM, SAP"))
	if err != nil || ps["base"] == nil || !ps["base"].Trading.HoldRefresh.Enabled || ps["base"].Trading.HoldRefresh.SlotUSD() != 1500 {
		t.Fatalf("two disjoint paper sleeves must load: %v", err)
	}
	for name, tc := range map[string]struct {
		files []string
		want  string
	}{
		"a live sleeve":                   {[]string{baseline("live", "")}, "trading.entry_policy.sleeve"},
		"a shared symbol":                 {[]string{baseline("paper", ""), swing(true, "JPM, AAPL")}, "both"},
		"a plain project beside a sleeve": {[]string{baseline("paper", ""), swing(false, "JPM")}, "must be one"},
		"a target outside the sleeve":     {[]string{strings.Replace(baseline("paper", ""), "targets: [AAPL, MSFT]", "targets: [AAPL, NVDA]", 1)}, "trading.hold_refresh"},
		"a stop wider than 25%":           {[]string{strings.Replace(baseline("paper", ""), "stop_pct: 0.25", "stop_pct: 0.4", 1)}, "trading.hold_refresh"},
		"no refresh date":                 {[]string{strings.Replace(baseline("paper", ""), "\"2026-10-01\"", "\"soon\"", 1)}, "trading.hold_refresh"},
		"hold_refresh without a sleeve":   {[]string{strings.Replace(baseline("paper", ""), "    sleeve: true\n", "", 1)}, "trading.hold_refresh"},
	} {
		if _, err := load(tc.files...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want a load error containing %q, got %v", name, tc.want, err)
		}
	}
}
