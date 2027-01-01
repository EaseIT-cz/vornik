package persistence

import (
	"context"
	"errors"
	"testing"
)

type countingTaskRepo struct {
	TaskRepository
	counts map[TaskStatus]int64
	err    error
}

func (c countingTaskRepo) Count(_ context.Context, f TaskFilter) (int64, error) {
	if c.err != nil {
		return 0, c.err
	}
	if f.Status == nil {
		return 0, nil
	}
	return c.counts[*f.Status], nil
}

// Issue #1615: HasActiveTasks is the single restart-safety check,
// formerly duplicated in internal/api and internal/service.
func TestHasActiveTasks(t *testing.T) {
	if active, err := HasActiveTasks(context.Background(), nil); active || err != nil {
		t.Fatalf("nil repo: got %v, %v; want false, nil", active, err)
	}
	running := countingTaskRepo{counts: map[TaskStatus]int64{TaskStatusRunning: 1}}
	if active, err := HasActiveTasks(context.Background(), running); err != nil || !active {
		t.Fatalf("running: got %v, %v; want true, nil", active, err)
	}
	leased := countingTaskRepo{counts: map[TaskStatus]int64{TaskStatusLeased: 1}}
	if active, err := HasActiveTasks(context.Background(), leased); err != nil || !active {
		t.Fatalf("leased only: got %v, %v; want true, nil", active, err)
	}
	none := countingTaskRepo{counts: map[TaskStatus]int64{}}
	if active, err := HasActiveTasks(context.Background(), none); err != nil || active {
		t.Fatalf("none: got %v, %v; want false, nil", active, err)
	}
	if _, err := HasActiveTasks(context.Background(), countingTaskRepo{err: errors.New("db down")}); err == nil {
		t.Fatal("failing Count: want error propagated")
	}
}
