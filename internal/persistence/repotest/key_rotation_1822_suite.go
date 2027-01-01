package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// rotatingKeys is the part of both API key repositories that rotates a key.
type rotatingKeys interface {
	persistence.APIKeyRepository
	persistence.APIKeyRotationCreator
}

// RunKeyRotationOldTasksSuite pins GitHub #1822 on both backends: a task from
// before migration 148 names its key only in its payload, and a rotation left
// that task's spend with the old key, so the new one started under its cap.
//
// exec runs one statement with $n parameters.
func RunKeyRotationOldTasksSuite(t *testing.T, keys rotatingKeys, tasks persistence.TaskRepository, usage persistence.TaskLLMUsageRepository, exec func(query string, args ...any) error) {
	t.Helper()
	ctx := context.Background()
	mk := func() *persistence.APIKey {
		k := &persistence.APIKey{ID: uniqueID("akey"), ProjectID: uniqueID("proj"), Name: "laptop",
			KeyHash: uniqueID("hash"), KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC(), ClientKind: "claude-code"}
		wantOK(t, "Create", keys.Create(ctx, k))
		return k
	}
	old, other := mk(), mk()
	// task stores a task with the payload marker of one key, the column of
	// another ("" for NULL), and its cost.
	task := func(marker, column string, cost float64) string {
		id := uniqueID("task")
		row := &persistence.Task{ID: id, ProjectID: old.ProjectID, Status: persistence.TaskStatusCompleted,
			Payload: []byte(`{"companion":{"api_key_id":"` + marker + `"}}`), CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		if column != "" {
			row.CreatedByAPIKeyID = &column
		}
		wantOK(t, "Create task", tasks.Create(ctx, row))
		wantOK(t, "store usage", exec(`INSERT INTO task_llm_usage (id, project_id, task_id, execution_id, role, model, cost_usd, recorded_at)
			VALUES ($1, $2, $3, 'e', 'r', 'm', $4, '2026-12-23 00:00:00')`, uniqueID("usage"), old.ProjectID, id, cost))
		return id
	}
	spent := func(what, key string, want float64) {
		t.Helper()
		if got, err := usage.SumCostByAPIKey(ctx, key, time.Time{}, time.Time{}); err != nil || got != want {
			t.Errorf("%s: spend %v (%v), want %v", what, got, err, want)
		}
	}
	oldest := task(old.ID, "", 1.5)
	task(old.ID, old.ID, 2)              // both names, as every companion task since
	foreign := task(other.ID, "", 4)     // another key's old task
	claimed := task(old.ID, other.ID, 8) // the column wins over the payload
	spent("the old key before", old.ID, 3.5)
	spent("the other key before", other.ID, 12)

	// A rotation that fails moves nothing: the new key's id is taken.
	if err := keys.CreateRotated(ctx, old.RotatedCopy(other.ID, uniqueID("hash"), "sk-vornik-yy", "op", time.Now().UTC()), old.ID); err == nil {
		t.Fatal("a rotation to an id that exists was accepted")
	}
	spent("the old key after a failed rotation", old.ID, 3.5)
	spent("the other key after a failed rotation", other.ID, 12)

	fresh := old.RotatedCopy(uniqueID("akey"), uniqueID("hash"), "sk-vornik-yy", "op", time.Now().UTC())
	wantOK(t, "CreateRotated", keys.CreateRotated(ctx, fresh, old.ID))
	spent("SECURITY: the new key (its cap starts lower)", fresh.ID, 3.5)
	spent("the old key after", old.ID, 0)
	spent("the other key after", other.ID, 12)

	// The spend follows the next rotation too.
	again := fresh.RotatedCopy(uniqueID("akey"), uniqueID("hash"), "sk-vornik-zz", "op", time.Now().UTC())
	wantOK(t, "CreateRotated again", keys.CreateRotated(ctx, again, fresh.ID))
	spent("SECURITY: the key after a second rotation", again.ID, 3.5)

	for id, want := range map[string]string{oldest: again.ID, foreign: "", claimed: other.ID} {
		got, err := tasks.Get(ctx, id)
		wantOK(t, "Get task", err)
		have := ""
		if got.CreatedByAPIKeyID != nil {
			have = *got.CreatedByAPIKeyID
		}
		if have != want {
			t.Errorf("task %s names key %q, want %q", id, have, want)
		}
	}
}
