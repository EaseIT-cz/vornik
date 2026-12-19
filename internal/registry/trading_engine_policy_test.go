package registry

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/trading/rules"
)

// GitHub #716: the engine takes the regime threshold from the project.
// (Moved from the executor with EnginePolicy, GitHub #1169.)
func TestEnginePolicy_TakesTheProjectThreshold_716(t *testing.T) {
	p := &Project{}
	if got := p.Trading.EnginePolicy().BlockLongAtScore; got != -1 {
		t.Fatalf("unset: %d, want -1", got)
	}
	v := -2
	p.Trading.Regime.BlockLongAtScore = &v
	if got := p.Trading.EnginePolicy().BlockLongAtScore; got != -2 {
		t.Fatalf("set: %d, want -2", got)
	}
}

// GitHub #1158 (trading entry-policy design, Amendment 2026-12-17): the
// recovery trial is on only for a paper project that asks for it.
func TestEnginePolicyRecoveryTrialIsPaperOnly_1158(t *testing.T) {
	for _, tc := range []struct {
		name, mode, authority string
		trial, want           bool
	}{
		{"off by default", "paper", "engine", false, false},
		{"paper trial", "paper", "engine", true, true},
		{"live account", "live", "engine", true, false},
		{"mode unset", "", "engine", true, false},
		{"shadow", "paper", "shadow", true, false},
	} {
		p := &Project{}
		p.Trading.Mode, p.Trading.Rules = tc.mode, TradingRules{Authority: tc.authority, RecoveryTrial: tc.trial}
		pol := p.Trading.EnginePolicy()
		if tc.want {
			assert.Equal(t, rules.SPYGateRecovery20, pol.SPYGate, tc.name)
			assert.Equal(t, rules.RecoverySizing{StopATRMultiple: 1.5, RiskFraction: 0.5}, pol.Recovery, tc.name)
			continue
		}
		assert.Empty(t, pol.SPYGate, tc.name)
		assert.Zero(t, pol.Recovery, tc.name)
	}
}

// GitHub #1169: the engine's caps are the project's entry policy.
func TestEngineCapsAreTheEntryPolicy_1169(t *testing.T) {
	p := &Project{}
	ep := &p.Trading.EntryPolicy
	ep.MaxRiskUSD, ep.MaxEntriesPerTick, ep.MaxPositions, ep.MaxGrossExposureUSD, ep.DailyLossPauseUSD = 75, 2, 8, 15000, 150
	assert.Equal(t, rules.Caps{MaxRiskUSD: 75, MaxEntriesPerTick: 2, MaxPositions: 8, MaxGrossExposureUSD: 15000, DailyLossPauseUSD: 150},
		p.Trading.EngineCaps())
}
