package trading

// Strategy is one row of the strategy catalogue (GitHub #1160;
// https://docs.vornik.io §2). The
// catalogue records what was tested and where it stands; it holds no
// behaviour. A strategy reaches a paper account only from here.
type Strategy struct {
	ID       string
	Kind     string // baseline, addition, or "option of <id>"
	Stage    string // rejected, tested, paper trial, paper, live
	Rule     string
	Evidence string
	Switch   string // the config key that turns it on; "none" for a rejected row
}

// Catalogue lists every strategy tested, rejected ones included, so nobody
// tests one twice.
var Catalogue = []Strategy{
	{"hold_refresh", "baseline", "paper trial",
		"Hold the 10 most-traded S&P 500 stocks above their SMA200 in equal slots; refresh each quarter; SPY fills an empty slot.",
		"trading-strategy-catalogue-design §4", "trading.hold_refresh.enabled"},
	{"swing_v21", "addition", "paper",
		"Enter a watchlist stock in an uptrend on a scorecard of 3 or more; stop at 2 ATR; exit below the SMA50.",
		"trading-backtest-design", "trading.rules.authority: engine"},
	{"recovery", "option of swing_v21", "paper trial",
		"Also enter while SPY is below its SMA200 but above its SMA20, at half risk with a 1.5 ATR stop.",
		"trading-entry-policy-design, Amendment 2026-12-17 (#1158)", "trading.rules.recovery_trial"},
	{"momentum_rotation", "addition", "rejected",
		"Each month hold the top N stocks by 3, 6 or 12-month return.",
		"#1159: lost to SPY on the wide universe in 3 tests", "none"},
	{"spy_trend_filter", "addition", "rejected",
		"Hold SPY, and cash while it is below its SMA200 or SMA50.",
		"#1159: lost to holding SPY", "none"},
	{"same_day_exit", "option of swing_v21", "rejected",
		"Close every entry at the same session's close.",
		"#1158: -0.088 R and -0.072 R", "none"},
	{"looser_entries", "option of swing_v21", "rejected",
		"Drop the SMA50 buffer, the SPY dip rule or the RSI limit, accept a scorecard of 2, or re-enter sooner.",
		"#1694: none beat the live rule on the last 6 months and on both long histories", "none"},
	{"shorts", "addition", "rejected",
		"Sell short in a falling market.",
		"#718: -0.783 R over 42 trades", "none"},
}
