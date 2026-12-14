package ui

import (
	"math"
	"testing"
)

// Trading money reads at a glance (trading dashboard design, amendment
// 2026-12-06): the page printed $0.00000 and $1063203.12.
func TestFmtMoney_1048(t *testing.T) {
	for v, want := range map[float64]string{
		0: "$0.00", 1063203.12: "$1,063,203.12", -17.4367: "-$17.44", 999.995: "$1,000.00",
		12000: "$12,000.00", -0.004: "$0.00", 7084077.61: "$7,084,077.61", 0.004: "$0.00", 1.03: "$1.03",
	} {
		if got := fmtMoney(v); got != want {
			t.Errorf("fmtMoney(%v) = %q, want %q", v, got, want)
		}
	}
	if fmtMoney(math.NaN()) != "—" {
		t.Error("NaN must render as a dash")
	}
}
