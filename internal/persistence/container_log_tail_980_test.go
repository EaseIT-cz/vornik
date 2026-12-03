package persistence

import "testing"

// GitHub #980 (review dfdd finding 5): the one cut both classifiers use
// returns exactly the daemon's message, with no off-by-one at the delimiter.
func TestErrorBeforeLogTail_980(t *testing.T) {
	head := "Issue triage failed (last step: triage, reason: agent reported FAILED status: Output cap: cut off)"
	if got := ErrorBeforeLogTail(head + ContainerLogDelimiter + "last 400 lines) ---\n[vornik-agent] budget warning\n"); got != head {
		t.Fatalf("got %q, want %q", got, head)
	}
	if got := ErrorBeforeLogTail(head); got != head {
		t.Fatalf("no tail: got %q", got)
	}
}
