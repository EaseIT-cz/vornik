package api

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"vornik.io/vornik/internal/metriclabel"
	"vornik.io/vornik/internal/outputguard"
)

// APIMetrics holds Prometheus metrics for the HTTP API.
type APIMetrics struct {
	// Routes, when set, is the router whose registered patterns the path label
	// names (GitHub #1499). Set before the first request.
	Routes *http.ServeMux
	paths  metriclabel.Cap

	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	ActiveRequests  prometheus.Gauge

	// CostAttributionTotal counts cost-row writes labelled by
	// the AttributionSource that produced the project_id.
	// Operators dashboard this to see what fraction of their
	// billing rows come from the trustworthy key-bound path vs
	// the legacy header / fallback / anonymous paths — drives
	// the per-project-API-key migration backlog.
	CostAttributionTotal *prometheus.CounterVec

	// MCPResultGuardFindingsTotal counts outputguard findings on MCP tool
	// RESULTS, labelled by tool, severity, kind and RULE.
	//
	// `rule` names the pattern; `kind` names only its class, and kinds are not
	// unique — two patterns produce adversarial_url and two produce
	// encoded_payload. Without `rule` the soak below can say a class fired and
	// never which pattern did, which is exactly the question the deferred
	// prefilter work has to answer. Cardinality is the rule table plus this
	// deployment's configured credential corpus; the value never contains
	// matched content, so no user data reaches a label.
	//
	// Phase 1 of the ingress scan is detect-only, so this counter IS the
	// deliverable: it is the soak signal that decides whether phase 2 redacts,
	// and per `kind` rather than globally. A finding here is not yet an
	// incident — it is evidence about the false-positive rate of a rule class
	// on real third-party content.
	MCPResultGuardFindingsTotal *prometheus.CounterVec

	// MCPResultGuardScanSeconds is the per-call scan latency.
	//
	// Observed on EVERY scan, including clean ones: a no-finding scan still
	// runs the full rule set, and the latency floor is the number that
	// confirms or refutes the design's dev-host microbenchmark (~3 MB/s,
	// ~22ms for a 64KiB body). Putting this scan on the MCP path is the
	// decision the histogram exists to validate.
	MCPResultGuardScanSeconds *prometheus.HistogramVec

	// ExecutionsStuck is the current count of executions detected
	// stuck in RUNNING/PENDING past the watchdog threshold, labelled
	// by status. A gauge, not a counter: the doctor stuck-execution
	// scan is a point-in-time snapshot (the outcome-quality LLD's
	// watchdog), so each run SETs the count rather than accumulating.
	// The LLD names it vornik_executions_stuck (reconciled from the
	// earlier _total draft, which mis-suffixed a gauge — audit R13).
	ExecutionsStuck *prometheus.GaugeVec

	// ApprovalsTotal counts autonomy manual-approval resolutions,
	// labelled by project and decision ("approved" / "rejected").
	// vornik_autonomy_approvals_total — autonomy-approval-surface LLD §7
	// (was an optional/deferred metric; the approval surface shipped so
	// the counter is now registered at the resolve seam).
	ApprovalsTotal *prometheus.CounterVec

	// WebhookRelayReceivedTotal counts webhook deliveries received at the
	// job-tier mTLS relay ingress (/internal/v1/webhook-relay). The
	// always-on "the DMZ relay is forwarding to this worker" signal that was
	// missing — cluster-diagnostics LLD §3.3. vornik_webhook_relay_received_total.
	WebhookRelayReceivedTotal prometheus.Counter

	// WebhookRepoScopeTotal counts every generic-webhook delivery that reached
	// the repository-scope gate, by project, source and outcome (allowed,
	// dropped, no_repository, unrestricted): the four sum to the deliveries
	// examined, so "dropped" has its denominator (GitHub #407,
	// github-app-channel-design.md "Generic webhook sources: repository
	// scope"). vornik_webhook_repo_scope_total.
	WebhookRepoScopeTotal *prometheus.CounterVec

	// NodeHeartbeatReceivedTotal counts node-heartbeat upserts received at
	// the relay ingress (/internal/v1/node-heartbeat), labelled by the
	// reporting node's profile. The always-on "DMZ nodes are heartbeating"
	// signal. vornik_node_heartbeat_received_total{profile}.
	NodeHeartbeatReceivedTotal *prometheus.CounterVec

	// SupportReportGeneratedTotal counts support-report bundles the
	// daemon produced, labelled by mode ("task"/"window") and raw
	// ("true"/"false"). vornik_support_report_generated_total —
	// support-report-design.md §10.
	SupportReportGeneratedTotal *prometheus.CounterVec

	// SupportReportBytesTotal accumulates the daemon-side bundle size
	// (bytes streamed back), labelled by mode.
	// vornik_support_report_bytes_total.
	SupportReportBytesTotal *prometheus.CounterVec

	// BacklogDepositsTotal counts POST /api/v1/internal/backlog-deposit
	// outcomes, labelled by project and outcome. Outcome values:
	// accepted, duplicate (also covers the regression_required reject
	// reason — both are dedup-vs-existing-item hits), secret, cap,
	// cooldown, invalid (field validation failures). vornik_backlog_
	// deposits_total — autonomous-development-loop design C1.
	BacklogDepositsTotal *prometheus.CounterVec

	// LLMExchangeRecordFailedTotal counts exchanges the chat proxy could not
	// record for an opted-in execution, by reason: no_step (the image predates
	// the X-Vornik-Step-ID header), canonical, marshal, store.
	// vornik_llm_exchange_record_failed_total — llm-exchange record/replay
	// design §2.2.
	LLMExchangeRecordFailedTotal *prometheus.CounterVec

	// ChatProxyLengthCutoffsTotal counts chat-proxy responses that finished
	// with finish_reason "length" (cut off at the output cap), by role and
	// route model. Both labels are bounded by the calling project's swarm
	// (lengthCutoffLabels): an undeclared role or model is "other".
	// vornik_chat_proxy_length_cutoffs_total — GitHub #100,
	// 09-agent-runtime-contract.md §8.4 (amendment 2026-10-08).
	ChatProxyLengthCutoffsTotal *prometheus.CounterVec
	// ChatProxyStreamDisconnectsTotal counts streamed chat-proxy replies
	// whose client went away before the last frame, by role and model,
	// both bounded as the length-cutoff counter's are. Their spend is not
	// recorded (no final response), so this is where they show.
	// vornik_chat_proxy_stream_disconnects_total — GitHub #959, OpenAI chat
	// proxy design §8.2.
	ChatProxyStreamDisconnectsTotal *prometheus.CounterVec
}

