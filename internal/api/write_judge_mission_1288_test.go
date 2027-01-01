package api

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

type fixedDecisions []persistence.WriteDecision

func (f fixedDecisions) AddText(context.Context, persistence.OutsideText) error { return nil }
func (f fixedDecisions) ForMission(_ context.Context, id string, limit int) ([]persistence.WriteDecision, error) {
	if id != "m1" || limit != missionShownDecisions {
		return nil, persistence.ErrNotFound
	}
	return f, nil
}

func TestMissionDecisions1288(t *testing.T) {
	at := time.Now()
	s := &Server{}
	rows, err := s.missionDecisions(context.Background(), "m1")
	require.NoError(t, err)
	require.NotNil(t, rows, "an empty list, not null")
	s.outsideTexts = fixedDecisions{{TaskID: "t1", Surface: "mcp", Action: "x", Answer: "deny", Reason: "why", Model: "m", Tokens: 5, CreatedAt: at}}
	rows, err = s.missionDecisions(context.Background(), "m1")
	require.NoError(t, err)
	require.Equal(t, []WriteDecisionJSON{{TaskID: "t1", Surface: "mcp", Action: "x", Answer: "deny", Reason: "why", Model: "m", Tokens: 5, CreatedAt: at}}, rows)
}
