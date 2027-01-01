package ratelimit

import (
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// GitHub #1499: each client address became a label in /metrics and, once
// limited, a ring in memory, and neither was ever dropped. An address is also
// personal data. Nothing reads either by address. Found at: review.
func TestMetrics1499_AnAddressIsNoLabelAndNoRing(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	for i := 0; i < 100; i++ {
		m.Observe(ScopeIP, fmt.Sprintf("192.0.2.%d", i), KeyDecision{Blocked: true})
	}
	m.Observe(ScopeAPIKey, "key", KeyDecision{Blocked: true, RemainingTokens: 1})
	if n := testutil.CollectAndCount(m.RemainingTokens); n != 1 {
		t.Errorf("remaining_tokens has %d series, want the key's alone", n)
	}
	if len(m.events) != 1 {
		t.Errorf("%d rings are kept, want the key's alone", len(m.events))
	}
	if n := testutil.ToFloat64(m.DecisionsTotal.WithLabelValues(ScopeIP, OutcomeBlock)); n != 100 {
		t.Errorf("%v address decisions counted, want 100", n)
	}
}
