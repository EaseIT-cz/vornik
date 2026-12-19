package cli

// GitHub #1158: vornikctl trading recovery-test.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runRecoveryTest(t *testing.T, args ...string) error {
	t.Helper()
	var sink bytes.Buffer
	rootCmd.SetOut(&sink)
	rootCmd.SetErr(&sink)
	rootCmd.SetArgs(append([]string{"trading", "recovery-test", "--bootstrap", "10"}, args...))
	t.Cleanup(func() { rootCmd.SetOut(nil); rootCmd.SetErr(nil); rootCmd.SetArgs(nil) })
	return rootCmd.Execute()
}

func TestTradingRecoveryTestWritesBothParts_1158(t *testing.T) {
	dir := t.TempDir()
	write := func(name, day string) string {
		path := filepath.Join(dir, name)
		in := `{"kind":"meta","symbols":{"AAPL":"us"}}
{"kind":"regime","session":"` + day + `","region":"us","score":1,"label":"RISK_ON","components":6,"stale":false}
{"kind":"bar","session":"` + day + `","symbol":"AAPL","open":100,"high":101,"low":99,"close":100.5}
`
		if err := os.WriteFile(path, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tune, holdout, out := write("tune.jsonl", "2024-01-02"), write("holdout.jsonl", "2010-01-04"), filepath.Join(dir, "r.md")
	if err := runRecoveryTest(t, "--tune", tune, "--holdout", holdout, "--out", out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Tuning: 2024-01-02", "## Holdout: 2010-01-04", "nothing is chosen", "Same-day exit: fail"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("report lacks %q:\n%s", want, b)
		}
	}
	if err := runRecoveryTest(t, "--tune", tune, "--holdout", tune, "--out", out); err == nil {
		t.Error("the same data for both parts must be refused")
	}
	if err := runRecoveryTest(t, "--tune", tune, "--holdout", holdout, "--out", out, "--bootstrap", "0"); err == nil {
		t.Error("zero resamples must be refused")
	}
}
