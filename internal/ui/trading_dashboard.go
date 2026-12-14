// Trading dashboard: a dedicated end-to-end trading overview under the
// Insight area. Where the project-detail page buries the per-project
// trading panel in a reference section, this page promotes it to a
// first-class, cross-project view with a trading-enabled-only project
// dropdown and a 24h/7d/30d window selector (mirroring /ui/spend).
//
// It adds no persistence and no broker endpoints — it reuses
// buildTradingPanelWindow (the same live /caps fetch + audit-repo reads
// the project panel uses) and falls back to the latest persisted
// positions snapshot for the account block when the broker is offline.

package ui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/tradingpnl"
)

// TradingDashboardData carries everything trading_dashboard.html needs.
// It embeds the reused per-project TradingPanel and adds the dashboard
// chrome (project dropdown, window selector, snapshot provenance).
type TradingDashboardData struct {
	Title       string
	CurrentPage string // "trading" → maps to the Insight nav area

	// Project filter — only trading-enabled, access-scoped projects.
	// ProjectID is the active selection; "" only in the empty state.
	ProjectID    string
	ProjectsList []string

	// Window selector, mirroring SpendData. WindowDays ∈ {1,7,30}.
	WindowDays  int
	WindowLabel string

	// AccountFromSnapshot is true when the live broker portfolio fetch
	// failed and the account block was populated from the latest
	// persisted snapshot instead; SnapshotAsOf is that row's timestamp.
	AccountFromSnapshot bool
	SnapshotAsOf        time.Time
	// AccountStatus is the structured provenance of the account block so the
	// operator can tell WHY data is (or isn't) live, not just "snapshot":
	//   "live"                 — fetched live from the broker.
	//   "snapshot_fresh"       — broker leg unavailable; a recent snapshot is shown.
	//   "snapshot_stale"       — snapshot shown but older than the soft staleness
	//                            bound (the sampler hasn't run → broker down a while).
	//   "snapshot_expired"     — snapshot older than the HARD bound (>24h): the
	//                            figures are no longer safe to act on.
	//   "no_snapshot"          — broker unreachable and no snapshot row exists.
	//   "snapshot_unavailable" — broker unreachable and the snapshot store itself
	//                            could not be read (nil/errored) — distinct from
	//                            "no snapshot exists" so the operator knows whether
	//                            to look at the broker or at vornik's own storage.
	AccountStatus string

	// HasTradingProjects distinguishes "no projects have trading
	// enabled" (empty state) from a normal render.
	HasTradingProjects bool

	// NoAccessibleTrading is true only in the empty state when the
	// deployment HAS trading-enabled projects but the caller can access
	// none of them — an access-scope problem, not a configuration gap.
	// Lets the empty state say "you can't see any" vs "none are configured".
	NoAccessibleTrading bool

	// Panel is the reused per-project trading payload (account, caps,
	// soak, recent orders/fills, safety events).
	Panel TradingPanel

	// Perf is the computed round-trip P&L performance for the selected
	// window. Populated when the fill and order repos are wired. Zero
	// value (Trades==0) renders the empty state.
	//
	// Section order on the page (top to bottom): status banner →
	// Trading Performance (this, vornik's own "are we winning?" metrics) →
	// Account snapshot (broker point-in-time) → caps → soak → recent
	// orders → fills → safety events. Performance is deliberately FIRST so
	// the operator sees realized P&L before the broker balance.
	Perf tradingpnl.Performance
	// PerfR is the window's results in R per entry order (GitHub #597);
	// PerfRUnknown is its unknown-risk total.
	PerfR             tradingpnl.RSummary
	PerfRUnknown      int
	PerfRProfitFactor string
	PerfRAvgWinLoss   string
	// VsBenchmark is the book's daily change on strategy capital beside the
	// first benchmark symbol's close to close (GitHub #597).
	VsBenchmarkSymbol string
	VsBenchmark       []tradingpnl.VsRow
	// EntrySignal is the entry funnel's forward outcomes per gate (GitHub
	// #596); HasEntrySignal is false when no funnel store is wired.
	EntrySignal    tradingpnl.FunnelSummary
	HasEntrySignal bool
	// EntrySignalDays is the block's own lookback in days: the page window
	// or 30, whichever is longer (GitHub #1048).
	EntrySignalDays int
	EntrySignalRows []entrySignalRow
	// Shadow is the rule engine's parity with the strategist (GitHub #598).
	Shadow    tradingpnl.ShadowSummary
	HasShadow bool

	// PerfProfitFactor is the pre-formatted profit factor string: the
	// decimal value when ProfitFactor != nil, otherwise "—" (so the
	// template can render it without dereferencing a *float64).
	PerfProfitFactor string
	// PerfTrades, PerfJudgeable, SoakJudgeable, JudgeMin: the small-sample
	// rule (amendment 2026-12-06): ratios need judgeMin trades or sessions.
	// EventSummary and Headline (amendment 2026-12-06): the security events
	// collapsed, and the four-line answer the page leads with.
	EventSummary  safetySummary
	Headline      []headlineLine
	PerfTrades    int
	PerfJudgeable bool
	SoakJudgeable bool
	JudgeMin      int

	// PerfChart holds the server-rendered SVG geometry for the daily
	// P&L bar + equity-line chart in the Trading Performance section.
	PerfChart perfChartData

	// PerfChartBaseline is the Y coordinate of the zero-line in the SVG
	// (mid-point of the chart area). Pre-computed so the template need
	// not do arithmetic.
	PerfChartBaseline int
}

