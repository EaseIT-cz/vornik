package auditredact

import (
	"context"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// IntentVerdicts decorates a persistence.IntentVerdictRepository so the safety
// check of a tool call is stored without the secrets in the call (chat-audit
// retention and redaction design, amendment 2026-12-30, GitHub #1691). Always
// installed: a bypass carries a reason and counts every write.
type IntentVerdicts struct {
	inner    persistence.IntentVerdictRepository
	detector secrets.Detector
	audit    persistence.SecretRedactionAuditRepository
	logger   *zerolog.Logger

	bypassReason Reason
	metrics      *Metrics
}

// NewIntentVerdicts wraps inner. A nil detector stores rows unscanned and
// counts each write as skipped with reason detector_nil.
func NewIntentVerdicts(inner persistence.IntentVerdictRepository, detector secrets.Detector, audit persistence.SecretRedactionAuditRepository, logger *zerolog.Logger) *IntentVerdicts {
	return &IntentVerdicts{inner: inner, detector: detector, audit: audit, logger: logger}
}

// NewIntentVerdictsBypassed is the decorator installed when scanning is off or
// the detector failed to build: it scans nothing and counts every write.
func NewIntentVerdictsBypassed(inner persistence.IntentVerdictRepository, reason Reason, logger *zerolog.Logger) *IntentVerdicts {
	return &IntentVerdicts{inner: inner, bypassReason: reason, logger: logger}
}

// SetMetrics injects the shared census holder.
func (r *IntentVerdicts) SetMetrics(m *Metrics) { r.metrics = m }

// BypassReason reports why this decorator scans nothing, or ReasonNone.
func (r *IntentVerdicts) BypassReason() Reason {
	if r == nil {
		return ReasonNone
	}
	return r.bypassReason
}

// Inner returns the undecorated repository.
func (r *IntentVerdicts) Inner() persistence.IntentVerdictRepository { return r.inner }

// Insert redacts the call's arguments and stores the row. Unlike the other
// decorators it leaves the redacted arguments in v: the judge sends them to a
// second model, which must not get more than the row holds.
func (r *IntentVerdicts) Insert(ctx context.Context, v *persistence.IntentVerdict) error {
	if v == nil || r.detector == nil {
		r.skipped()
		return r.inner.Insert(ctx, v)
	}
	s := newTranscriptScan(r.detector, false)
	v.ToolArgs = verdictArguments(s, v.ToolArgs)
	r.scanned(ctx, v, s)
	return r.inner.Insert(ctx, v)
}

// UpdateLLMRefinement redacts the second model's reasoning, which can quote the
// call, and stores a copy. The other columns it writes are not free text.
func (r *IntentVerdicts) UpdateLLMRefinement(ctx context.Context, v *persistence.IntentVerdict) error {
	if v == nil || r.detector == nil {
		r.skipped()
		return r.inner.UpdateLLMRefinement(ctx, v)
	}
	clean := *v
	s := newTranscriptScan(r.detector, false)
	if v.LLMReasoning != nil {
		reason := s.text(*v.LLMReasoning)
		clean.LLMReasoning = &reason
	}
	r.scanned(ctx, v, s)
	return r.inner.UpdateLLMRefinement(ctx, &clean)
}

// ListRecent delegates unchanged: rows are stored redacted.
func (r *IntentVerdicts) ListRecent(ctx context.Context, projectID string, limit int) ([]*persistence.IntentVerdict, error) {
	return r.inner.ListRecent(ctx, projectID, limit)
}

func (r *IntentVerdicts) skipped() {
	reason := r.bypassReason
	if reason == ReasonNone {
		reason = ReasonDetectorNil
	}
	r.metrics.recordSeam(StoreIntentVerdicts, StatusSkipped, reason)
}

// scanned counts one scanned write and records what was replaced.
func (r *IntentVerdicts) scanned(ctx context.Context, v *persistence.IntentVerdict, s *transcriptScan) {
	if s.total() == 0 {
		r.metrics.recordSeam(StoreIntentVerdicts, StatusScanned, ReasonNone)
		return
	}
	if r.logger != nil {
		r.logger.Warn().Str("project_id", v.ProjectID).Str("tool", v.ToolName).Interface("by_type", s.counts).
			Str("checkpoint", secrets.CheckpointToolAudit).
			Msg("secrets: safety check of a tool call scanned — redacting before persist")
	}
	r.metrics.recordSeam(StoreIntentVerdicts, StatusRedacted, ReasonNone)
	recordEvents(ctx, r.audit, r.logger, deref(v.TaskID), s.counts, "secrets: recording safety-check redaction events failed")
}

// verdictArguments redacts a tool call's arguments: as JSON, every string, and
// the whole value under a secret-named key; otherwise as text.
func verdictArguments(s *transcriptScan, args string) string {
	return string(metadata(s, []byte(args)))
}

// RescanIntentVerdict applies the seam's rules to one stored row.
func RescanIntentVerdict(det secrets.Detector, sel Selector, args, reason string) (newArgs, newReason string, argsScan, reasonScan Rescan) {
	a := newSelectedScan(det, false, sel)
	b := newSelectedScan(det, false, sel)
	newArgs, newReason = verdictArguments(a, args), b.text(reason)
	return newArgs, newReason, a.result(), b.result()
}
