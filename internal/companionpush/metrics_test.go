package companionpush

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetrics(t *testing.T) {
	var nilM *Metrics
	nilM.Record("task", "delivered")
	nilM.Attach(prometheus.NewRegistry())
	m := NewMetrics()
	m.Record("task", "delivered") // unattached: no-op
	reg := prometheus.NewRegistry()
	m.Attach(reg)
	m.Attach(reg) // idempotent
	m.Record("action", "refused")
	m.Record("action", "refused")
	if got := testutil.ToFloat64(m.total.WithLabelValues("action", "refused")); got != 2 {
		t.Fatalf("action/refused = %v", got)
	}
	// GitHub #1278: since #1149 the give-up is recorded and survives a
	// restart (TestPass_AbandonsAfterTenPassesAndStaysAbandonedAcrossARestart_1149).
	mfs, err := reg.Gather()
	if err != nil || len(mfs) == 0 {
		t.Fatalf("gather: %d families, %v", len(mfs), err)
	}
	for _, mf := range mfs {
		if strings.Contains(mf.GetHelp(), "until it restarts") {
			t.Errorf("%s: help says a restart retries an abandoned push: %s", mf.GetName(), mf.GetHelp())
		}
	}
}
