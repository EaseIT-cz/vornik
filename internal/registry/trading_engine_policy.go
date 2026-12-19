package registry

import "vornik.io/vornik/internal/trading/rules"

// EnginePolicy is the engine's policy for this project: the default policy
// with the floor's own settings, so the floor is never stricter than the
// engine: the regime threshold (GitHub #716), the minimum total and the
// regime panel counts (GitHub #717). The recovery trial (GitHub #1158) is
// added only on a paper project: the mode is checked here as well as at
// load. The executor and the account replay both read it (GitHub #1169).
func (t ProjectTrading) EnginePolicy() rules.Policy {
	pol := rules.DefaultPolicy()
	pol.BlockLongAtScore = t.Regime.LongBlockScore()
	if n := t.Scorecard.MinEntryTotal; n > 0 {
		pol.MinTotal = n
	}
	if len(t.Regime.MinComponentCount) > 0 {
		pol.RegimePanel = t.Regime.MinComponentCount
	}
	if r := t.Rules; r.RecoveryTrial && r.EngineDecides() && t.Mode == "paper" {
		pol.SPYGate = rules.SPYGateRecovery20
		pol.Recovery = rules.RecoverySizing{StopATRMultiple: 1.5, RiskFraction: 0.5}
	}
	return pol
}

// EngineCaps projects the project's entry policy onto the engine's caps.
func (t ProjectTrading) EngineCaps() rules.Caps {
	ep := t.EntryPolicy
	return rules.Caps{MaxRiskUSD: ep.MaxRiskUSD, MaxEntriesPerTick: ep.MaxEntriesPerTick,
		MaxPositions: ep.MaxPositions, MaxGrossExposureUSD: ep.MaxGrossExposureUSD, DailyLossPauseUSD: ep.DailyLossPauseUSD}
}