// tradingNavEnabled reports whether the Insight → Trading destination should
// render in the nav. Two conditions, both required:
//
//   - the EE trading capability is present (WithTradingEnabled) — otherwise
//     the /trading route 404s and the link is dead;
//   - at least one project actually has trading configured — otherwise the
//     link leads to nothing but the "No projects have trading enabled" setup
//     state, which is what EE operators who never bought trading complained
//     about (2026-08-03).
//
// Called per nav render rather than resolved once at NewServer, so adding a
// trading project and reloading config reveals the entry without a restart.
// The route itself stays registered in EE: an operator who lands on
// /ui/trading by URL still gets the setup-gap page.
func (s *Server) tradingNavEnabled() bool {
	return s.tradingEnabled && s.hasTradingProject()
}

// hasTradingProject reports whether any project in the registry is
// trading-enabled. Deliberately the SAME predicate the Trading handler's
// dropdown uses (a `broker` MCP server) so the nav can never advertise a
// page whose project filter would come up empty. Not access-scoped — the
// template FuncMap has no request — so a caller who can see no trading
// project still gets the nav entry and the handler's NoAccessibleTrading
// message; that path is unchanged.
func (s *Server) hasTradingProject() bool {
	if s.projectReg == nil {
		return false
	}
	for _, p := range s.projectReg.ListProjects() {
		if brokerURL(p) != "" {
			return true
		}
	}
	return false
}

