package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunTaskIdempotencySuite pins GitHub #1122's mechanism on both drivers: a
// second task with the same (project, idempotency key) is refused with
// persistence.ErrDuplicateKey, so a caller can tell "already exists" from a
// failure. The SQLite driver returned the raw constraint error before.
func RunTaskIdempotencySuite(t *testing.T, repo persistence.TaskRepository) {
	ctx := context.Background()
	key := "checkpoint-of:" + uniqueID("idem-parent")
	mk := func(id, project string) *persistence.Task {
		now := time.Now().UTC()
		k := key
		return &persistence.Task{ID: id, ProjectID: project, Status: persistence.TaskStatusQueued, Payload: []byte(`{}`),
			MaxAttempts: 1, IdempotencyKey: &k, CreatedAt: now, UpdatedAt: now}
	}
	if err := repo.Create(ctx, mk(uniqueID("idem-a"), "idem-p")); err != nil {
		t.Fatalf("first: %v", err)
	}
	err := repo.Create(ctx, mk(uniqueID("idem-b"), "idem-p"))
	if !errors.Is(err, persistence.ErrDuplicateKey) {
		t.Fatalf("second create with the same key = %v, want ErrDuplicateKey", err)
	}
	if err := repo.Create(ctx, mk(uniqueID("idem-c"), "idem-q")); err != nil {
		t.Fatalf("the same key in another project is allowed: %v", err)
	}
}
