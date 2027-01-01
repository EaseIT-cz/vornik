package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

type unreadableExecRepo struct{ *MockExecRepo }

func (unreadableExecRepo) GetByTaskID(context.Context, string) (*persistence.Execution, error) {
	return nil, errors.New("connection reset")
}

// GitHub #1314: a caller that waited goes on from its last execution. When that
// cannot be read the start is refused; taking it for "none" called again.
func TestWaitedAtCall_AnUnreadableExecutionIsAnError_1314(t *testing.T) {
	e := &Executor{execRepo: unreadableExecRepo{&MockExecRepo{}}}
	_, err := e.waitedAtCall(context.Background(), "t1")
	require.ErrorContains(t, err, "connection reset")

	e = &Executor{execRepo: &MockExecRepo{}}
	none, err := e.waitedAtCall(context.Background(), "t1")
	require.NoError(t, err, "a first start has no execution")
	require.Nil(t, none)
}
