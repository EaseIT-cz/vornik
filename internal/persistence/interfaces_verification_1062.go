package persistence

import (
	"context"
	"time"
)

// Verdicts about a task's result that Vornik already stores, read together so
// the doctor can report which of them tell good results from bad ones
// (2026-12-11-verified-outcome-learning-design.md, amendment "slice 1 is a
// report over the tables that exist", GitHub #1062).
//
// Read-only: slice 1 records nothing new. Each source keeps living in its own
// table; this contract only reads them.

// TaskVerdict sources, from least to most independent of the agent that did
// the work.
const (
	// TaskVerdictSourceTester is the swarm's own tester reporting on its tests
	// (execution_step_outcomes.test_verdict, #954): independence "self".
	TaskVerdictSourceTester = "tester"
	// TaskVerdictSourceJudge is the per-task LLM judge (task_judge_verdicts):
	// independence "peer".
	TaskVerdictSourceJudge = "judge"
	// TaskVerdictSourceRating is a person's up or down rating
	// (execution_ratings): independence "human".
	TaskVerdictSourceRating = "rating"
)

// TaskVerdict values, the same for every source.
const (
	TaskVerdictPass    = "pass"
	TaskVerdictFail    = "fail"
	TaskVerdictAbstain = "abstain"
)

// TaskVerdict is one source's verdict on one task.
type TaskVerdict struct {
	TaskID    string
	ProjectID string
	// WorkflowID is "" when the task has none.
	WorkflowID string
	Source     string
	// Verdict is pass, fail or abstain. A driver passes through any other
	// value it finds unmapped, and the classifier skips and counts it.
	Verdict    string
	RecordedAt time.Time
}

// VerificationEvidenceRepository reads the stored verdicts.
type VerificationEvidenceRepository interface {
	// ListTaskVerdicts returns one row per (task, source) whose verdict was
	// recorded at or after since:
	//   - judge: the task's latest task_judge_verdicts row with role 'judge',
	//     by recorded_at then id;
	//   - tester: the task's last execution_step_outcomes row carrying a
	//     test_verdict, by recorded_at then id; passed maps to pass and
	//     failed to fail;
	//   - rating: the task's latest execution_ratings row across its
	//     executions, by updated_at, then created_at, then rater_id; up maps
	//     to pass and down to fail. A rating's recorded time is its
	//     updated_at: an edited rating is a verdict given at the edit.
	ListTaskVerdicts(ctx context.Context, since time.Time) ([]TaskVerdict, error)
}

// VerificationEvidenceQuery is one source's query, shared by both drivers so
// they cannot disagree on which row wins. It takes one parameter, written
// "?", the since bound; the Postgres driver rewrites it to "$1". Each row is
// (task_id, project_id, workflow_id, verdict, recorded_at), workflow_id ""
// when the task has none, verdict in the source's own vocabulary.
type VerificationEvidenceQuery struct {
	Source string
	SQL    string
}

// VerificationEvidenceQueries returns the three sources' queries. Window
// functions (ROW_NUMBER) run on Postgres and on SQLite 3.25+.
func VerificationEvidenceQueries() []VerificationEvidenceQuery {
	return []VerificationEvidenceQuery{
		{Source: TaskVerdictSourceJudge, SQL: `
SELECT task_id, project_id, workflow_id, verdict, recorded_at FROM (
  SELECT j.task_id, j.project_id, COALESCE(t.workflow_id, '') AS workflow_id, j.verdict, j.recorded_at,
         ROW_NUMBER() OVER (PARTITION BY j.task_id ORDER BY j.recorded_at DESC, j.id DESC) AS rn
    FROM task_judge_verdicts j
    LEFT JOIN tasks t ON t.id = j.task_id
   WHERE j.role = 'judge' AND j.recorded_at >= ?
) x WHERE rn = 1`},
		{Source: TaskVerdictSourceTester, SQL: `
SELECT task_id, project_id, workflow_id, verdict, recorded_at FROM (
  SELECT o.task_id, o.project_id, COALESCE(t.workflow_id, o.workflow_id, '') AS workflow_id,
         o.test_verdict AS verdict, o.recorded_at,
         ROW_NUMBER() OVER (PARTITION BY o.task_id ORDER BY o.recorded_at DESC, o.id DESC) AS rn
    FROM execution_step_outcomes o
    LEFT JOIN tasks t ON t.id = o.task_id
   WHERE o.test_verdict IS NOT NULL AND o.recorded_at >= ?
) x WHERE rn = 1`},
		{Source: TaskVerdictSourceRating, SQL: `
SELECT task_id, project_id, workflow_id, verdict, recorded_at FROM (
  SELECT e.task_id, e.project_id, COALESCE(t.workflow_id, '') AS workflow_id, r.verdict, r.updated_at AS recorded_at,
         ROW_NUMBER() OVER (PARTITION BY e.task_id ORDER BY r.updated_at DESC, r.created_at DESC, r.rater_id ASC) AS rn
    FROM execution_ratings r
    JOIN executions e ON e.id = r.execution_id
    LEFT JOIN tasks t ON t.id = e.task_id
   WHERE r.updated_at >= ?
) x WHERE rn = 1`},
	}
}

// MapTaskVerdict maps a source's own verdict word to pass, fail or abstain.
// A value outside the source's set comes back prefixed "unmapped:", so the
// classifier skips and counts it instead of guessing, even when the stray
// value happens to read "pass".
func MapTaskVerdict(source, v string) string {
	switch source {
	case TaskVerdictSourceTester:
		switch v {
		case "passed":
			return TaskVerdictPass
		case "failed":
			return TaskVerdictFail
		}
	case TaskVerdictSourceRating:
		switch v {
		case VerdictUp:
			return TaskVerdictPass
		case VerdictDown:
			return TaskVerdictFail
		}
	case TaskVerdictSourceJudge:
		switch v {
		case TaskVerdictPass, TaskVerdictFail, TaskVerdictAbstain:
			return v
		}
	}
	return "unmapped:" + v
}
