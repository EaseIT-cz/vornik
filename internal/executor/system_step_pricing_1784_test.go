package executor

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/stepoutcome"
)

// TestSystemStepPricing1784_HandlerNameIsNotAPricedModel pins GitHub #1784:
// a registered system handler such as text.readability is not a model, so
// recording its outcome must not ask the pricing table for its name (which
// fired the "no pricing entry — using default rate; add to pricing.yaml"
// warning). An unknown real model must still warn, exactly as before.
//
// Found at: unit (metrics label bucketing, reached from the system-step
// dispatch in workflow.go). Regression test at: unit, this test.
func TestSystemStepPricing1784_HandlerNameIsNotAPricedModel(t *testing.T) {
	var warned []string
	tab := metricsCov_loadTable(t, "known-model", pricing.Entry{
		InputUSDPerMillion:  1,
		OutputUSDPerMillion: 2,
	})
	tab.SetWarnHook(func(model string) { warned = append(warned, model) })

	reg := NewSystemHandlerRegistry()
	reg.Register(&recordingSystemHandler{name: "text.readability"})

	// WithSystemHandlers before WithPrometheusRegistry: the metrics
	// instance is created after the registry is wired, so the handler
	// set must reach Metrics regardless of option order.
	e := NewWithOptions(NewMockRuntime(), NewMockExecRepo(), NewMockArtifactRepo(),
		NewMockTaskRepo(), nil,
		WithSystemHandlers(reg),
		WithPricing(tab),
		WithPrometheusRegistry(prometheus.NewRegistry()),
	)
	require.NotNil(t, e.metrics)

	e.metrics.RecordFinalOutcome(stepoutcome.RoleSystem, "text.readability", string(stepoutcome.OK), "")
	assert.Empty(t, warned, "registered system handler must not trigger a pricing warning")

	// An unregistered name is not a known handler, so it still goes
	// through the catalog and warns (the set comes from the registry,
	// not a hard-coded list).
	e.metrics.RecordFinalOutcome(stepoutcome.RoleSystem, "text.unregistered", string(stepoutcome.OK), "")
	assert.Equal(t, []string{"text.unregistered"}, warned)

	// An unknown real model still warns exactly as before.
	e.metrics.RecordFinalOutcome("writer", "unknown-model-1784", string(stepoutcome.OK), "")
	assert.Equal(t, []string{"text.unregistered", "unknown-model-1784"}, warned)

	// A known model never warns.
	e.metrics.RecordFinalOutcome("writer", "known-model", string(stepoutcome.OK), "")
	assert.Len(t, warned, 2)
}
