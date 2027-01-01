package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// RunTable is a table whose rows belong to one run or task, with no project_id
// and no foreign key that would take them along. Retention and the project wipe
// delete them by this list.
//
// see LLD § https://docs.vornik.io "Amendment, 2026-12-26"
type RunTable struct {
	Name string
	// Key is the indexed column a sweep walks in portions.
	Key string
	// Run and Task are the columns that name the owner. With both, a row
	// belongs to its run, and to its task only when it names no run.
	Run, Task                string
	PostgresOnly, SQLiteOnly bool
	// Text: the rows hold words, so an erasure counts those whose run is gone.
	Text bool
}

// RunTables lists the tables whose rows go with their run or task. Until GitHub
// #1450 (2026-12-26) the rows outlived retention and the project. The event log of one installation held 484,568 rows of runs that
// no longer existed.
var RunTables = []RunTable{
	{Name: "execution_live_events", Key: "id", Run: "execution_id", PostgresOnly: true, Text: true},
	{Name: "execution_hints", Key: "id", Run: "execution_id", Task: "task_id", Text: true},
	{Name: "execution_injected_skills", Key: "execution_id", Run: "execution_id"},
	{Name: "task_watchers", Key: "task_id", Task: "task_id"},
	{Name: "task_scratchpads", Key: "task_id", Task: "task_id", SQLiteOnly: true, Text: true},
}

// RunTablesFor returns the tables the driver has.
func RunTablesFor(postgres bool) (out []RunTable) {
	for _, t := range RunTables {
		if postgres && !t.SQLiteOnly || !postgres && !t.PostgresOnly {
			out = append(out, t)
		}
	}
	return out
}

// OwnerGone is the condition for a row whose run or task no longer exists.
func (t RunTable) OwnerGone() string {
	run := "NOT EXISTS (SELECT 1 FROM executions e WHERE e.id = " + t.Name + "." + t.Run + ")"
	task := "NOT EXISTS (SELECT 1 FROM tasks k WHERE k.id = " + t.Name + "." + t.Task + ")"
	switch {
	case t.Task == "":
		return run
	case t.Run == "":
		return task
	}
	col := t.Name + "." + t.Run
	return "((" + col + " IS NOT NULL AND " + run + ") OR (" + col + " IS NULL AND " + task + "))"
}

// DeleteForProject deletes the rows of a project's runs and tasks; ph is the
// driver's placeholder for the project's id. It must run before the runs go.
func (t RunTable) DeleteForProject(ph string) string {
	const run, task = "(SELECT id FROM executions WHERE project_id = ", "(SELECT id FROM tasks WHERE project_id = "
	where := t.Run + " IN " + run + ph + ")"
	switch {
	case t.Run == "":
		where = t.Task + " IN " + task + ph + ")"
	case t.Task != "":
		// One placeholder, once: SQLite's "?" binds by position.
		where = "COALESCE((SELECT e.project_id FROM executions e WHERE e.id = " + t.Name + "." + t.Run +
			"), (SELECT k.project_id FROM tasks k WHERE k.id = " + t.Name + "." + t.Task + ")) = " + ph
	}
	return "DELETE FROM " + t.Name + " WHERE " + where
}

// StepOutcomeColumns says what is left in an execution_step_outcomes row when
// its run is gone: its figures. The schema test fails for a column that is not
// here, so a new text column cannot stay by oversight (GitHub #1450).
var StepOutcomeColumns = map[string]StepOutcomeColumn{
	"id": {}, "project_id": {}, "task_id": {}, "execution_id": {}, "step_id": {}, "attributed_to_step_id": {},
	"workflow_id": {}, "role": {}, "model": {}, "agent_image_id": {},
	"outcome": {}, "error_class": {}, "test_verdict": {}, "context_source": {}, "complexity_tier": {},
	"duration_ms": {}, "recorded_at": {}, "finalized_at": {}, "effective_tool_budget": {}, "tool_calls_used": {},
	"container_exit_code": {}, "container_memory_peak_bytes": {}, "untrusted_content_used": {}, "requires_review": {},

	// Emptied, the hashes let retention remove the prompt, the input and the result.
	"prompt_system_hash": {Emptied: "''"}, "prompt_user_hash": {Emptied: "''"}, "prompt_tools_hash": {Emptied: "''"},
	"input_hash": {Emptied: "''"}, "result_hash": {Emptied: "''"},
	"error_detail": {Emptied: "''"}, "hallucination_signals": {Emptied: "NULL"},
	// Gates decide by it as long as the task exists: a row marked as tainted
	// that names no source cannot be graded, and every write is refused.
	"untrusted_sources": {Emptied: "NULL", WithTask: true},
}

// StepOutcomeColumn is one column's treatment; the zero value keeps it.
type StepOutcomeColumn struct {
	Emptied  string // the SQL value that empties it
	WithTask bool   // only once the task is gone too
}

