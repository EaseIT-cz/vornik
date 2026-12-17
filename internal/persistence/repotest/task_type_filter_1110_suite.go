package repotest

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// RunTaskTypeFilterSuite pins TaskFilter.TaskType and TaskFilter.CreationSource
// (GitHub #1110; LLD 21, Amendment 2026-12-15). A broker client that lost
// delegate's answer finds its task by task_type, which lives only in the
// payload as a top-level "taskType" string. The match must be exact, must
// never match a non-string value (Postgres ->> would turn 5 into '5'), and
// must not fail on a payload that is NULL, not an object, or (SQLite) not
// valid JSON. Count must agree with List for both fields.
func RunTaskTypeFilterSuite(t *testing.T, repo persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("tt1110")
	keyA, keyB := uniqueID("key1110-a"), uniqueID("key1110-b")
	want := uniqueID("run")

	mk := func(key string, src persistence.TaskCreationSource, payload []byte) (string, bool) {
		t.Helper()
		task := newQueuedTask(project)
		task.CreatedByAPIKeyID = &key
		task.CreationSource = src
		task.Payload = payload
		if err := repo.Create(ctx, task); err != nil {
			return "", false // a payload this driver refuses to store
		}
		return task.ID, true
	}
	companion := persistence.TaskCreationSourceCompanion
	storedA := 0 // COMPANION tasks of key A this driver stored
	mkA := func(payload []byte) {
		t.Helper()
		if _, ok := mk(keyA, companion, payload); ok {
			storedA++
		}
	}
	match, ok := mk(keyA, companion, []byte(`{"taskType":"`+want+`"}`))
	if !ok {
		t.Fatal("create the matching task")
	}
	storedA++
	mkA([]byte(`{"taskType":"` + want + `-longer"}`))      // no prefix match
	mk(keyB, companion, []byte(`{"taskType":"`+want+`"}`)) // another key
	mk(keyA, persistence.TaskCreationSourceUser, []byte(`{"taskType":"`+want+`"}`))
	mkA([]byte(`{}`))             // no taskType
	mkA([]byte(`{"taskType":5}`)) // not a string
	mkA([]byte(`{"nested":{"taskType":"` + want + `"}}`))
	mkA([]byte(`["taskType"]`)) // not an object
	mkA(nil)                    // NULL payload
	mkA([]byte(`{not json`))    // refused by Postgres; stored by SQLite

	five := "5"
	cases := []struct {
		name string
		f    persistence.TaskFilter
		ids  []string // nil: only the count is checked
		want int
	}{
		{"key_source_type_exact", persistence.TaskFilter{CreatedByAPIKeyID: &keyA, CreationSource: &companion, TaskType: &want}, []string{match}, 1},
		{"non_string_never_matches", persistence.TaskFilter{CreatedByAPIKeyID: &keyA, TaskType: &five}, nil, 0},
		{"type_without_key_spans_keys_and_sources", persistence.TaskFilter{ProjectID: &project, TaskType: &want}, nil, 3},
		{"source_only", persistence.TaskFilter{ProjectID: &project, CreatedByAPIKeyID: &keyA, CreationSource: &companion}, nil, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := listMirroredByCount(t, repo, tc.f)
			if tc.want >= 0 && len(rows) != tc.want {
				t.Fatalf("List returned %d rows, want %d", len(rows), tc.want)
			}
			for i, id := range tc.ids {
				if rows[i].ID != id {
					t.Fatalf("row %d = %s, want %s", i, rows[i].ID, id)
				}
			}
			if tc.name == "source_only" {
				assertAllCompanion(t, rows, storedA)
			}
		})
	}
}

// listMirroredByCount lists f and fails unless Count(f) agrees (#411).
func listMirroredByCount(t *testing.T, repo persistence.TaskRepository, f persistence.TaskFilter) []*persistence.Task {
	t.Helper()
	rows, err := repo.List(context.Background(), f)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	n, err := repo.Count(context.Background(), f)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != int64(len(rows)) {
		t.Fatalf("Count = %d, List = %d rows: Count does not mirror List (#411, #1110)", n, len(rows))
	}
	return rows
}

// assertAllCompanion checks a CreationSource=COMPANION answer: every row is
// COMPANION, and every stored one is there.
func assertAllCompanion(t *testing.T, rows []*persistence.Task, want int) {
	t.Helper()
	for _, r := range rows {
		if r.CreationSource != persistence.TaskCreationSourceCompanion {
			t.Fatalf("CreationSource filter returned a %s task", r.CreationSource)
		}
	}
	if len(rows) != want {
		t.Fatalf("CreationSource filter returned %d rows; want every stored COMPANION task of key A (%d)", len(rows), want)
	}
}