// NewAPIMetrics creates and registers API metrics.
func NewAPIMetrics(reg *prometheus.Registry) *APIMetrics {
	m := &APIMetrics{
		RequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "requests_total",
			Help:      "Total HTTP API requests.",
		}, []string{"method", "path", "status"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "request_duration_seconds",
			Help:      "HTTP API request duration.",
			Buckets:   []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}, []string{"method", "path"}),
		ActiveRequests: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "active_requests",
			Help:      "Currently in-flight API requests.",
		}),
		CostAttributionTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "cost_attribution_total",
			Help:      "External-API cost rows grouped by attribution source. source labels: key-bound (DB-backed key, trustworthy), header (legacy X-Vornik-Project-ID — client-supplied, not trustworthy), scope (the only project the caller holds), fallback (daemon-wide pin), anonymous (_external sentinel). The key-bound fraction is the migration KPI — drive it to 100% to retire the legacy paths.",
		}, []string{"source"}),
		MCPResultGuardFindingsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "mcp_result_guard_findings_total",
			Help:      "outputguard findings on MCP tool RESULTS (ingress), by tool, severity, kind and rule. Phase 1 is DETECT-ONLY — a finding here did not alter the body the agent received. This is the soak signal for the phase-2 redaction decision, which is taken per kind: a class with a high false-positive rate on real third-party content must not be flipped to redact. The rule label names the individual pattern, since kinds are shared by more than one — it is what tells you WHICH pattern is noisy, and it is the input to the prefilter decision. Zero rows for a busy deployment means the scan is not wired, not that nothing was found.",
		}, []string{"tool", "severity", "kind", "rule"}),
		MCPResultGuardScanSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "vornik",
			Subsystem: "api",
			Name:      "mcp_result_guard_scan_seconds",
			Help:      "Per-call outputguard scan latency over MCP tool results, observed on every scan including clean ones. The scan is linear in body size at roughly 3 MB/s (dev-host benchmark 2026-08-26: ~22ms for 64KiB), and this histogram is what turns that microbenchmark into a real distribution before the scan becomes load-bearing.",
			Buckets:   []float64{0.0005, 0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1},
		}, []string{"tool"}),
		ExecutionsStuck: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "",
			Name:      "executions_stuck",
			Help:      "Executions detected stuck in RUNNING/PENDING past the watchdog threshold, by status. Set on each doctor stuck-execution scan.",
		}, []string{"status"}),
		ApprovalsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "autonomy",
			Name:      "approvals_total",
			Help:      "Autonomy manual-approval resolutions, by project and decision (approved/rejected).",
		}, []string{"project", "decision"}),
		WebhookRelayReceivedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "webhook_relay_received_total",
			Help:      "Webhook deliveries received at the job-tier mTLS relay ingress (the DMZ relay forwarding to this worker).",
		}),
		WebhookRepoScopeTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "webhook_repo_scope_total",
			Help:      "Generic-webhook deliveries examined by the repository-scope gate, by project, source and outcome (allowed, dropped, no_repository, unrestricted).",
		}, []string{"project", "source", "outcome"}),
		NodeHeartbeatReceivedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "node_heartbeat_received_total",
			Help:      "Node-heartbeat upserts received at the relay ingress, by reporting node profile.",
		}, []string{"profile"}),
		SupportReportGeneratedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "support_report_generated_total",
			Help:      "Support-report bundles generated by the daemon, by mode (task/window) and raw (true/false).",
		}, []string{"mode", "raw"}),
		SupportReportBytesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "support_report_bytes_total",
			Help:      "Total bytes of support-report bundles streamed by the daemon, by mode.",
		}, []string{"mode"}),
		LLMExchangeRecordFailedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "llm_exchange_record_failed_total",
			Help:      "Agent-step model exchanges the chat proxy could not record for an opted-in execution, by reason.",
		}, []string{"reason"}),
		ChatProxyLengthCutoffsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat_proxy",
			Name:      "length_cutoffs_total",
			Help:      "Chat-proxy responses cut off at the output cap (finish_reason length), by role and model.",
		}, []string{"role", "model"}),
		ChatProxyStreamDisconnectsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat_proxy",
			Name:      "stream_disconnects_total",
			Help:      "Streamed chat-proxy replies whose client went away before the last frame, by role and model.",
		}, []string{"role", "model"}),
		BacklogDepositsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Name:      "backlog_deposits_total",
			Help:      "backlog-deposit endpoint outcomes, by project and outcome (accepted/duplicate/secret/cap/cooldown/invalid).",
		}, []string{"project", "outcome"}),
	}
	reg.MustRegister(m.RequestsTotal, m.RequestDuration, m.ActiveRequests, m.CostAttributionTotal, m.ExecutionsStuck, m.ApprovalsTotal, m.WebhookRelayReceivedTotal, m.WebhookRepoScopeTotal, m.NodeHeartbeatReceivedTotal, m.SupportReportGeneratedTotal, m.SupportReportBytesTotal, m.BacklogDepositsTotal, m.MCPResultGuardFindingsTotal, m.MCPResultGuardScanSeconds, m.LLMExchangeRecordFailedTotal, m.ChatProxyLengthCutoffsTotal, m.ChatProxyStreamDisconnectsTotal)
	return m
}

