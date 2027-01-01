package executor

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1540: a person cancels a running task and retries it while the
// cancelled run still cleans the project folder, which can wait for a lock.
// The end of the old run wrote CANCELLED over the QUEUED row, so the retry
// never ran, and it closed the execution of a retry that had started.
func TestHandleCancelled1540_LeavesATaskThatWasRetried(t *testing.T) {
	for _, status := range []persistence.TaskStatus{persistence.TaskStatusQueued, persistence.TaskStatusRunning, persistence.TaskStatusClosed} {
		t.Run(string(status), func(t *testing.T) {
			ctx := context.Background()
			e, _, er, _, tr := setup()
			tr.AddTask(&persistence.Task{ID: "t1", ProjectID: "p1", Status: status, CreatedAt: time.Now()})
			old := &persistence.Execution{ID: "old", TaskID: "t1", ProjectID: "p1", Status: persistence.ExecutionStatusRunning}
			retry := &persistence.Execution{ID: "retry", TaskID: "t1", ProjectID: "p1", Status: persistence.ExecutionStatusRunning}
			for _, x := range []*persistence.Execution{old, retry} {
				if err := er.Create(ctx, x); err != nil {
					t.Fatal(err)
				}
			}
			e.handleCancelled(ctx, &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusRunning}, old)

			if got, err := tr.Get(ctx, "t1"); err != nil || got.Status != status {
				t.Errorf("task = %+v (%v), want it left %s", got, err, status)
			}
			for id, want := range map[string]persistence.ExecutionStatus{"old": persistence.ExecutionStatusCancelled, "retry": persistence.ExecutionStatusRunning} {
				if got, err := er.Get(ctx, id); err != nil || got.Status != want {
					t.Errorf("execution %s = %+v (%v), want %s", id, got, err, want)
				}
			}
		})
	}
}
