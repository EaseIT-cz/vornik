package cli

// GitHub #1169: vornikctl trading account-replay.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runAccountReplay(t *testing.T, args ...string) error {
	t.Helper()
	var sink bytes.Buffer
	rootCmd.SetOut(&sink)
	rootCmd.SetErr(&sink)
	rootCmd.SetArgs(append([]string{"trading", "account-replay"}, args...))
	t.Cleanup(func() { rootCmd.SetOut(nil); rootCmd.SetErr(nil); rootCmd.SetArgs(nil) })
	return rootCmd.Execute()
}

const accountTrader = `projectId: "t"
swarmId: "s"
defaultWorkflowId: "w"
trading:
  mode: "paper"
  entry_policy:
    enabled: true
    sleeve: true
    allowed_symbols: [AAPL]
    long_only: true
    no_position_additions: true
    max_risk_usd: 75
    max_entries_per_tick: 2
    max_positions: 8
    max_gross_exposure_usd: 15000
    daily_loss_pause_usd: 150
  rules:
    authority: engine
`

const accountBaseline = `projectId: "b"
swarmId: "s"
defaultWorkflowId: "w"
trading:
  mode: "paper"
  entry_policy:
    enabled: true
    sleeve: true
    allowed_symbols: [MSFT, SPY]
    long_only: true
    no_position_additions: true
    max_risk_usd: 400
    max_entries_per_tick: 3
  hold_refresh:
    enabled: true
    targets: [MSFT]
    slots: 2
    capital_usd: 1000
    stop_pct: 0.25
    filler: SPY
    refreshed: "2026-01-02"
`

func TestTradingAccountReplayWritesTheReport_1169(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put("configs/projects/t.yaml", accountTrader)
	put("configs/projects/b.yaml", accountBaseline)
	var trader, baseline strings.Builder
	trader.WriteString(`{"kind":"meta","symbols":{"AAPL":"us"}}` + "\n")
	baseline.WriteString(`{"kind":"meta","members_sha256":"ab","exclude":["NVDA","TSLA"]}` + "\n" +
		`{"kind":"refresh","session":"2026-01-02","targets":["MSFT"],"members":503,"fetched":503,"missing":[]}` + "\n")
	for _, d := range []string{"2026-01-02", "2026-01-05", "2026-01-06"} {
		trader.WriteString(`{"kind":"regime","session":"` + d + `","region":"us","score":1,"label":"RISK_ON","components":6,"stale":false}` + "\n")
		trader.WriteString(`{"kind":"bar","session":"` + d + `","symbol":"AAPL","open":100,"high":101,"low":99,"close":100}` + "\n")
		for _, s := range []string{"SPY", "MSFT"} {
			baseline.WriteString(`{"kind":"bar","session":"` + d + `","symbol":"` + s + `","open":100,"high":101,"low":99,"close":100,"volume":1}` + "\n")
		}
	}
	th, bh, out := put("t.jsonl", trader.String()), put("b.jsonl", baseline.String()), filepath.Join(dir, "r.md")
	args := []string{"--configs", filepath.Join(dir, "configs"), "--trader", "t", "--baseline", "b", "--history", th, "--baseline-history", bh, "--out", out}
	if err := runAccountReplay(t, args...); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Account replay: t and b", "2026-01-02 to 2026-01-06", "## Coupling"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("report lacks %q:\n%s", want, b)
		}
	}
	missing := append([]string{}, args...)
	missing[5] = "nope" // --baseline
	if err := runAccountReplay(t, missing...); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("a missing project: err %v, want one naming it", err)
	}
}