const (
	stepOutcomeRunGone  = "NOT EXISTS (SELECT 1 FROM executions e WHERE e.id = execution_step_outcomes.execution_id)"
	stepOutcomeTaskGone = "NOT EXISTS (SELECT 1 FROM tasks k WHERE k.id = execution_step_outcomes.task_id)"
)

// StepOutcomeWordsLeft is the condition for an outcome row of a gone run that
// still holds words, and StepOutcomeEmpty the SET list that removes them.
func StepOutcomeWordsLeft() string {
	var now, later []string
	for _, c := range stepOutcomeEmptied() {
		holds := c + " <> ''"
		if StepOutcomeColumns[c].Emptied == "NULL" {
			holds = c + " IS NOT NULL"
		}
		if StepOutcomeColumns[c].WithTask {
			later = append(later, holds)
		} else {
			now = append(now, holds)
		}
	}
	return stepOutcomeRunGone + " AND (" + strings.Join(now, " OR ") +
		" OR ((" + strings.Join(later, " OR ") + ") AND " + stepOutcomeTaskGone + "))"
}

// StepOutcomeEmpty is the SET list that empties the columns StepOutcomeWordsLeft
// looks at.
func StepOutcomeEmpty() string {
	var set []string
	for _, c := range stepOutcomeEmptied() {
		v := StepOutcomeColumns[c]
		if v.WithTask {
			set = append(set, c+" = CASE WHEN "+stepOutcomeTaskGone+" THEN "+v.Emptied+" ELSE "+c+" END")
		} else {
			set = append(set, c+" = "+v.Emptied)
		}
	}
	return strings.Join(set, ", ")
}

func stepOutcomeEmptied() (out []string) {
	for _, c := range slices.Sorted(maps.Keys(StepOutcomeColumns)) {
		if StepOutcomeColumns[c].Emptied != "" {
			out = append(out, c)
		}
	}
	return out
}

// TableDelete is one statement that removes rows of Table; $1 is the project.
type TableDelete struct{ Table, SQL string }

// ProjectRunDeletes are the statements of a project's deletion for what its runs
// left in tables without a project id: the rows of RunTables, the ratings of its
// runs and the system prompts that only its chats used. An outcome row outlives its run, so it also finds the ratings of a run
// that retention removed. They run before executions, tasks,
// execution_step_outcomes and chat_audit_log go: afterwards nothing says whose the rows were
// (GitHub #1450, #1475).
func ProjectRunDeletes(postgres bool) (out []TableDelete) {
	for _, t := range RunTablesFor(postgres) {
		out = append(out, TableDelete{t.Name, t.DeleteForProject("$1")})
	}
	return append(out, TableDelete{"chat_system_prompts", projectChatPromptsDelete}, TableDelete{"execution_ratings", "DELETE FROM execution_ratings WHERE execution_id IN " +
		"(SELECT id FROM executions WHERE project_id = $1 UNION SELECT execution_id FROM execution_step_outcomes WHERE project_id = $1)"})
}

// stepTextPortion is how many outcome rows one transaction of
// DeleteProjectStepTexts covers; each names up to three texts of its own.
const stepTextPortion = 300

// DeleteProjectStepTexts deletes the step_prompts rows that steps of the project
// name and no step of another project does. db must not be the transaction of the
// project's deletion but come before it: the texts can be most of a project, so
// they go in short transactions. Until the outcome rows go too, a deletion that
// stopped goes on where it was when it runs again (GitHub #1475).
//
// see LLD § https://docs.vornik.io "P. Ratings and step texts"
func DeleteProjectStepTexts(ctx context.Context, db DBTX, projectID string) (int64, error) {
	texts := func(rows string, columns ...string) string {
		var named []string
		for _, c := range columns {
			named = append(named, "SELECT "+c+" FROM execution_step_outcomes WHERE project_id = $1"+rows)
		}
		return "DELETE FROM step_prompts WHERE hash IN (" + strings.Join(named, " UNION ") + ") AND " + StepPromptUnnamed(" AND o.project_id <> $1")
	}
	var total int64
	remove := func(q string, args ...any) error {
		res, err := db.ExecContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("project_cleanup: delete from step_prompts: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			total += n
		}
		return nil
	}
	portion := fmt.Sprintf(`SELECT MAX(id) FROM (SELECT id FROM execution_step_outcomes WHERE project_id = $1 AND id > $2 ORDER BY id LIMIT %d) p`, stepTextPortion)
	own := texts(" AND id > $2 AND id <= $3", "prompt_user_hash", "input_hash", "result_hash")
	for from := ""; ; {
		var to sql.NullString
		if err := db.QueryRowContext(ctx, portion, projectID, from).Scan(&to); err != nil {
			return total, fmt.Errorf("project_cleanup: find the next step texts: %w", err)
		}
		if !to.Valid {
			break
		}
		if err := remove(own, projectID, from, to.String); err != nil {
			return total, err
		}
		from = to.String
	}
	// Every step of a role names the same two, so they are few: once, at the end.
	return total, remove(texts("", "prompt_system_hash", "prompt_tools_hash"), projectID)
}