// RecordBacklogDeposit bumps the per-project/outcome backlog-deposit
// counter. Nil-safe (the metrics registry is optional; the endpoint
// still works without it).
func (m *APIMetrics) RecordBacklogDeposit(project, outcome string) {
	if m == nil || m.BacklogDepositsTotal == nil {
		return
	}
	if project == "" {
		project = "unknown"
	}
	m.BacklogDepositsTotal.WithLabelValues(project, outcome).Inc()
}

// RecordWebhookRelayReceived bumps the relay-ingress receipt counter. Nil-safe
// (the metrics registry is optional; handlers still work without it).
func (m *APIMetrics) RecordWebhookRelayReceived() {
	if m == nil || m.WebhookRelayReceivedTotal == nil {
		return
	}
	m.WebhookRelayReceivedTotal.Inc()
}

// RecordWebhookRepoScope counts one delivery examined by the webhook
// repository-scope gate. Nil-safe.
func (m *APIMetrics) RecordWebhookRepoScope(project, source, outcome string) {
	if m == nil || m.WebhookRepoScopeTotal == nil {
		return
	}
	m.WebhookRepoScopeTotal.WithLabelValues(project, source, outcome).Inc()
}

// RecordNodeHeartbeatReceived bumps the heartbeat-receipt counter for a
// reporting node's profile. Nil-safe.
func (m *APIMetrics) RecordNodeHeartbeatReceived(profile string) {
	if m == nil || m.NodeHeartbeatReceivedTotal == nil {
		return
	}
	if profile == "" {
		profile = "unknown"
	}
	m.NodeHeartbeatReceivedTotal.WithLabelValues(profile).Inc()
}

