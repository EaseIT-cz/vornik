package memory

import (
	"context"
	"testing"

	"github.com/rs/zerolog"
)

// When the daemon stopped during the sweep, the loop went on over every document
// and logged a failure for each: 861 warnings in one second on a live daemon
// (2026-12-26). Found at: production.
func TestSupersedeVerified_EndsWhenTheDaemonStops(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	calls := 0
	s := &ProvenanceSweeper{Logger: zerolog.Nop(), Supersede: func(ctx context.Context, _, _, _ string) (int, error) {
		calls++
		stop()
		return 0, ctx.Err()
	}}
	s.supersedeVerified(ctx, "p", map[provDoc]bool{{"r", "a.md"}: true, {"r", "b.md"}: true, {"r", "c.md"}: true})
	if calls != 1 {
		t.Errorf("%d documents tried after the stop began, want 1", calls)
	}
}
