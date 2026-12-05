package executor

import (
	"errors"
	"testing"
)

// GitHub #1014 (model-health breaker design, amendment 2026-12-05): a
// template rejection is not retried on the infra ladder, and it still takes
// the role's model-fallback hop, since a different model, with a different
// template, is the one input that changes. Both the proxy's code (topology 2)
// and a direct call's raw server text (topology 1) count; the log tail does
// not.
// Found at: e2e-lane (the qwen4 bench). Regression test at: unit. Lower
// because: both decisions are pure functions of the error text.
func TestTemplateRejection1014_ExecutorClassification(t *testing.T) {
	proxy := errors.New("agent reported FAILED status: TEMPLATE_REJECTED: the model server's chat template refused the request")
	direct := errors.New("agent reported FAILED status: HTTP 500: Error: Jinja Exception: Conflicting thinking settings: enable_thinking=false with reasoning_effort=low")
	for name, err := range map[string]error{"proxy code": proxy, "raw server text": direct} {
		if isInfraFailure(err) {
			t.Errorf("%s: retried on the infra ladder", name)
		}
		if !isModelShapedFailure(err) {
			t.Errorf("%s: the model-fallback hop must fire", name)
		}
	}
	tailOnly := errors.New("agent reported FAILED status: some novel failure" +
		containerLogDelimiter + "last 400 lines) ---\nthe model wrote about a Jinja Exception\n")
	if isModelShapedFailure(tailOnly) {
		t.Fatal("a marker in the log tail alone must not make a failure model-shaped")
	}
}
