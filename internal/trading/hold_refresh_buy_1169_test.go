package trading

import "testing"

// GitHub #1169: the baseline's buy sizing and stop rounding have one
// implementation, used by the live handler and by the account replay.
func TestHoldRefreshBuy_1169(t *testing.T) {
	cases := []struct {
		name              string
		usd, ask, stopPct float64
		limit, qty, stop  float64
	}{
		// ask 99.98 x 1.0005 = 100.02999 -> limit 100.03; 100.03 x 0.75 =
		// 75.0225, rounded UP to 75.03 (the broker refuses a stop past 25%).
		{"stop rounds up", 1500, 99.98, 0.25, 100.03, 14, 75.03},
		// The live MU buy of 2026-12-18: one share fits a $1,500 slot.
		{"one share", 1500, 802.33, 0.25, 802.73, 1, 602.05},
		{"slot too small", 500, 802.33, 0.25, 802.73, 0, 602.05},
	}
	for _, c := range cases {
		limit, qty, stop := HoldRefreshBuy(c.usd, c.ask, c.stopPct)
		if limit != c.limit || qty != c.qty || stop != c.stop {
			t.Errorf("%s: got limit %v qty %v stop %v, want %v %v %v", c.name, limit, qty, stop, c.limit, c.qty, c.stop)
		}
	}
}