// Trading renders the Insight → Trading dashboard. Registered at
// /ui/trading (the /ui prefix + auth middleware are applied by the
// same subtree wrapper that protects /spend).
func (s *Server) Trading(w http.ResponseWriter, r *http.Request) {
	data := TradingDashboardData{
		Title:       "Trading",
		CurrentPage: "trading",
		WindowDays:  7,
		WindowLabel: "7 days",
		ProjectID:   r.URL.Query().Get("project"),
	}

	switch r.URL.Query().Get("window") {
	case "24h", "1d":
		data.WindowDays = 1
		data.WindowLabel = "24 hours"
	case "30d":
		data.WindowDays = 30
		data.WindowLabel = "30 days"
	case "7d":
		data.WindowDays = 7
		data.WindowLabel = "7 days"
	}

	// Build the dropdown: only projects that (a) have a `broker` MCP
	// server configured (trading enabled) and (b) the caller may access.
	tradingEnabledTotal := 0
	if s.projectReg != nil {
		for _, p := range s.projectReg.ListProjects() {
			if p == nil || brokerURL(p) == "" {
				continue
			}
			tradingEnabledTotal++
			if !api.RequestAllowsProject(r, p.ID) {
				continue
			}
			data.ProjectsList = append(data.ProjectsList, p.ID)
		}
	}
	data.HasTradingProjects = len(data.ProjectsList) > 0

	// Empty state: nothing the caller can see has trading enabled. Distinguish
	// "the deployment has trading projects but you can't access any" (a scope
	// problem) from "none are configured at all" (a setup gap).
	if !data.HasTradingProjects {
		data.ProjectID = ""
		data.NoAccessibleTrading = tradingEnabledTotal > 0
		s.render(w, "trading_dashboard.html", data)
		return
	}

	// Resolve the selection. An explicit ?project= must be both
	// accessible and trading-enabled; otherwise 403 (matches spend's
	// posture for explicitly-denied selections).
	if data.ProjectID != "" {
		if !api.RequestAllowsProject(r, data.ProjectID) {
			http.Error(w, "access denied to project", http.StatusForbidden)
			return
		}
		if !containsString(data.ProjectsList, data.ProjectID) {
			http.Error(w, "project does not have trading enabled", http.StatusForbidden)
			return
		}
	} else {
		data.ProjectID = data.ProjectsList[0]
	}

	project := s.lookupProject(data.ProjectID)
	if project == nil {
		// Listed a moment ago but gone now (config reload race). Render
		// the chrome without a panel rather than 500'ing.
		s.render(w, "trading_dashboard.html", data)
		return
	}

	now := time.Now().UTC()
	since := now.Add(-time.Duration(data.WindowDays) * 24 * time.Hour)
	data.Panel = s.buildTradingPanelWindow(r.Context(), project, since)

	// Live + DB fallback: when the broker is up but its portfolio leg
	// is unavailable, or the broker is unreachable entirely, fill the
	// account block from the most recent persisted snapshot.
	fallback := snapNone
	var snapAsOf time.Time
	if data.Panel.Enabled && !data.Panel.PortfolioReachable {
		snapAsOf, fallback = s.fillAccountFromSnapshot(r.Context(), project.ID, &data.Panel)
		if fallback == snapApplied {
			data.AccountFromSnapshot = true
			data.SnapshotAsOf = snapAsOf
		}
	}
	data.AccountStatus = tradingAccountStatus(data.Panel.Enabled, data.Panel.PortfolioReachable, fallback, data.SnapshotAsOf, now)

	// Trading Performance — compute realized round-trip P&L and equity
	// curve for the window. Best-effort; nil repos silently skip each step.
	var equityPts []tradingpnl.DailyPoint
	var trades []tradingpnl.ClosedTrade
	data.Perf, data.PerfChart, data.PerfR, equityPts, trades = s.buildTradingPerformance(r.Context(), project.ID, since, now)
	// GitHub #825: fills say side, trigger, task and P&L, from the same
	// pairing as the Performance section; orders are grouped by bracket.
	triggerOrders, ordersLoaded := s.triggerOrders(r.Context(), project.ID)
	data.Panel.RecentFills = annotateFills(data.Panel.RecentFills, triggerOrders, ordersLoaded, trades, project.Trading.EntryPolicy.LongOnly)
	data.Panel.RecentOrders = groupOrders(data.Panel.RecentOrders)
	data.VsBenchmarkSymbol, data.VsBenchmark = s.buildVsBenchmark(r.Context(), project, equityPts, since, now)
	// GitHub #1048: the entry signal looks back at least 30 days, whatever
	// the page window, or a 5-session outcome can never be known inside it.
	signalSince := since
	if floor := now.Add(-entrySignalLookback); floor.Before(signalSince) {
		signalSince = floor
	}
	data.EntrySignalDays = int(now.Sub(signalSince).Hours()/24 + 0.5)
	data.EntrySignal, data.HasEntrySignal = s.buildEntrySignal(r.Context(), project.ID, signalSince)
	data.EntrySignalRows = entrySignalRows(data.EntrySignal)
	data.Shadow, data.HasShadow = s.buildShadow(r.Context(), project.ID, since)
	for _, n := range data.PerfR.Unknown {
		data.PerfRUnknown += n
	}
	data.PerfRProfitFactor, data.PerfRAvgWinLoss = formatRSummary(data.PerfR)
	// Ratios on a handful of trades mislead (a 100% win rate on one trade);
	// under judgeMin they show "—" with the count (trading dashboard design,
	// amendment 2026-12-06). A profit factor with no losses is undefined,
	// a different reason from too few trades.
	data.PerfTrades = data.Perf.Wins + data.Perf.Losses
	data.PerfJudgeable = data.PerfTrades >= judgeMin
	data.SoakJudgeable = data.Panel.Soak.WindowDays >= judgeMin
	data.JudgeMin = judgeMin
	data.EventSummary = summarizeSafetyEvents(data.Panel.SafetyEvents)
	switch {
	case data.Perf.ProfitFactor == nil && data.Perf.GrossWonUSD > 0 && data.Perf.GrossLostUSD == 0:
		data.PerfProfitFactor = "undefined (no losses)"
	case data.Perf.ProfitFactor == nil:
		data.PerfProfitFactor = "—"
	case !data.PerfJudgeable:
		data.PerfProfitFactor = "—"
	default:
		data.PerfProfitFactor = fmt.Sprintf("%.2f", *data.Perf.ProfitFactor)
	}
	data.PerfChartBaseline = perfChartTop + perfChartH/2
	data.Headline = tradingHeadline(&data)

	s.render(w, "trading_dashboard.html", data)
}

