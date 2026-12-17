package service

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1114 part 1: a waiting companion task kicks the push loop. The
// loop is built after the executor takes its steering notifier, so the mux's
// sink must reach the pusher assigned later, and do nothing before then.
func TestCombinedSteeringNotifier1114_ReachesThePusherBuiltLater(t *testing.T) {
	c := &Container{Logger: zerolog.Nop()}
	n := c.combinedSteeringNotifier()
	if n == nil {
		t.Fatal("the steering notifier must carry the companion push sink")
	}
	n.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t"}, "AWAITING_INPUT") // no pusher yet: a no-op

	c.companionPusher = companionpush.New(companionpush.Config{Logger: zerolog.Nop()})
	n.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t"}, "AWAITING_INPUT")
	if !companionpush.Kicked(c.companionPusher) {
		t.Fatal("the pusher assigned after wiring was not kicked")
	}
}
