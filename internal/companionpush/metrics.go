package companionpush

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics holds vornik_companion_push_total (design §7a). Created before the
// observability registry exists and attached later; nil-safe and a no-op
// until attached.
type Metrics struct {
	mu    sync.Mutex
	total *prometheus.CounterVec
	// subs is vornik_companion_subscription_push_total (GitHub #1115).
	subs *prometheus.CounterVec
}

// NewMetrics returns an unattached holder.
func NewMetrics() *Metrics { return &Metrics{} }

// Attach registers the counter once; later calls are no-ops.
func (m *Metrics) Attach(registerer prometheus.Registerer) {
	if m == nil || registerer == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.total != nil {
		return
	}
	m.total = promauto.With(registerer).NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik",
		Subsystem: "companion",
		Name:      "push_total",
		Help: "Companion push outcomes by kind (task|action) and result: delivered, failed (the " +
			"receiver answered non-2xx or the connection failed; retried next pass), refused (the " +
			"reach guard: not public and not in the project's companion_push.allowed_cidrs), and " +
			"abandoned (10 failed passes; recorded, so a restart does not retry it; a later state is sent).",
	}, []string{"kind", "result"})
	m.subs = promauto.With(registerer).NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik",
		Subsystem: "companion",
		Name:      "subscription_push_total",
		Help: "Companion event-subscription pushes (GitHub #1115) by event kind (approval|action|run|inbox|" +
			"credential|connection, none for a gap, or skipped for events the key may not see) and result: delivered, failed (non-2xx or no connection; " +
			"retried next pass, the subscription stalls), refused (the reach guard), gap (events lost to " +
			"retention were named to the subscriber), and store_failed (the cursor write failed; a delivered " +
			"event is sent again next pass, skipped events are passed over again).",
	}, []string{"kind", "result"})
}

// Record counts one outcome.
func (m *Metrics) Record(kind, result string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	c := m.total
	m.mu.Unlock()
	if c != nil {
		c.WithLabelValues(kind, result).Inc()
	}
}

// RecordSubscription counts one subscription push outcome.
func (m *Metrics) RecordSubscription(kind, result string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	c := m.subs
	m.mu.Unlock()
	if c != nil {
		c.WithLabelValues(kind, result).Inc()
	}
}