// SetExecutionsStuck records the current stuck-execution count per
// status from one watchdog scan. The map carries every status the scan
// observed so a status that dropped to zero is reset (the caller passes
// 0 for previously-seen statuses with no current stuck rows). Nil-safe.
func (m *APIMetrics) SetExecutionsStuck(byStatus map[string]int) {
	if m == nil || m.ExecutionsStuck == nil {
		return
	}
	for status, n := range byStatus {
		m.ExecutionsStuck.WithLabelValues(status).Set(float64(n))
	}
}

// RecordCostAttribution bumps the per-source counter on every
// cost-row write the chat-proxy + audit paths emit. Nil-safe
// (the wiring is optional; tests without a metrics registry
// still record rows but skip the counter).
func (m *APIMetrics) RecordCostAttribution(source AttributionSource) {
	if m == nil {
		return
	}
	m.CostAttributionTotal.WithLabelValues(string(source)).Inc()
}

// Middleware returns an HTTP middleware that records request metrics.
func (m *APIMetrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		m.ActiveRequests.Inc()

		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)

		m.ActiveRequests.Dec()
		method, path := methodLabel(r.Method), m.pathLabel(r)
		status := strconv.Itoa(sw.status)
		m.RequestsTotal.WithLabelValues(method, path, status).Inc()
		m.RequestDuration.WithLabelValues(method, path).Observe(time.Since(start).Seconds())
	})
}

// methodLabel is the request's method, or "other" for one the caller made up.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	}
	return metriclabel.Other
}

// pathLabel names the route a request reached. The middleware also sees
// requests nobody signed in for, so nothing of the path is copied unless it is
// known: the registered pattern, and below it the words in routeWords
// (GitHub #1499).
func (m *APIMetrics) pathLabel(r *http.Request) string {
	if m.Routes == nil {
		return m.paths.Value(normalizePath(r.URL.Path))
	}
	_, pattern := m.Routes.Handler(r)
	if _, after, ok := strings.Cut(pattern, " "); ok { // "GET /path"
		pattern = after
	}
	if pattern == "" || pattern == "/" {
		return metriclabel.Other
	}
	label := strings.TrimRight(pattern, "/")
	if rest, ok := strings.CutPrefix(r.URL.Path, pattern); ok && strings.HasSuffix(pattern, "/") {
		for i, seg := range strings.Split(strings.Trim(rest, "/"), "/") {
			switch {
			case seg == "":
			case i > 0 && routeWords[seg]:
				label += "/" + seg
			case !strings.HasSuffix(label, "/{id}/{id}"): // a long tail adds nothing
				label += "/{id}"
			}
		}
	}
	return m.paths.Value(label)
}

// routeWords are the parts of a path that the handlers of a registered prefix
// tell apart themselves. A word that is missing here shows as {id}.
var routeWords = func() map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.Fields(`amend answer api approve archive artifacts audit.csv autonomy call cancel
		close config delete-now diff-part doctor enable epochs evaluations events executions explain extract
		feedback fetch forge fork-from-step gist health hints issues keys live logs mcp memory messages missions
		pause providers quarantine query ratelimit-status rating reject resume retry retry-from-step rollback
		rollbacks search skills spend.csv summarize summary tasks tasks.csv tools unarchive verify webhooks
		info refs git-upload-pack git-receive-pack`) {
		words[w] = true
	}
	return words
}()

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Unwrap exposes the wrapped writer to http.ResponseController, so a
// handler's per-request write deadline reaches the connection (GitHub #908).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush forwards to the wrapped writer if it supports the
// interface. Required for SSE log streaming and the
// /ui/tasks/<id>/logs/stream endpoint to flush each chunk
// instead of buffering.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack forwards to the wrapped writer so connection-upgrade
// paths (WebSocket on /api/v1/executions/{id}/live) can take
// over the underlying TCP connection. Without this, the metrics
// middleware silently breaks every WebSocket handler in the
// router — discovered 2026-05-23 when /api/v1/executions/
// {id}/live started returning 501 "Not Implemented" after the
// livePub wiring fix made the route reachable.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errStatusWriterNoHijack
}

var errStatusWriterNoHijack = errors.New("api metrics: wrapped ResponseWriter does not support Hijack")

