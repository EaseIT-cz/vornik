package repotest

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// RunStepPromptGrace1475Suite runs a retention sweep between the two writes of a
// step: its texts are saved first, then the outcome row that names them. Until
// GitHub #1475 (2026-12-26) the sweep deleted a text nothing named yet, and the
// step was left without it.
//
// see LLD § https://docs.vornik.io "Amendment 2026-12-26"
func RunStepPromptGrace1475Suite(t *testing.T, db *sql.DB, seedTime func(time.Time) any,
	prompts persistence.StepPromptRepository, outcomes persistence.ExecutionStepOutcomeRepository) {
	ctx := context.Background()
	g := newGraceFixture(t, db, seedTime, "step_prompts")
	g.store = func(body string) (string, error) { return prompts.Save(ctx, persistence.StepPromptSystem, body) }
	g.get = func(hash string) error { _, err := prompts.Get(ctx, hash); return err }
	g.record = func(hash string) { g.recordStep(outcomes, hash) }
	g.run()
}

// RunChatPromptGrace1475Suite is the same for a chat turn, which saves its system
// prompt first and then the row that names it.
//
// see LLD § https://docs.vornik.io "Amendment 2026-12-26 (#1475)"
func RunChatPromptGrace1475Suite(t *testing.T, db *sql.DB, seedTime func(time.Time) any, chats persistence.ChatAuditRepository) {
	ctx := context.Background()
	g := newGraceFixture(t, db, seedTime, "chat_system_prompts")
	g.store = func(body string) (string, error) { return chats.SavePrompt(ctx, body) }
	g.get = func(hash string) error { _, err := chats.GetPrompt(ctx, hash); return err }
	g.record = func(hash string) {
		id := uniqueID("turn-1475")
		if err := chats.Insert(ctx, &persistence.ChatAuditEntry{ID: id, ProjectID: "p1475", Timestamp: g.now, SystemPromptHash: hash}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { g.exec(`DELETE FROM chat_audit_log WHERE id = $1`, id) })
	}
	g.run()
}

func (g *graceFixture) run() {
	t := g.t
	t.Run("a new text survives the sweep before the row that names it", func(t *testing.T) {
		h := g.save(uniqueID("new-1475"))
		g.sweep()
		g.record(h)
		if !g.stored(h) {
			t.Error("the row names a text that the sweep deleted")
		}
	})
	t.Run("so does an old text that is used again", func(t *testing.T) {
		h, body := g.aged(48 * time.Hour)
		if again := g.save(body); again != h {
			t.Fatalf("hash %s, want %s", again, h)
		}
		g.sweep()
		g.record(h)
		if !g.stored(h) {
			t.Error("the row names a text that the sweep deleted")
		}
	})
	t.Run("a named text stays, however old", func(t *testing.T) {
		h, _ := g.aged(48 * time.Hour)
		g.record(h)
		g.sweep()
		if !g.stored(h) {
			t.Error("deleted although a row names it")
		}
	})
	t.Run("a text nobody used for the grace period goes", func(t *testing.T) {
		inside, _ := g.aged(persistence.StepPromptGrace - time.Minute)
		past, _ := g.aged(persistence.StepPromptGrace + time.Minute)
		g.sweep()
		if !g.stored(inside) || g.stored(past) {
			t.Errorf("inside the grace period: stored=%v, past it: stored=%v", g.stored(inside), g.stored(past))
		}
	})
	t.Run("a text saved again and again is not rewritten each time", func(t *testing.T) {
		h, body := g.aged(persistence.StepPromptGrace / 3)
		at := func() (s string) {
			if err := g.db.QueryRowContext(context.Background(), `SELECT CAST(created_at AS TEXT) FROM `+g.table+` WHERE hash = $1`, h).Scan(&s); err != nil {
				t.Fatal(err)
			}
			return s
		}
		before := at()
		g.save(body)
		if at() != before {
			t.Error("a text saved a third of the grace period ago was written again")
		}
	})
}

