package persistence

import (
	"regexp"
	"testing"
)

// GitHub #1090: task_judge_verdicts.task_id was UNIQUE on SQLite and only
// indexed on Postgres, so a judge writer that lost Record's pre-check race
// inserted a second verdict on Postgres alone. Some migration must make the
// column unique (hallucination-detection-design, amendment 2026-12-16).
// Static: the repotest schema suite proves it against a real server.
func TestMigration_TaskJudgeVerdictsUniqueTask_1090(t *testing.T) {
	unique := regexp.MustCompile(`(?is)CREATE\s+UNIQUE\s+INDEX\s+(IF\s+NOT\s+EXISTS\s+)?\w+\s+ON\s+task_judge_verdicts\s*\(\s*task_id\s*\)`)
	var found *Migration
	for i := range DefaultMigrations {
		if unique.MatchString(DefaultMigrations[i].Up) {
			found = &DefaultMigrations[i]
		}
	}
	if found == nil {
		t.Fatal("no migration creates a unique index on task_judge_verdicts(task_id); Postgres accepts a second verdict per task")
	}
	// The index cannot be built over duplicates, so the same migration must
	// remove them first, keeping the row GetByTask serves.
	dedupe := regexp.MustCompile(`(?is)DELETE\s+FROM\s+task_judge_verdicts`)
	if !dedupe.MatchString(found.Up) {
		t.Errorf("migration %d builds the unique index without removing duplicate rows first", found.Version)
	}
	if !regexp.MustCompile(`(?is)DROP\s+INDEX\s+IF\s+EXISTS\s+uq_task_judge_verdicts_task`).MatchString(found.Down) {
		t.Errorf("migration %d Down does not drop uq_task_judge_verdicts_task", found.Version)
	}
}
