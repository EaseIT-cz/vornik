package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/ui"
)

// GitHub #1379: the page offers the models that a provider lists and that a
// mission accepts. A priced model nobody serves, and a served one that a start
// would refuse, are not offered.
func TestMissionFacts1379_ModelsThatCanBeSaved(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pricing.yaml")
	require.NoError(t, os.WriteFile(file, []byte(`models:
  paid-m: { input: 0.3, output: 1.2 }
  own-m: { input: 0.1, output: 0.2, notional: true }
  nobody-serves-m: { input: 1, output: 1 }
`), 0o600))
	table, err := pricing.Load(file)
	require.NoError(t, err)
	c := &Container{Config: &config.Config{}, pricingTable: table}
	c.Config.Chat.Model = "paid-m"
	c.Config.TaintLineage.IncludeSubtasks = true
	c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{"limited-m": {ContextSize: 1000}}
	require.Equal(t, []ui.MissionModel{
		{ID: "limited-m"},
		{ID: "own-m", Priced: true, In: 0.1, Out: 0.2, SelfHosted: true},
		{ID: "paid-m", Priced: true, In: 0.3, Out: 1.2},
	}, c.missionModels([]string{"limited-m", "own-m", "paid-m", "unknown-m"}))

	facts := c.missionFacts()
	require.Equal(t, "paid-m", facts.ChatModel)
	require.True(t, facts.IncludeSubtasks)
	require.Empty(t, facts.Models(context.Background()), "no chat provider: the field stays free text")
	channel, to := facts.Messages(t.Context(), "p")
	require.Empty(t, channel)
	require.Empty(t, to)
}