// perfFillsPageSize is the page cap used when fetching fills for P&L
// computation. 10 000 covers ≈ 3 months of 100 trades/day at an aggressive
// pace; increase only if production trace shows truncation.
const perfFillsPageSize = 10_000

// buildTradingPerformance fetches fills + orders + snapshots for the project
// and computes the realized P&L performance + chart geometry.
//
// fillsSince = windowStart − 30 d grace, so cross-day open/close pairs match.
// Aggregate then filters closed trades to ExitAt ∈ [windowStart, now).
// All repo calls are nil-guarded so minimal / non-trading deployments render.
func (s *Server) buildTradingPerformance(
	ctx context.Context,
	projectID string,
	windowStart, now time.Time,
) (tradingpnl.Performance, perfChartData, tradingpnl.RSummary, []tradingpnl.DailyPoint, []tradingpnl.ClosedTrade) {
	fillsSince := windowStart.Add(-30 * 24 * time.Hour) // open-position grace

	// Step 1: load fills with extended lookback.
	var fills []*persistence.TradingFill
	if s.tradingFillRepo != nil {
		fCtx, fCancel := context.WithTimeout(ctx, 4*time.Second)
		defer fCancel()
		pid := projectID
		since := fillsSince
		rows, err := s.tradingFillRepo.List(fCtx, persistence.TradingFillFilter{
			ProjectID: &pid,
			Since:     &since,
			PageSize:  perfFillsPageSize,
		})
		if err == nil {
			fills = rows
		}
	}

	// Step 2: build sideByOrderID from the order repo.
	sideByOrderID := make(map[string]string)
	var orders []*persistence.TradingOrder
	if s.tradingOrderRepo != nil && len(fills) > 0 {
		oCtx, oCancel := context.WithTimeout(ctx, 4*time.Second)
		defer oCancel()
		pid := projectID
		since := fillsSince
		rows, err := s.tradingOrderRepo.List(oCtx, persistence.TradingOrderFilter{
			ProjectID: &pid,
			Since:     &since,
			PageSize:  perfFillsPageSize,
		})
		if err == nil {
			orders = rows
			for _, o := range orders {
				if o != nil {
					sideByOrderID[o.ID] = o.Action
				}
			}
		}
	}

	// Step 3: pair fills into closed trades + aggregate metrics.
	trades := tradingpnl.PairRoundTrips(fills, sideByOrderID)
	perf := tradingpnl.Aggregate(trades, windowStart, now)
	// Results in R per entry order (GitHub #597): the same trades and orders.
	rsum := tradingpnl.RStats(tradingpnl.EntryResults(trades, orders), windowStart, now)

	// Step 4: equity curve from snapshots.
	var equityPts []tradingpnl.DailyPoint
	if s.tradingSnapshotRepo != nil {
		sCtx, sCancel := context.WithTimeout(ctx, 4*time.Second)
		defer sCancel()
		snaps, err := s.tradingSnapshotRepo.ListSince(sCtx, projectID, windowStart, 0)
		if err == nil {
			equityPts = tradingpnl.EquityCurve(snaps, windowStart, now)
		}
	}

	// Step 5: merge realized daily series + equity series → chart geometry.
	merged := mergePerfDaily(perf.Daily, equityPts)
	chart := layoutPerfChart(merged)

	return perf, chart, rsum, equityPts, trades
}

