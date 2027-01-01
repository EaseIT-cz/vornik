package taskcancel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/testutil/repowalk"
)

func retryRepo(status persistence.TaskStatus) *mocks.MockTaskRepository {
	return &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, Status: status, MaxAttempts: 3}, nil
		},
		OrphanChildrenFunc: func(context.Context, string) (int, error) { return 1, nil },
		RequeueTerminalTaskFunc: func(context.Context, string, int, int) (bool, error) {
			return status != persistence.TaskStatusRunning, nil
		},
	}
}

// GitHub #1541: a retry detaches the children of the attempt that is over, and
// one that is refused touches nobody's children.
func TestRetry1541_DetachesOnlyAnEndedAttemptsChildren(t *testing.T) {
	for _, tc := range []struct {
		status        persistence.TaskStatus
		moved, detach bool
	}{
		{persistence.TaskStatusFailed, true, true},
		{persistence.TaskStatusCancelled, true, true},
		{persistence.TaskStatusCompleted, true, true},
		{persistence.TaskStatusPending, true, false},
		{persistence.TaskStatusRunning, false, false},
	} {
		repo, td := retryRepo(tc.status), &spyTeardown{}
		moved, detachErr, err := Retry(context.Background(), repo, td, "t1", 2, 3)
		if err != nil || detachErr != nil || moved != tc.moved {
			t.Errorf("%s: moved=%v detachErr=%v err=%v", tc.status, moved, detachErr, err)
		}
		if got := repo.CallCount.OrphanChildren == 1 && len(td.calls) == 1; got != tc.detach {
			t.Errorf("%s: detached=%v (orphan calls %d, teardown %v), want %v",
				tc.status, got, repo.CallCount.OrphanChildren, td.calls, tc.detach)
		}
	}
}

func TestRetry1541_AFailedDetachDoesNotStopTheRetry(t *testing.T) {
	repo := retryRepo(persistence.TaskStatusFailed)
	repo.OrphanChildrenFunc = func(context.Context, string) (int, error) { return 0, errors.New("down") }
	moved, detachErr, err := Retry(context.Background(), repo, nil, "t1", 2, 3)
	if !moved || detachErr == nil || err != nil {
		t.Fatalf("moved=%v detachErr=%v err=%v", moved, detachErr, err)
	}
}

// A message to a COMPLETED task goes on from what its children did.
func TestReopen1541_ACompletedTaskKeepsItsChildren(t *testing.T) {
	for status, detached := range map[persistence.TaskStatus]int{
		persistence.TaskStatusCompleted: 0, persistence.TaskStatusFailed: 1,
	} {
		repo := retryRepo(status)
		moved, _, err := Reopen(context.Background(), repo, nil, &persistence.Task{ID: "t1", Status: status, MaxAttempts: 3})
		if !moved || err != nil || repo.CallCount.OrphanChildren != detached {
			t.Errorf("%s: moved=%v err=%v orphan calls=%d, want %d", status, moved, err, repo.CallCount.OrphanChildren, detached)
		}
	}
}

// Every surface retries through this package: a direct requeue skips the
// detach, which is how five of six retries came to differ.
func TestRetry1541_NoSurfaceRequeuesByItself(t *testing.T) {
	root := filepath.Join("..", "..")
	files := 0
	for _, dir := range []string{"internal", "cmd"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if d.IsDir() {
				if repowalk.SkipDir(base, path, d.Name(), "testdata") ||
					rel == "internal/persistence" || rel == "internal/taskcancel" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files++
			if strings.Contains(string(src), ".RequeueTerminalTask(") {
				t.Errorf("%s calls RequeueTerminalTask itself; use taskcancel.Retry or Reopen", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 500 {
		t.Fatalf("examined only %d files", files)
	}
}
