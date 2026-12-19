package cli

import (
	"bytes"
	"strings"
	"testing"
)

// GitHub #1160: `vornikctl trading strategies` prints the catalogue, the
// baseline first and the rejected rows with it.
func TestTradingStrategies_PrintsTheCatalogue(t *testing.T) {
	var out bytes.Buffer
	tradingStrategiesCmd.SetOut(&out)
	if err := tradingStrategiesCmd.RunE(tradingStrategiesCmd, nil); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "hold_refresh  [baseline, paper trial]") {
		t.Errorf("the baseline is not first:\n%s", got)
	}
	for _, want := range []string{"swing_v21  [addition, paper]", "momentum_rotation  [addition, rejected]", "switch:   trading.hold_refresh.enabled"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
