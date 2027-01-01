package executor

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #992: a preview runs only in the executor that was given nothing that
// lasts, and that executor runs nothing else. Both at a start and when an
// execution goes on after a restart.
func TestPreviewGate_992(t *testing.T) {
	for _, tc := range []struct {
		name        string
		source      persistence.TaskCreationSource
		previewOnly bool
		runs        bool
	}{
		{"the daemon's executor refuses a preview", persistence.TaskCreationSourcePreview, false, false},
		{"a preview's executor refuses an approved task", persistence.TaskCreationSourceCompanion, true, false},
		{"a preview's executor refuses a task with no source", "", true, false},
		{"a preview in its own executor", persistence.TaskCreationSourcePreview, true, true},
		{"any other task in the daemon's", persistence.TaskCreationSourceUser, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, tr, er := NewMockRuntime(), NewMockTaskRepo(), NewMockExecRepo()
			cfg := DefaultConfig()
			cfg.PreviewOnly = tc.previewOnly
			e := NewWithOptions(rt, er, NewMockArtifactRepo(), tr, cfg)
			t.Cleanup(func() { _ = e.Stop(context.Background()) })
			task := &persistence.Task{ID: "t1", ProjectID: "p", CreationSource: tc.source, Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1}
			tr.AddTask(task)

			err := e.Execute("t1")
			var notStarted *NotStartedError
			if tc.runs != (err == nil) || (!tc.runs && !errors.As(err, &notStarted)) {
				t.Fatalf("Execute = %v, want a start: %v", err, tc.runs)
			}
			if tc.runs {
				return
			}
			if err := e.recoverExecution(context.Background(), &persistence.Execution{ID: "x1", TaskID: "t1", ProjectID: "p"}, true); err == nil {
				t.Fatal("recovery went on with it")
			}
			if e.IsExecuting("t1") || rt.startCalls != 0 {
				t.Fatal("it ran")
			}
		})
	}
}
