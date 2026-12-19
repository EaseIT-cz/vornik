package trading

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// HoldRefresh is the baseline strategy's config (GitHub #1160; trading
// strategy catalogue design §4): hold Targets in equal slots of
// CapitalUSD / Slots, with Filler in the slots no target fills. The targets
// are set by a quarterly config change; the daemon never picks them.
type HoldRefresh struct {
	Enabled    bool     `yaml:"enabled" json:"enabled" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	Targets    []string `yaml:"targets" json:"targets" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	Slots      int      `yaml:"slots" json:"slots" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	CapitalUSD float64  `yaml:"capital_usd" json:"capital_usd" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// StopPct is the fixed stop below each buy's limit, as a fraction.
	StopPct float64 `yaml:"stop_pct" json:"stop_pct" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	Filler  string  `yaml:"filler" json:"filler" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
	// Refreshed is the date (YYYY-MM-DD) of the refresh Targets belong to.
	Refreshed string `yaml:"refreshed" json:"refreshed" since:"2026.12.5" internal:"Part of the trading feature, which is withheld from the public documentation."`
}

// HoldRefreshMaxAge is how old Refreshed may be before the handler stops
// buying from the list: a quarter plus a week's grace.
const HoldRefreshMaxAge = 100 * 24 * time.Hour

// RefreshedAt parses Refreshed.
func (h HoldRefresh) RefreshedAt() (time.Time, error) {
	return time.Parse("2006-01-02", h.Refreshed)
}

// SlotUSD is one slot's capital.
func (h HoldRefresh) SlotUSD() float64 { return h.CapitalUSD / float64(h.Slots) }

// Validate checks an enabled block against its sleeve.
func (h HoldRefresh) Validate(p EntryPolicy) error {
	if !h.Enabled {
		return nil
	}
	if !p.Sleeve {
		return fmt.Errorf("needs trading.entry_policy.sleeve: true")
	}
	if h.Slots < 1 || len(h.Targets) > h.Slots {
		return fmt.Errorf("slots must be at least 1 and no fewer than the targets")
	}
	if math.IsNaN(h.CapitalUSD) || math.IsInf(h.CapitalUSD, 0) || h.CapitalUSD <= 0 {
		return fmt.Errorf("capital_usd must be a positive finite number")
	}
	if !(h.StopPct > 0 && h.StopPct <= 0.25) {
		return fmt.Errorf("stop_pct must be above 0 and at most 0.25")
	}
	if _, err := h.RefreshedAt(); err != nil {
		return fmt.Errorf("refreshed must be a date, YYYY-MM-DD")
	}
	seen := map[string]bool{}
	for _, s := range append([]string{h.Filler}, h.Targets...) {
		sym := strings.ToUpper(strings.TrimSpace(s))
		if sym == "" || seen[sym] || !p.InSleeve(sym) {
			return fmt.Errorf("the filler and every target must be distinct symbols in trading.entry_policy.allowed_symbols (%q)", s)
		}
		seen[sym] = true
	}
	return nil
}

// MarketableBuyFrac prices a marketable limit buy: the ask times this.
const MarketableBuyFrac = 1.0005

// HoldRefreshBuy sizes one baseline buy of usd dollars at ask (GitHub
// #1160, #1169): the limit is the ask x MarketableBuyFrac to the cent, the
// quantity the whole shares the limit allows, and the stop stopPct below
// the limit, rounded UP to the cent. The broker refuses a stop a fraction
// past its widest distance, and nearest-cent rounding can land there
// (limit 100.03 at 25% is 75.0225). The live handler and the account
// replay both size through this. A qty of 0 means the slot cannot buy one
// share.
func HoldRefreshBuy(usd, ask, stopPct float64) (limit, qty, stop float64) {
	limit = math.Round(ask*MarketableBuyFrac*100) / 100
	qty = math.Floor(usd / limit)
	stop = math.Ceil(limit*(1-stopPct)*100-1e-9) / 100
	return limit, qty, stop
}