// graceFixture is a store of texts by their hash, and the rows that name them.
type graceFixture struct {
	*retentionFixture
	table  string
	store  func(body string) (hash string, err error)
	get    func(hash string) error
	record func(hash string) // writes a row that names the text
}

func newGraceFixture(t *testing.T, db *sql.DB, seedTime func(time.Time) any, table string) *graceFixture {
	return &graceFixture{retentionFixture: &retentionFixture{t: t, db: db, seedTime: seedTime, now: time.Now().UTC()}, table: table}
}

func (g *graceFixture) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.db.ExecContext(context.Background(), q, args...); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
}

func (g *graceFixture) sweep() {
	g.t.Helper()
	policy := retention.Resolve(uniqueID("p1475"), retention.Policy{}, retention.Policy{})
	if _, err := g.sweeper().Sweep(context.Background(), policy); err != nil {
		g.t.Fatal(err)
	}
}

func (g *graceFixture) save(body string) string {
	g.t.Helper()
	h, err := g.store(body)
	if err != nil {
		g.t.Fatal(err)
	}
	return h
}

// aged stores a text that nothing names, saved so long ago.
func (g *graceFixture) aged(age time.Duration) (hash, body string) {
	g.t.Helper()
	body = uniqueID("aged-1475")
	hash = g.save(body)
	g.exec(`UPDATE `+g.table+` SET created_at = $1 WHERE hash = $2`, g.seedTime(g.now.Add(-age)), hash)
	return hash, body
}

func (g *graceFixture) stored(hash string) bool {
	g.t.Helper()
	err := g.get(hash)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		g.t.Fatal(err)
	}
	return err == nil
}

// recordStep writes the outcome row of a running step that names the text.
func (g *graceFixture) recordStep(outcomes persistence.ExecutionStepOutcomeRepository, hash string) {
	g.t.Helper()
	run := uniqueID("run-1475")
	g.exec(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ($1, 'p1475', 'RUNNING', '{}', $2, $2)`, run, g.seedTime(g.now))
	g.exec(`INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status, created_at, updated_at)
		VALUES ($1, $1, 'p1475', 'w', '1', 'RUNNING', $2, $2)`, run, g.seedTime(g.now))
	g.t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM execution_step_outcomes WHERE execution_id = $1`, `DELETE FROM executions WHERE id = $1`, `DELETE FROM tasks WHERE id = $1`} {
			g.exec(q, run)
		}
	})
	if err := outcomes.Record(context.Background(), &persistence.ExecutionStepOutcome{ID: uniqueID("out-1475"), ProjectID: "p1475", TaskID: run, ExecutionID: run,
		StepID: "s", Role: "r", Model: "m", Outcome: "ok", RecordedAt: g.now, PromptHashes: persistence.StepPromptHashes{System: hash}}); err != nil {
		g.t.Fatal(err)
	}
}

