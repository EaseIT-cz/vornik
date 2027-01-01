package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1340 (2026-12-25, found at: production): the deploy gate waited for
// a moment with no running task that never came, because the drain did not
// stop the scheduler. Here a real container runs its real scheduler over
// SQLite, and the drain is set and cleared through the daemon's own mux.
// It boots through the held start (#586) only so that the drain is set before
// the scheduler's first poll. Design: deploy idle gate §15.
func TestTaskDrain1340_QueuedTaskWaitsUntilClearedOrExpired(t *testing.T) {
	h := startHeld586(t)
	c := h.c
	call := func(method, body string) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/daemon/drain/tasks", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+held586Key)
		rec := httptest.NewRecorder()
		c.HTTPServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s task drain = %d %s", method, rec.Code, rec.Body.String())
		}
	}
	status := func(id string) persistence.TaskStatus {
		t.Helper()
		got, err := c.repos.Tasks.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}
	// polled waits until the running scheduler has polled twice more, so
	// "still queued" is not a scheduler that never looked.
	polled := func() {
		t.Helper()
		for i := 0; i < 2; i++ {
			last := c.Scheduler.LastTick()
			waitFor586(t, 10*time.Second, "a scheduler poll", func() bool { return c.Scheduler.LastTick().After(last) })
		}
	}

	if _, err := c.apiServer.BeginTaskDrain(time.Hour); err != nil {
		t.Fatal(err)
	}
	if w := h.do(http.MethodDelete, "/api/v1/daemon/hold", held586Key); w.Code != http.StatusOK {
		t.Fatalf("release of the held start = %d %s", w.Code, w.Body.String())
	}
	polled()
	if st := status("t586"); st != persistence.TaskStatusQueued {
		t.Fatalf("under the task drain the task is %s, want QUEUED", st)
	}
	call(http.MethodDelete, "")
	waitFor586(t, 10*time.Second, "the task to start after the drain was cleared", func() bool {
		return status("t586") != persistence.TaskStatusQueued
	})

	// Never cleared: the lease runs out by itself.
	call(http.MethodPost, `{"ttl_seconds":5}`)
	if err := c.repos.Tasks.Create(context.Background(), &persistence.Task{
		ID: "t1340", ProjectID: "auto894", Status: persistence.TaskStatusQueued, MaxAttempts: 1,
		Payload: []byte(`{"workflow_id":"w1","context":{"prompt":"x"}}`)}); err != nil {
		t.Fatal(err)
	}
	polled()
	if st := status("t1340"); c.apiServer.TaskStartsHeld() && st != persistence.TaskStatusQueued {
		t.Fatalf("under the second task drain the task is %s, want QUEUED", st)
	}
	waitFor586(t, 20*time.Second, "the task to start after the drain expired", func() bool {
		return status("t1340") != persistence.TaskStatusQueued
	})
	if c.apiServer.TaskStartsHeld() {
		t.Fatal("a task started while the drain was still set")
	}
}