// tradingSnapshotStaleAfter — the SOFT bound. A position snapshot older than
// this means the equity sampler (≈60s cadence) hasn't refreshed it, i.e. the
// broker has been unreachable for a while; the figures are getting old.
const tradingSnapshotStaleAfter = 15 * time.Minute

// tradingSnapshotExpiredAfter — the HARD bound. Past this the snapshot is so
// old the account figures must not be acted on; the UI raises a loud warning
// distinct from the soft "stale" hint. Well inside the
// tradingSnapshotRetentionWindow, so an expired-but-present row is normal
// after a long broker outage (not a retention artefact).
const tradingSnapshotExpiredAfter = 24 * time.Hour

// tradingSnapshotRetentionWindow is the lookback the snapshot fallback query
// uses (and the documented retention SLO it cross-references): vornik keeps
// ~30 days of position snapshots at the default sampler cadence, so a fallback
// older than this window simply won't be found. Named so the query and the SLO
// can't drift apart silently.
const tradingSnapshotRetentionWindow = 30 * 24 * time.Hour

// snapshotFallback is the structured outcome of the snapshot fallback attempt,
// so the UI can distinguish "no snapshot exists yet" from "the snapshot store
// could not be read" instead of collapsing both into a bare false.
type snapshotFallback int

const (
	// snapNone — no snapshot was applied because none exists in the retention
	// window (or the fallback was not attempted). The zero value.
	snapNone snapshotFallback = iota
	// snapApplied — a snapshot row was found and applied to the panel.
	snapApplied
	// snapUnavailable — the snapshot store is nil or the query errored; we
	// can't tell whether a snapshot exists. A vornik-storage problem, not a
	// broker one.
	snapUnavailable
)

// tradingAccountStatus classifies the account block's provenance so the
// operator can distinguish a live read, the freshness tier of a fallback
// snapshot, and — when there's no usable snapshot — whether none exists vs the
// store was unreadable. Returns "" when trading isn't enabled (the
// disabled/empty state owns that case).
func tradingAccountStatus(enabled, reachable bool, fb snapshotFallback, asOf time.Time, now time.Time) string {
	switch {
	case !enabled:
		return ""
	case reachable:
		return "live"
	case fb == snapApplied:
		switch age := now.Sub(asOf); {
		case age > tradingSnapshotExpiredAfter:
			return "snapshot_expired"
		case age > tradingSnapshotStaleAfter:
			return "snapshot_stale"
		default:
			return "snapshot_fresh"
		}
	case fb == snapUnavailable:
		return "snapshot_unavailable"
	default:
		return "no_snapshot"
	}
}

// lookupProject resolves a project by ID via the registry, nil-safe.
func (s *Server) lookupProject(id string) *registry.Project {
	if s.projectReg == nil {
		return nil
	}
	return s.projectReg.GetProject(id)
}

// formatRSummary renders the profit factors and the average win and loss of
// an R summary. A side with no trades reads "none", never a zero that looks
// like a result (GitHub #597).
func formatRSummary(r tradingpnl.RSummary) (profitFactor, avgWinLoss string) {
	profitFactor = "no losses"
	if r.ProfitFactorR != nil && r.ProfitFactorUSD != nil {
		profitFactor = fmt.Sprintf("%.2f in R, %.2f in $", *r.ProfitFactorR, *r.ProfitFactorUSD)
	}
	win, loss := "none", "none"
	if r.AvgWinR > 0 {
		win = fmt.Sprintf("%+.2fR", r.AvgWinR)
	}
	if r.AvgLossR < 0 {
		loss = fmt.Sprintf("%+.2fR", r.AvgLossR)
	}
	return profitFactor, win + " / " + loss
}