// RunProjectTexts1475Suite proves that a project's deletion takes the reasons of its
// ratings, the texts of its steps and the system prompts of its chats, which carry no
// project id, and leaves what another project still names. Until GitHub #1475 the three tables kept everything.
//
// see LLD § https://docs.vornik.io "P. Ratings and step texts"
func RunProjectTexts1475Suite(t *testing.T, db *sql.DB, seedTime func(time.Time) any, deleter persistence.ProjectDataDeleter, postgres bool) {
	ctx := context.Background()
	f := &retentionFixture{t: t, db: db, seedTime: seedTime, now: time.Now().UTC()}
	r := &runFixture{retentionFixture: f, cat: loadWipeCatalog(t, db, postgres), postgres: postgres, project: uniqueID("p1475-gone")}
	other := &runFixture{retentionFixture: f, cat: r.cat, postgres: postgres, project: uniqueID("p1475-other")}
	t.Cleanup(func() { _, _ = deleter.DeleteProjectData(ctx, other.project, time.Time{}) })
	rate := func(run string) {
		r.exec(`INSERT INTO execution_ratings (execution_id, rater_id, verdict, reason, created_at, updated_at) VALUES ($1, 'bob', 'up', 'words', $2, $2)`,
			run, seedTime(f.now))
	}
	mine, theirs := r.run("mine", 1, 1), other.run("theirs", 1, 1)
	// The run went by retention; its outcome row still says whose it was.
	left := owner{run: uniqueID("left-run"), task: uniqueID("left-task")}
	r.rows(left)
	for _, o := range []owner{mine, theirs, left} {
		rate(o.run)
	}
	// One text of each kind that a step of both projects names.
	var shared []string
	for _, c := range persistence.StepPromptHashColumns {
		h := uniqueID("shared-" + c)
		shared = append(shared, h)
		r.exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) VALUES ($1, 'system', 'words', 5, $2)`, h, seedTime(f.now))
		r.seedRow("execution_step_outcomes", map[string]any{"execution_id": mine.run, "task_id": mine.task, c: h})
		other.seedRow("execution_step_outcomes", map[string]any{"execution_id": theirs.run, "task_id": theirs.task, "prompt_user_hash": h})
	}
	// More steps than two portions of DeleteProjectStepTexts, each with its own text.
	many := uniqueID("many")
	const steps = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 700) SELECT CAST(i AS TEXT) AS i FROM n`
	r.exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) SELECT $1 || i, 'user', 'words', 5, $2 FROM (`+steps+`) q`, many, seedTime(f.now))
	r.exec(`INSERT INTO execution_step_outcomes (id, project_id, task_id, execution_id, step_id, role, model, outcome, recorded_at, prompt_user_hash)
		SELECT $1 || i, $2, 't', 'e', 's', 'r', 'm', 'ok', $3, $1 || i FROM (`+steps+`) q`, many, r.project, seedTime(f.now))

	// The system prompts of chats: named by this project's turns alone, by a turn
	// of another project or of none too, and by no turn (a turn just now saving it).
	prompts := map[string]int{"own": 0, "with-other": 1, "with-none": 1, "unnamed": 1}
	turn := func(project, prompt string) {
		r.exec(`INSERT INTO chat_audit_log (id, ts, project_id, system_prompt_hash) VALUES ($1, $2, $3, $4)`, uniqueID("turn"), seedTime(f.now), project, prompt)
	}
	promptID := uniqueID("chat-")
	for p := range prompts {
		r.exec(`INSERT INTO chat_system_prompts (hash, body, created_at) VALUES ($1, 'words', $2)`, promptID+p, seedTime(f.now))
	}
	for _, p := range []string{"own", "own", "with-other", "with-none"} {
		turn(r.project, promptID+p)
	}
	turn(other.project, promptID+"with-other")
	turn("", promptID+"with-none")

	stats, err := deleter.DeleteProjectData(ctx, r.project, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		o    owner
		want int
	}{{mine, 0}, {left, 0}, {theirs, 1}} {
		if n := r.count(`SELECT COUNT(*) FROM execution_ratings WHERE execution_id = $1`, c.o.run); n != c.want {
			t.Errorf("run %s: %d ratings, want %d", c.o.run, n, c.want)
		}
		if n := r.count(`SELECT COUNT(*) FROM step_prompts WHERE hash LIKE $1`, c.o.run+"%"); n != c.want*len(persistence.StepPromptHashColumns) {
			t.Errorf("run %s: %d step texts, want %d", c.o.run, n, c.want*len(persistence.StepPromptHashColumns))
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM step_prompts WHERE hash LIKE $1`, many+"%"); n != 0 {
		t.Errorf("%d of 700 texts are left", n)
	}
	for _, h := range shared {
		if n := r.count(`SELECT COUNT(*) FROM step_prompts WHERE hash = $1`, h); n != 1 {
			t.Errorf("%s went although a step of another project names it", h)
		}
	}
	for p, want := range prompts {
		if n := r.count(`SELECT COUNT(*) FROM chat_system_prompts WHERE hash = $1`, promptID+p); n != want {
			t.Errorf("chat prompt %q: %d rows, want %d", p, n, want)
		}
	}
	if stats.RowsDeleted < 1413 {
		t.Errorf("%d rows deleted, want 2 ratings, 710 texts, a chat prompt and 700 outcome rows counted", stats.RowsDeleted)
	}
}
