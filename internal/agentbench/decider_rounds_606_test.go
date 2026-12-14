package agentbench

import (
	"context"
	"testing"
)

// Benchmark design §12.54.1 (arm E): every fan-out round of an attempts arm
// is one instance, three candidates and one decision. A task the decider
// failed twice has three rounds; each round's candidates are the attempt
// children created after the previous round's decision.
func TestDeciderRounds_EachDecisionTakesItsOwnAttempts_606(t *testing.T) {
	db := newLedgerDB(t)
	for _, q := range []string{
		`CREATE TABLE tasks (id TEXT, parent_task_id TEXT, payload TEXT, created_at TEXT)`,
		`CREATE TABLE executions (id TEXT, task_id TEXT)`,
		`CREATE TABLE artifacts (task_id TEXT, name TEXT, storage_path TEXT, created_at TEXT)`,
		`INSERT INTO executions VALUES ('e-final', 'parent'), ('e-other', 'other-parent')`,
		`INSERT INTO tasks VALUES ('parent', NULL, '{}', '2026-12-12T08:00:00Z')`,
		// Round 1: two attempts (the third failed and stored nothing), then a decision.
		`INSERT INTO tasks VALUES ('r1a', 'parent', '{"branch_id":"attempt-1","context":{"task_model":"m"}}', '2026-12-12T08:01:00Z')`,
		`INSERT INTO tasks VALUES ('r1b', 'parent', '{"branch_id":"attempt-2","context":{"task_model":"m"}}', '2026-12-12T08:01:00Z')`,
		`INSERT INTO artifacts VALUES ('r1a', 'candidate-20261212-aaaa.patch', '/s/r1a.patch', '2026-12-12T08:10:00Z')`,
		`INSERT INTO artifacts VALUES ('r1b', 'candidate-20261212-bbbb.patch', '/s/r1b.patch', '2026-12-12T08:11:00Z')`,
		`INSERT INTO artifacts VALUES ('r1b', 'candidate-notes-20261212-bbbb.patch', '/s/r1b-notes.patch', '2026-12-12T08:11:00Z')`,
		`INSERT INTO artifacts VALUES ('parent', 'decision-20261212-1111.json', '/s/d1.json', '2026-12-12T08:20:00Z')`,
		// Round 2: one attempt, then a decision.
		`INSERT INTO tasks VALUES ('r2a', 'parent', '{"branch_id":"attempt-1","context":{"task_model":"m"}}', '2026-12-12T08:21:00Z')`,
		`INSERT INTO artifacts VALUES ('r2a', 'candidate-20261212-cccc.patch', '/s/r2a.patch', '2026-12-12T08:30:00Z')`,
		`INSERT INTO artifacts VALUES ('parent', 'decision-20261212-2222.json', '/s/d2.json', '2026-12-12T08:40:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	store := &SQLTraceStore{DB: db, Dialect: SQLite}
	rounds, err := store.DeciderRounds(context.Background(), []string{"e-final"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rounds) != 2 {
		t.Fatalf("two decisions, two rounds: %+v", rounds)
	}
	r1, r2 := rounds[0], rounds[1]
	if r1.ParentTaskID != "parent" || r1.Round != 1 || r1.DecisionPath != "/s/d1.json" || len(r1.Candidates) != 2 {
		t.Fatalf("round 1: %+v", r1)
	}
	if r1.Candidates[0].Branch != "attempt-1" || r1.Candidates[0].PatchPath != "/s/r1a.patch" ||
		r1.Candidates[1].Branch != "attempt-2" || r1.Candidates[1].PatchPath != "/s/r1b.patch" {
		t.Fatalf("round 1 candidates (the declared candidate only, never a sibling such as candidate-notes): %+v", r1.Candidates)
	}
	if r2.Round != 2 || r2.DecisionPath != "/s/d2.json" || len(r2.Candidates) != 1 || r2.Candidates[0].PatchPath != "/s/r2a.patch" {
		t.Fatalf("round 2 takes only the attempts created after round 1's decision: %+v", r2)
	}
}
