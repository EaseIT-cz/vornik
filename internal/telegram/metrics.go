package telegram

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds Prometheus metrics for the Telegram bot.
type Metrics struct {
	MessagesReceived prometheus.Counter
	MessagesSent     *prometheus.CounterVec
	ToolCallsTotal   *prometheus.CounterVec
	RateLimitsHit    prometheus.Counter
	// TurnsRefused counts messages answered "still working" because their
	// chat already had maxWaitingTurns turns waiting (GitHub #369).
	TurnsRefused   prometheus.Counter
	ActiveSessions prometheus.Gauge
	MessageLatency prometheus.Histogram
}

// NewMetrics creates and registers Telegram metrics.
func NewMetrics(reg *prometheus.Registry) *Metrics {
	m := &Metrics{
		// No label: a sender's id is personal data, and /metrics is open by
		// default (GitHub #1542).
		MessagesReceived: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "messages_received_total",
			Help:      "Total messages received from Telegram users.",
		}),
		MessagesSent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "messages_sent_total",
			Help:      "Total messages sent to Telegram users.",
		}, []string{"status"}), // success, error
		ToolCallsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "tool_calls_total",
			Help:      "Total tool calls executed by the bot.",
		}, []string{"tool"}),
		RateLimitsHit: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "rate_limits_hit_total",
			Help:      "Total messages rejected due to rate limiting.",
		}),
		TurnsRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "turns_refused_total",
			Help:      fmt.Sprintf("Messages refused because their chat already had %d turns waiting (GitHub #369).", maxWaitingTurns),
		}),
		ActiveSessions: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "active_sessions",
			Help:      "Current number of active conversation sessions.",
		}),
		MessageLatency: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "vornik",
			Subsystem: "telegram",
			Name:      "message_processing_seconds",
			Help:      "Time to process a user message (LLM call + tool execution).",
			Buckets:   []float64{0.5, 1, 2, 5, 10, 30, 60, 120},
		}),
	}
	reg.MustRegister(m.MessagesReceived, m.MessagesSent, m.ToolCallsTotal,
		m.RateLimitsHit, m.TurnsRefused, m.ActiveSessions, m.MessageLatency)
	return m
}
