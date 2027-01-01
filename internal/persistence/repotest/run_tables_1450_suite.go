package repotest

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// RunRunTables1450Suite proves that what belongs to a run goes with it: the event
// log, the hints, the skill ids, the watchers, SQLite's scratchpads, and the words
// of its step outcomes with each prompt, input and result. Until 2026-12-26 they
// outlived it (GitHub #1450; 484,568 event rows of gone runs on one installation).
//
// see LLD § https://docs.vornik.io "Amendment, 2026-12-26"
func RunRunTables1450Suite(t *testing.T, db *sql.DB, seedTime func(time.Time) any, postgres bool) {
	f := &retentionFixture{t: t, db: db, seedTime: seedTime, now: time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)}
	r := &runFixture{retentionFixture: f, cat: loadWipeCatalog(t, db, postgres), postgres: postgres, project: uniqueID("p1450")}
	ctx := context.Background()

	const old, young = 100, 5
	gone := r.run("gone", old, old)
	alive := r.run("alive", young, young)
	longTask := r.run("long-task", old, young) // its run goes, its task stays
	left := owner{run: uniqueID("left-run"), task: uniqueID("left-task")}
	r.rows(left) // of a run that an earlier sweep removed
	// More leftovers than one portion.
	r.exec(`INSERT INTO execution_hints (id, execution_id, content, created_at, created_by)
		SELECT $1 || i, $2, 'words', $3, 'x' FROM (WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2500)
		SELECT CAST(i AS TEXT) AS i FROM n) q`, uniqueID("many"), left.run, f.seedTime(f.now))

	if _, err := f.sweeper().SweepHousekeeping(ctx); err != nil {
		t.Fatal(err)
	}
	policy := retention.Policy{ProjectID: r.project, TasksDays: 60, ExecutionsDays: 60, ArtifactsDays: 60, TaskLLMUsageDays: 90,
		ToolAuditDays: 200, ChatAuditDays: 90, MemoryIngestAuditDays: 90, MemoryPolicyEvalAllowDays: 30, MemoryPolicyEvalBlockDays: 365,
		MemoryEvictionAuditDays: 365}
	seen, err := f.sweeper().Preview(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if seen.RunRows["execution_hints"] < 2501 || seen.StepOutcomesEmptied < 1 || seen.StepPrompts < 5 {
		t.Errorf("preview: %v, %d outcome rows, %d prompts; want the leftovers counted", seen.RunRows, seen.StepOutcomesEmptied, seen.StepPrompts)
	}
	for _, o := range []owner{gone, alive, longTask, left} {
		r.check(o, "all", true) // neither housekeeping alone nor a preview changes a row
	}

	counts, err := f.sweeper().Sweep(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	r.check(alive, "all", true)
	r.check(gone, "all", false)
	r.check(left, "all", false)
	r.check(longTask, "run", false)
	r.check(longTask, "task", true)
	r.checkOutcome(alive, true, true)
	r.checkOutcome(gone, false, false)
	r.checkOutcome(left, false, false)
	r.checkOutcome(longTask, false, true) // gates grade the living task by its sources
	for _, tb := range persistence.RunTablesFor(postgres) {
		if counts.RunRows[tb.Name] < 2 {
			t.Errorf("%s: %d rows counted, want those of the gone run and the leftover", tb.Name, counts.RunRows[tb.Name])
		}
	}
	if counts.RunRows["execution_hints"] < 2502 || counts.StepOutcomesEmptied < 3 || counts.StepPrompts < 15 {
		t.Errorf("counts: %v, %d outcome rows, %d prompts", counts.RunRows, counts.StepOutcomesEmptied, counts.StepPrompts)
	}
	again, err := f.sweeper().Sweep(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if again.StepOutcomesEmptied != 0 || again.RunRows["execution_hints"] != 0 {
		t.Errorf("a second sweep found %d outcome rows and %v", again.StepOutcomesEmptied, again.RunRows)
	}
}

type owner struct{ run, task string }

type runFixture struct {
	*retentionFixture
	cat      *wipeCatalog
	postgres bool
	project  string
}

func (r *runFixture) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.db.ExecContext(context.Background(), q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

// run seeds an ended run and its task, by age in days, with a row in each table.
func (r *runFixture) run(name string, runAge, taskAge int) owner {
	o := owner{run: uniqueID(name + "-run"), task: uniqueID(name + "-task")}
	r.exec(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ($1, $2, 'COMPLETED', '{}', $3, $3)`,
		o.task, r.project, r.seedTime(r.daysAgo(taskAge)))
	if _, err := seedWipeRow(context.Background(), r.db, r.cat.tables["executions"], r.project, nil, r.postgres, map[string]any{
		"id": o.run, "task_id": o.task, "status": "COMPLETED", "created_at": r.seedTime(r.daysAgo(runAge))}); err != nil {
		r.t.Fatal(err)
	}
	r.rows(o)
	return o
}

func (r *runFixture) rows(o owner) {
	r.t.Helper()
	for _, tb := range persistence.RunTablesFor(r.postgres) {
		fixed := map[string]any{}
		if tb.Run != "" {
			fixed[tb.Run] = o.run
		} else {
			fixed[tb.Task] = o.task
		}
		r.seedRow(tb.Name, fixed)
		if tb.Run != "" && tb.Task != "" { // and one that names only the task
			r.seedRow(tb.Name, map[string]any{tb.Task: o.task})
		}
	}
	outcome := map[string]any{"execution_id": o.run, "task_id": o.task, "outcome": "failed", "error_class": "timeout", "model": "m",
		"error_detail": "words", "hallucination_signals": `[{"detector":"url"}]`, "untrusted_sources": `[{"tool":"web"}]`}
	for _, c := range persistence.StepPromptHashColumns {
		outcome[c] = o.run + c
		r.exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) VALUES ($1, 'system', 'words', 5, $2)`, o.run+c, r.seedTime(r.daysAgo(1)))
	}
	r.seedRow("execution_step_outcomes", outcome)
}

func (r *runFixture) seedRow(table string, fixed map[string]any) {
	r.t.Helper()
	if _, err := seedWipeRow(context.Background(), r.db, r.cat.tables[table], r.project, nil, r.postgres, fixed); err != nil {
		r.t.Fatal(err)
	}
}

func (r *runFixture) count(q string, args ...any) (n int) {
	r.t.Helper()
	if err := r.db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
	return n
}

// check looks for the rows that name the run, the task or either ("all").
func (r *runFixture) check(o owner, by string, want bool) {
	r.t.Helper()
	for _, tb := range persistence.RunTablesFor(r.postgres) {
		if tb.Run != "" && by != "task" {
			if n := r.count(`SELECT COUNT(*) FROM `+tb.Name+` WHERE `+tb.Run+` = $1`, o.run); (n > 0) != want {
				r.t.Errorf("%s: %d rows of run %s, want any: %v", tb.Name, n, o.run, want)
			}
		}
		if tb.Task != "" && by != "run" {
			if n := r.count(`SELECT COUNT(*) FROM `+tb.Name+` WHERE `+tb.Task+` = $1`, o.task); (n > 0) != want {
				r.t.Errorf("%s: %d rows of task %s, want any: %v", tb.Name, n, o.task, want)
			}
		}
	}
}

func (r *runFixture) checkOutcome(o owner, words, sources bool) {
	r.t.Helper()
	if n := r.count(`SELECT COUNT(*) FROM execution_step_outcomes WHERE execution_id = $1 AND task_id = $2 AND outcome = 'failed'
		AND error_class = 'timeout' AND model = 'm' AND project_id = $3`, o.run, o.task, r.project); n != 1 {
		r.t.Errorf("run %s: %d outcome rows with their figures, want 1", o.run, n)
	}
	for c, col := range persistence.StepOutcomeColumns {
		if col.Emptied == "" {
			continue
		}
		want := words
		if col.WithTask {
			want = sources
		}
		if n := r.count(`SELECT COUNT(*) FROM execution_step_outcomes WHERE execution_id = $1 AND `+c+` IS NOT NULL AND CAST(`+c+` AS TEXT) <> ''`, o.run); (n == 1) != want {
			r.t.Errorf("run %s: %s is still there: %v, want %v", o.run, c, n == 1, want)
		}
	}
	want := 0
	if words {
		want = len(persistence.StepPromptHashColumns)
	}
	if n := r.count(`SELECT COUNT(*) FROM step_prompts WHERE hash LIKE $1`, o.run+"%"); n != want {
		r.t.Errorf("run %s: %d prompts, want %d", o.run, n, want)
	}
}

// runKeyed says what deletes the rows of each table that names a task or a run
// without a foreign key that deletes or clears it. A word before the colon is
// the kind: "sweep" (persistence.RunTables), "window", "project", "kept", "open".
var runKeyed = map[string]string{
	"execution_step_outcomes": "sweep: loses its words with the run (persistence.StepOutcomeColumns); the figures go with the project",

	"a2a_push_configs":          "window: 7 days after its task is gone or settled",
	"blackbox_trace_cache":      "window: blackbox_trace_cache_days",
	"execution_ratings":         "window: execution_ratings_days",
	"memory_retrieval_audit":    "window: tool_audit_days",
	"tool_audit_log":            "window: tool_audit_days",
	"intent_verdicts":           "window: tool_audit_days",
	"task_llm_usage":            "window: task_llm_usage_days",
	"instinct_tool_error_steps": "window: twice the base-rate window, by the lesson worker",
	"dispatcher_reminders":      "project: names the last task it started",

	"broker_actions":            "project: the record of what was approved and sent",
	"web_write_actions":         "project: the record of what was written to a website",
	"recovery_events":           "project: ids, classes and decisions",
	"execution_tool_grants":     "project: names of tools",
	"budget_reservations":       "project: amounts",
	"forge_ci_outcomes":         "project: its run_id is a build of the code host, not a run of ours",
	"forge_pr_review_state":     "project: which commit was reviewed",
	"instinct_replays":          "project: the replay of a lesson",
	"trading_fills":             "project: exec_id is the broker's",
	"trading_fills_shadow":      "project: exec_id is the broker's",
	"trading_funnel_candidates": "project: trading record",
	"trading_orders":            "project: trading record",
	"trading_shadow_decisions":  "project: trading record",
	"workflow_healing_triggers": "project: ids of runs as evidence",
	"project_skills":            "project: the task a skill came from",
	"corpus_epochs":             "project: which run wrote an epoch",
	"project_memory_chunks":     "project: which run stored a memory; memories have their own periods",
	"memory_quarantine":         "project: which run stored a memory",
	"project_ingest_queue":      "project: which run stored a memory",

	"ai_output_marks":         "kept: evidence that an output was marked as made by AI",
	"secret_redaction_audit":  "kept: evidence that a secret reached a sink; ids and counts",
	"cross_project_calls":     "open: a request from one project to another; nothing deletes it",
	"project_spawns":          "open: which project started another; nothing deletes it",
	"tasks_lease_audit":       "open: changes of a task's lease, with the SQL statement; nothing deletes it",
	"profile_use_audit":       "open: when a profile was used; only an erasure deletes it",
	"workflow_proposals":      "open: ids of runs as evidence of a proposal",
	"workflow_healing_trials": "open: ids of runs as evidence of a trial",
	"instinct_applications":   "project: goes with its lesson",
	"mission_events":          "project: goes with its mission",
}

// notRunKeys are matching columns that name no task or run.
var notRunKeys = map[string]bool{"missions.tasks_created": true, "memory_eviction_audit.run_id": true}

// CheckRunKeyedTables fails for a column that names a task or a run when nothing
// is decided about its rows, and for a column of execution_step_outcomes that
// StepOutcomeColumns does not list (GitHub #1450: five tables were in no list).
// It cannot see a run's id under a name that mentions neither.
func CheckRunKeyedTables(t *testing.T, db *sql.DB, postgres bool) {
	cat := loadWipeCatalog(t, db, postgres)
	swept := map[string]bool{}
	for _, tb := range persistence.RunTablesFor(postgres) {
		if cat.tables[tb.Name] == nil {
			t.Errorf("persistence.RunTables lists %s, which this database does not have", tb.Name)
		}
		swept[tb.Name] = true
	}
	examined, tied, byKind := 0, 0, map[string]int{}
	for _, name := range sortedKeys(cat.tables) {
		tb := cat.tables[name]
		cascades := false // a row that goes with its task or run needs no second decision
		var keys []string
		for _, c := range tb.cols {
			if !namesRun(c.name) || notRunKeys[name+"."+c.name] || name == "tasks" || name == "executions" {
				continue
			}
			keys = append(keys, c.name)
			cascades = cascades || clearsRun(tb, c.name, postgres)
		}
		if len(keys) == 0 {
			continue
		}
		examined++
		kind, _, _ := strings.Cut(runKeyed[name], ":")
		switch {
		case swept[name] && runKeyed[name] != "":
			t.Errorf("%s is in persistence.RunTables and in runKeyed", name)
		case swept[name]:
			byKind["sweep"]++
		case cascades:
			tied++
		case runKeyed[name] == "":
			t.Errorf("%s names a task or a run (%s) and nothing says what deletes its rows: add it to persistence.RunTables, "+
				"give it a foreign key, or state here what does", name, strings.Join(keys, ", "))
		case kind == "project" && !slices.Contains(persistence.ProjectDataTables, name) && !childOfWiped(tb, postgres):
			t.Errorf("%s: %q, but the project deletion does not reach it", name, runKeyed[name])
		default:
			byKind[kind]++
		}
	}
	for _, c := range cat.tables["execution_step_outcomes"].cols {
		if _, ok := persistence.StepOutcomeColumns[c.name]; !ok {
			t.Errorf("execution_step_outcomes.%s: persistence.StepOutcomeColumns does not say whether it stays when the run is gone", c.name)
		}
	}
	if examined < 40 {
		t.Fatalf("only %d tables examined: the listing is broken", examined)
	}
	t.Logf("%s: %d of %d tables name a task or a run; %d go by foreign key; %s", driverName(postgres), examined, len(cat.tables), tied, fmt.Sprint(byKind))
}

func namesRun(column string) bool {
	if strings.HasSuffix(column, "_at") || strings.HasSuffix(column, "_type") || strings.HasSuffix(column, "_status") {
		return false
	}
	return slices.ContainsFunc(strings.Split(column, "_"), func(w string) bool {
		return slices.Contains([]string{"task", "tasks", "execution", "executions", "exec", "run", "runs"}, w)
	}) && (strings.Contains(column, "_id") || strings.HasSuffix(column, "_task") || strings.HasSuffix(column, "_run") || column == "runs" || column == "tasks_created")
}

// clearsRun: a foreign key, or on SQLite the cascade graph, deletes the row or
// clears the column when the task or run goes.
func clearsRun(tb *wipeTable, column string, postgres bool) bool {
	return parentClears(tb, column, postgres, func(parent string) bool { return parent == "tasks" || parent == "executions" })
}

func childOfWiped(tb *wipeTable, postgres bool) bool {
	return slices.ContainsFunc(tb.cols, func(c wipeCol) bool {
		return parentClears(tb, c.name, postgres, func(parent string) bool { return slices.Contains(persistence.ProjectDataTables, parent) })
	})
}

func parentClears(tb *wipeTable, column string, postgres bool, parent func(string) bool) bool {
	for _, fk := range tb.fks {
		if postgres && fk.col == column && fk.cascadeOrNull && parent(fk.parent) {
			return true
		}
	}
	return !postgres && slices.ContainsFunc(persistence.SQLiteCascadeGraph, func(e persistence.FKEdge) bool {
		return e.Child == tb.name && e.Column == column && !e.PostgresOnly && parent(e.Parent)
	})
}
