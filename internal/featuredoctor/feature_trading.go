package featuredoctor

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"vornik.io/vornik/internal/version"
)

// tradingFeature validates the trading equity time-series for every
// trading-enabled project. Unlike other features it has no config gate —
// trading is enabled per-project via a `broker` MCP server, not a global key —
// so gatesOn is always true and the Verify check (which summarizes per-project
// series findings) always runs. Surface-only: the result shows on the doctor
// page; the adapter also emits a metric + log. See
// https://docs.vornik.io
func tradingFeature() Feature {
	return Feature{
		ID:      "trading-series",
		Title:   "Trading time-series integrity",
		Summary: "Validates the equity-sampler snapshot series per trading-enabled project: sample-cadence gaps, duplicate timestamps, staleness, and implausible values.",
		LLDRef:  "https://docs.vornik.io",
		DocRef:  "docs/public/features/trading-series.md",
		Edition: version.EditionEnterprise,
		Verify:  verifyTradingSeries,
		Apply:   ReloadHot,
	}
}

func verifyTradingSeries(ctx context.Context, d Deps) PrereqResult {
	if d.Trading == nil {
		// Graceful skip in minimal deployments (no trading repos wired).
		return PrereqResult{OK: true, Detail: "trading-series probe not wired (no trading data sources)"}
	}
	rep, err := d.Trading.ValidateSeries(ctx)
	findings := rep.Findings
	if err != nil {
		return PrereqResult{
			OK:          false,
			Detail:      "series validation failed: " + err.Error(),
			Remediation: "check the trading snapshot repository / DB connectivity",
		}
	}
	ledger := ledgerSummary(rep) + sleeveSummary(rep)
	if len(findings) == 0 {
		return PrereqResult{OK: true, Detail: "trading series healthy (no anomalies); " + ledger}
	}
	return PrereqResult{
		OK:          false,
		Detail:      summarizeFindings(findings) + "; " + ledger,
		Remediation: "inspect the equity sampler (5-min cadence, leader-gated) and the broker connection; a stale or gappy series usually means the sampler or IB Gateway was down. out_of_bounds / non_monotonic indicate a data-integrity bug worth a closer look. ledger_divergence: the fill ledger disagrees with the broker's holdings; historical gaps are repaired by https://docs.vornik.io (operator-gated). sleeve_orphan: the account holds a symbol no sleeve's allowed_symbols lists, so no project can trade it; put it back in a list (https://docs.vornik.io §3).",
	}
}

// ledgerSummary states what the fill-ledger comparison examined (#822): the
// denominator, published whether or not anything diverged.
func ledgerSummary(rep TradingSeriesReport) string {
	if !rep.LedgerWired {
		return "ledger not compared (no fill or order repository wired)"
	}
	s := fmt.Sprintf("ledger compared %d symbols in %d projects", rep.LedgerSymbols, rep.LedgerProjects)
	if len(rep.LedgerSkipped) > 0 {
		s += "; not compared: " + strings.Join(rep.LedgerSkipped, ", ")
	}
	return s
}

// sleeveSummary states what the sleeve orphan pass examined (#1160), or
// nothing when no account has a sleeve.
func sleeveSummary(rep TradingSeriesReport) string {
	if rep.SleeveAccounts == 0 && len(rep.SleeveSkipped) == 0 {
		return ""
	}
	s := fmt.Sprintf("; sleeves: %d held symbols checked in %d accounts", rep.SleeveSymbols, rep.SleeveAccounts)
	if len(rep.SleeveSkipped) > 0 {
		s += "; not checked: " + strings.Join(rep.SleeveSkipped, ", ")
	}
	return s
}

// summarizeFindings renders a stable, readable one-liner: per-code counts plus
// the first few concrete examples.
func summarizeFindings(findings []TradingSeriesFinding) string {
	byCode := map[string]int{}
	for _, f := range findings {
		byCode[f.Code]++
	}
	codes := make([]string, 0, len(byCode))
	for c := range byCode {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	parts := make([]string, 0, len(codes))
	for _, c := range codes {
		parts = append(parts, fmt.Sprintf("%s×%d", c, byCode[c]))
	}

	const maxExamples = 3
	examples := make([]string, 0, maxExamples)
	for _, f := range findings {
		if len(examples) >= maxExamples {
			break
		}
		examples = append(examples, fmt.Sprintf("%s/%s: %s", f.ProjectID, f.Code, f.Detail))
	}
	more := ""
	if len(findings) > maxExamples {
		more = fmt.Sprintf(" (+%d more)", len(findings)-maxExamples)
	}
	return fmt.Sprintf("%d anomaly(ies) [%s] — %s%s",
		len(findings), strings.Join(parts, ", "), strings.Join(examples, "; "), more)
}
