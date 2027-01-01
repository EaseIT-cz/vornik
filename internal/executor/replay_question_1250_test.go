package executor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1250: a question reaches the forum topic on the steering path, so
// that path refuses a counterfactual replay, as notifyCompletion does (#1076).
func TestNotifySteering1250_AReplayAsksNobody(t *testing.T) {
	steer := &steeringRecorder{}
	e := NewWithOptions(nil, nil, nil, nil, nil, WithSteeringNotifier(steer))
	replay := replayTask("r")
	require.True(t, isReplayTask(replay))
	e.notifySteering(context.Background(), replay, "AWAITING_INPUT")
	require.Empty(t, steer.states)
	e.notifySteering(context.Background(), &persistence.Task{ID: "t"}, "AWAITING_INPUT")
	require.Len(t, steer.states, 1)
}