// buildVsBenchmark lines the book's daily equity change, on the strategy
// capital (the entry policy's max_gross_exposure_usd), up against the
// project's first benchmark symbol (GitHub #597). Empty when either is not
// configured or nothing is recorded yet.
func (s *Server) buildVsBenchmark(ctx context.Context, project *registry.Project, equity []tradingpnl.DailyPoint, since, now time.Time) (string, []tradingpnl.VsRow) {
	if s.tradingBenchmarkRepo == nil || project == nil || len(project.Trading.AnalysisEvidence.BenchmarkSymbols) == 0 {
		return "", nil
	}
	capital := project.Trading.EntryPolicy.MaxGrossExposureUSD
	symbol := project.Trading.AnalysisEvidence.BenchmarkSymbols[0]
	bCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	closes, err := s.tradingBenchmarkRepo.Range(bCtx, symbol, since.AddDate(0, 0, -5), now)
	if err != nil {
		return symbol, nil
	}
	return symbol, tradingpnl.VsBenchmark(equity, closes, capital)
}

// buildEntrySignal summarizes the entry funnel recorded in the window
// (GitHub #596). Measurement only.
func (s *Server) buildEntrySignal(ctx context.Context, projectID string, since time.Time) (tradingpnl.FunnelSummary, bool) {
	if s.tradingFunnelRepo == nil {
		return tradingpnl.FunnelSummary{}, false
	}
	fCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rows, err := s.tradingFunnelRepo.Since(fCtx, projectID, since)
	if err != nil {
		return tradingpnl.FunnelSummary{}, false
	}
	return tradingpnl.FunnelReport(rows), true
}

// entrySignalRow is one display row of the entry-signal block: the mean
// return per horizon, or "pending" while no outcome is known yet.
type entrySignalRow struct {
	Name    string
	Title   string // plain words (#825, funnelGroupTitle)
	N       int
	Cells   [3]entrySignalCell
	Touched string
}

// entrySignalCell is one horizon's mean move and how many outcomes it rests
// on (GitHub #1048: "known of total", or how many sessions it still needs).
type entrySignalCell struct {
	Mean  string
	Known string
}

// entrySignalLookback is the entry signal's shortest lookback (#1048): 30
// calendar days hold about 20 sessions, so the first ~15 have 5-session
// outcomes.
const entrySignalLookback = 30 * 24 * time.Hour

func entrySignalRows(sum tradingpnl.FunnelSummary) []entrySignalRow {
	rows := make([]entrySignalRow, 0, len(sum.Groups))
	for _, g := range sum.Groups {
		r := entrySignalRow{Name: g.Name, Title: funnelGroupTitle(g.Name), N: g.N, Touched: "pending"}
		for i, h := range persistence.FunnelHorizons {
			r.Cells[i] = entrySignalCell{Mean: "pending", Known: fmt.Sprintf("0 of %d", g.N)}
			if g.Known[i] > 0 {
				r.Cells[i] = entrySignalCell{Mean: fmt.Sprintf("%+.2f%%", 100*g.MeanRet[i]), Known: fmt.Sprintf("%d of %d", g.Known[i], g.N)}
			} else if need := h - (sum.Sessions - 1); need > 0 {
				r.Cells[i].Known = "needs " + plural(need, "more session", "more sessions")
			}
		}
		if g.Known[2] > 0 {
			r.Touched = fmt.Sprintf("%.0f%%", g.TouchedATR[2])
		}
		rows = append(rows, r)
	}
	return rows
}

// buildShadow summarizes the rule engine's shadow record in the window
// (GitHub #598). Measurement only.
func (s *Server) buildShadow(ctx context.Context, projectID string, since time.Time) (tradingpnl.ShadowSummary, bool) {
	if s.tradingShadowRepo == nil {
		return tradingpnl.ShadowSummary{}, false
	}
	sCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rows, err := s.tradingShadowRepo.Since(sCtx, projectID, since)
	if err != nil {
		return tradingpnl.ShadowSummary{}, false
	}
	return tradingpnl.ShadowReport(rows), true
}