// normalizePath collapses dynamic path segments to reduce label cardinality.
// Known patterns are replaced by canonical forms; all others are returned as-is
// (truncated to 80 chars as a safety net).
//
// Examples:
//
//	/api/v1/projects/my-project/tasks/task-abc123            → /api/v1/projects/{id}/tasks/{id}
//	/api/v1/projects/my-project/tasks/task-abc123/cancel     → /api/v1/projects/{id}/tasks/{id}/cancel
//	/api/v1/projects/my-project/tasks                        → /api/v1/projects/{id}/tasks
//	/api/v1/projects/my-project/executions                   → /api/v1/projects/{id}/executions
//	/api/v1/executions/exec-abc123                           → /api/v1/executions/{id}
//	/api/v1/executions/exec-abc123/pause                     → /api/v1/executions/{id}/pause
func normalizePath(path string) string {
	// Strip trailing slash for matching
	p := strings.TrimRight(path, "/")

	if after, ok := stripPrefix(p, "/api/v1/projects/"); ok {
		// Find next segment boundary
		slash := strings.Index(after, "/")
		if slash < 0 {
			return "/api/v1/projects/{id}"
		}
		rest := after[slash:]
		// /api/v1/projects/{id}/tasks/{id}/action
		if after2, ok2 := stripPrefix(rest, "/tasks/"); ok2 {
			slash2 := strings.Index(after2, "/")
			if slash2 < 0 {
				return "/api/v1/projects/{id}/tasks/{id}"
			}
			return "/api/v1/projects/{id}/tasks/{id}" + after2[slash2:]
		}
		// /api/v1/projects/{id}/tasks or /api/v1/projects/{id}/executions
		return "/api/v1/projects/{id}" + rest
	}

	if after, ok := stripPrefix(p, "/api/v1/executions/"); ok {
		slash := strings.Index(after, "/")
		if slash < 0 {
			return "/api/v1/executions/{id}"
		}
		return "/api/v1/executions/{id}" + after[slash:]
	}

	if len(p) > 80 {
		return p[:80]
	}
	return p
}

func stripPrefix(s, prefix string) (string, bool) {
	if strings.HasPrefix(s, prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// RecordMCPResultGuard records one ingress scan of an MCP tool result.
//
// Nil-safe: the metrics registry is optional and the scan must still run (and
// still be harmless) without it.
//
// Every scan contributes a duration; only findings contribute counts. That
// asymmetry is deliberate — the latency question ("what does this cost on the
// real fleet?") needs the clean scans, and the false-positive question ("should
// phase 2 redact this kind?") needs only the findings.
func (m *APIMetrics) RecordMCPResultGuard(tool string, rep outputguard.Report, d time.Duration) {
	if m == nil {
		return
	}
	if tool == "" {
		tool = "unknown"
	}
	if m.MCPResultGuardScanSeconds != nil {
		m.MCPResultGuardScanSeconds.WithLabelValues(tool).Observe(d.Seconds())
	}
	if m.MCPResultGuardFindingsTotal == nil {
		return
	}
	for _, f := range rep.Findings {
		// A Finding built before the Rule field existed carries the zero value.
		// Label it explicitly rather than emitting an empty label, which reads
		// as a scrape bug rather than as an unattributed finding.
		rule := f.Rule
		if rule == "" {
			rule = "unattributed"
		}
		m.MCPResultGuardFindingsTotal.WithLabelValues(tool, string(f.Severity), string(f.Kind), rule).Inc()
	}
}

// RecordLLMExchangeRecordFailed bumps the recorder's failure counter; nil-safe
// so a Server built without metrics (tests) records nothing.
func (m *APIMetrics) RecordLLMExchangeRecordFailed(reason string) {
	if m == nil || m.LLMExchangeRecordFailedTotal == nil {
		return
	}
	m.LLMExchangeRecordFailedTotal.WithLabelValues(reason).Inc()
}

// RecordChatProxyLengthCutoff counts one response cut off at the output cap;
// nil-safe so a server built without metrics still serves.
func (m *APIMetrics) RecordChatProxyLengthCutoff(role, model string) {
	if m == nil || m.ChatProxyLengthCutoffsTotal == nil {
		return
	}
	m.ChatProxyLengthCutoffsTotal.WithLabelValues(role, model).Inc()
}

// RecordChatProxyStreamDisconnect counts one streamed reply whose client went
// away before the last frame; nil-safe so a server built without metrics
// still serves.
func (m *APIMetrics) RecordChatProxyStreamDisconnect(role, model string) {
	if m == nil || m.ChatProxyStreamDisconnectsTotal == nil {
		return
	}
	m.ChatProxyStreamDisconnectsTotal.WithLabelValues(role, model).Inc()
}
