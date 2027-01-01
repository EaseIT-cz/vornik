package dispatcher

import (
	"context"
	"testing"
)

// TestOriginatingChannelContext_Roundtrip — context-key plumbing
// returns what was set. Empty-string set is a no-op (defensive:
// don't pollute the context with empties from synthesised turns).
func TestOriginatingChannelContext_Roundtrip(t *testing.T) {
	ctx := context.Background()
	if ch, sid := originatingChannelFromContext(ctx); ch != "" || sid != "" {
		t.Errorf("bare ctx: ch=%q sid=%q, want both empty", ch, sid)
	}

	ctx2 := withOriginatingChannel(ctx, "email", "thread-1")
	ch, sid := originatingChannelFromContext(ctx2)
	if ch != "email" || sid != "thread-1" {
		t.Errorf("after set: ch=%q sid=%q, want email/thread-1", ch, sid)
	}

	// Empty values must not stash anything — the parent ctx
	// passes through unchanged.
	ctx3 := withOriginatingChannel(ctx, "", "")
	if ch, sid := originatingChannelFromContext(ctx3); ch != "" || sid != "" {
		t.Errorf("empty set: ch=%q sid=%q, want both empty", ch, sid)
	}
}
