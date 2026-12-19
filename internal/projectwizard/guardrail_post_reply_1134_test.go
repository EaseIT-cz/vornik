package projectwizard

import (
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1134: forge.post_reply posts to an external forge, so the
// wizard's guardrail must count it as outward, as it does post_review.
func TestPostReplyIsOutward_1134(t *testing.T) {
	for _, h := range []string{"forge.post_review", "forge.post_reply", "forge.open_change_request"} {
		if !isOutwardSideEffecting(registry.WorkflowStep{Type: "system", Handler: h}, nil) {
			t.Errorf("%s must count as outward", h)
		}
	}
}
