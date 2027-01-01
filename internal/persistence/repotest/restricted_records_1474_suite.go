package repotest

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// restricted1474 seeds two people, one of them under a restriction, and rows
// linked to them.
type restricted1474 struct {
	t        *testing.T
	db       *sql.DB
	at       func(time.Time) any
	now      time.Time
	postgres bool
	held     string // under a restriction
	free     string
}

func newRestricted1474(t *testing.T, db *sql.DB, at func(time.Time) any, now time.Time, postgres bool) *restricted1474 {
	t.Helper()
	r := &restricted1474{t: t, db: db, at: at, now: now, postgres: postgres, held: uniqueID("ds1474h"), free: uniqueID("ds1474f")}
	for _, id := range []string{r.held, r.free} {
		r.exec(`INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ($1, 'Test Person', $2, $2)`, id, at(now))
	}
	r.restrict(r.held)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM data_subject_restrictions WHERE subject_id = $1`, `DELETE FROM data_subject_requests WHERE subject_id = $1`,
			`DELETE FROM data_subject_links WHERE subject_id = $1`, `DELETE FROM data_subjects WHERE id = $1`} {
			for _, id := range []string{r.held, r.free} {
				if _, err := db.ExecContext(context.Background(), q, id); err != nil {
					t.Errorf("clean up: %v", err)
				}
			}
		}
	})
	return r
}

func (r *restricted1474) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.db.ExecContext(context.Background(), q, args...); err != nil {
		r.t.Fatalf("%v\n%s", err, q)
	}
}

func (r *restricted1474) restrict(person string) {
	req := uniqueID("dsreq")
	r.exec(`INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at)
		VALUES ($1, $2, 'restriction', 'verified', $3, $3)`, req, person, r.at(r.now))
	r.exec(`INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by, restricted_at)
		VALUES ($1, $2, $3, 'art18_1_c', 'test', $4)`, uniqueID("dsr"), person, req, r.at(r.now))
}

func (r *restricted1474) lift() {
	r.exec(`UPDATE data_subject_restrictions SET lifted_at = $1, lifted_by = 'test', lift_reason = 'test', subject_informed_at = $1 WHERE subject_id = $2`, r.at(r.now), r.held)
}

func (r *restricted1474) link(person, table, row string) {
	r.t.Helper()
	r.exec(`INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity, created_at)
		VALUES ($1, $2, $3, 'operator', 'asserted', 'shared', $4)`, person, table, row, r.at(r.now))
}

func (r *restricted1474) links(table, row string) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM data_subject_links WHERE table_name = $1 AND row_id = $2`, table, row).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *restricted1474) task(project string, at time.Time) string {
	id := uniqueID("t1474")
	r.exec(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ($1, $2, 'COMPLETED', '{}', $3, $3)`, id, project, r.at(at))
	return id
}

func (r *restricted1474) run(project, task string, at time.Time) string {
	id := uniqueID("e1474")
	r.exec(`INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'w', 'r', 'COMPLETED', $4, $4)`, id, task, project, r.at(at))
	return id
}

func (r *restricted1474) artifact(project, task, run string, at time.Time) string {
	id := uniqueID("a1474")
	r.exec(`INSERT INTO artifacts (id, project_id, task_id, execution_id, name, artifact_class, storage_path, created_at)
		VALUES ($1, $2, $3, $4, 'f', 'OUTPUT', $5, $6)`, id, project, task, run, "/nonexistent/"+id, r.at(at))
	return id
}

func (r *restricted1474) message(task, run string, at time.Time) string {
	id := uniqueID("m1474")
	r.exec(`INSERT INTO task_messages (id, task_id, execution_id, author_kind, message_kind, content, created_at)
		VALUES ($1, $2, NULLIF($3, ''), 'operator', 'message', 'words', $4)`, id, task, run, r.at(at))
	return id
}

func (r *restricted1474) turn(project string, at time.Time) string {
	id := uniqueID("c1474")
	r.exec(`INSERT INTO chat_audit_log (id, project_id, chat_id, ts) VALUES ($1, $2, 'c', $3)`, id, project, r.at(at))
	return id
}

func (r *restricted1474) chunk(project string, created time.Time, expires any) string {
	id := uniqueID("k1474")
	q := `INSERT INTO project_memory_chunks (id, project_id, content, content_hash, created_at, expires_at) VALUES ($1, $2, 'words', $1, $3, $4)`
	if r.postgres {
		q = `INSERT INTO project_memory_chunks (id, project_id, source_name, content, content_hash, created_at, expires_at) VALUES ($1, $2, 's', 'words', $1, $3, $4)`
	}
	r.exec(q, id, project, r.at(created), expires)
	return id
}

func (r *restricted1474) entity(project string, parked time.Time) string {
	id := uniqueID("n1474")
	r.exec(`INSERT INTO knowledge_entities (id, project_id, type, canonical_name, created_at, updated_at) VALUES ($1, $2, 'person', $1, $3, $3)`,
		id, project, r.at(r.now))
	if r.postgres && !parked.IsZero() {
		r.exec(`UPDATE knowledge_entities SET lifecycle_state = 'quarantined', quarantined_at = $1 WHERE id = $2`, parked, id)
	}
	return id
}

func (r *restricted1474) parkedEdge(project, from, to string, parked time.Time) string {
	id := uniqueID("g1474")
	r.exec(`INSERT INTO knowledge_edges (id, project_id, from_entity, to_entity, predicate, source_chunks, lifecycle_state, quarantined_at)
		VALUES ($1, $2, $3, $4, 'knows', '{}', 'quarantined', $5)`, id, project, from, to, parked)
	return id
}

func (r *restricted1474) mention(chunk, entity string) {
	r.exec(`INSERT INTO entity_mentions (chunk_id, entity_id, char_start, char_end, surface) VALUES ($1, $2, 0, 1, 'x')`, chunk, entity)
}

// restrictedRecords pins GitHub #1474 (found at review of #1464, 2026-12-26): every
// step of the sweep deleted by age also what a person had asked to keep
// (Art 18). Each kind of row is there twice, once for a person under a
// restriction and once for one without. The restriction is then lifted, and the
// next sweep takes the rest.
func (f *retentionFixture) restrictedRecords() {
	t, ctx := f.t, context.Background()
	postgres := f.db.QueryRowContext(ctx, `SELECT to_regclass('tasks') IS NOT NULL`).Scan(new(bool)) == nil
	r := newRestricted1474(t, f.db, f.seedTime, f.now, postgres)
	project := uniqueID("ret-1474")
	rows, goneMessages := f.restrictedRows(r, project, postgres)
	verify := func(step string) {
		t.Helper()
		for _, w := range rows {
			var n int
			if err := f.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+w.table+` WHERE id = $1`, w.id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if (n == 1) != w.held {
				t.Errorf("%s: %s %s present=%v, want %v", step, w.table, w.id, n == 1, w.held)
			}
		}
	}
	policy := retention.Policy{ProjectID: project, ToolAuditDays: 180, TaskLLMUsageDays: 90, TasksDays: 60, ExecutionsDays: 60,
		ArtifactsDays: 60, ChatAuditDays: 90, TaskMessagesDays: 90, MemoryChunksDays: 90, MemoryIngestAuditDays: 90,
		MemoryPolicyEvalAllowDays: 30, MemoryPolicyEvalBlockDays: 365, MemoryEvictionAuditDays: 365}
	want := map[string]int{"tasks": 2, "executions": 1, "artifacts": 1, "task_messages": 3, "chat_audit_log": 1, "project_memory_chunks": 3}
	if postgres {
		want["knowledge_entities"] = 2
	}
	preview, err := f.sweeper().Preview(ctx, policy)
	if err != nil || !maps.Equal(preview.Restricted, want) {
		t.Errorf("preview keeps %v, %v; want %v", preview.Restricted, err, want)
	}
	counts, err := f.sweeper().Sweep(ctx, policy)
	if err != nil || !maps.Equal(counts.Restricted, want) {
		t.Errorf("sweep kept %v, %v; want %v", counts.Restricted, err, want)
	}
	if counts.Tasks != preview.Tasks || counts.Artifacts != preview.Artifacts || counts.ChatAuditLog != preview.ChatAuditLog ||
		counts.MemoryChunks+counts.MemoryExpired != preview.MemoryChunks+preview.MemoryExpired {
		t.Errorf("the preview promised something else:\n%+v\n%+v", preview, counts)
	}
	verify("restricted")
	for _, id := range goneMessages {
		if n := r.links("task_messages", id); n != 0 {
			t.Errorf("%d link(s) to the deleted message %s", n, id)
		}
	}

	r.lift()
	counts, err = f.sweeper().Sweep(ctx, policy)
	if err != nil && (postgres || !errors.Is(err, retention.ErrPostgresOnly)) {
		t.Errorf("after the lift: %v", err)
	}
	if len(counts.Restricted) != 0 || counts.Tasks != 2 || counts.ChatAuditLog != 1 {
		t.Errorf("after the lift: %+v; want the kept rows gone", counts)
	}
}

// runRestrictedProjectRecords pins what the deletion of a project asks before
// it removes anything (GitHub #1474): how many people with an active restriction
// have how many records in it.
func runRestrictedProjectRecords(t *testing.T, db *sql.DB, deleter persistence.ProjectDataDeleter, postgres bool) {
	ctx, now := context.Background(), time.Now().UTC()
	at := func(v time.Time) any {
		if postgres {
			return v
		}
		return persistence.SQLiteTime(v)
	}
	r := newRestricted1474(t, db, at, now, postgres)
	second := newRestricted1474(t, db, at, now, postgres)
	project, other := uniqueID("p1474"), uniqueID("p1474")
	t.Cleanup(func() {
		for _, p := range []string{project, other} {
			if _, err := deleter.DeleteProjectData(ctx, p, time.Now()); err != nil {
				t.Error(err)
			}
		}
	})
	expect := func(step, p string, people, records int) {
		t.Helper()
		got, err := deleter.RestrictedRecords(ctx, p, time.Time{})
		if err != nil || got != (persistence.RestrictedRecords{People: people, Records: records, NewPeople: people}) {
			t.Errorf("%s: %+v, %v; want %d people, %d records", step, got, err, people, records)
		}
	}
	task := r.task(project, now)
	run := r.run(project, task, now)
	msg := r.message(task, run, now)
	r.link(r.free, "task_messages", msg)
	r.link(r.held, "artifacts", r.artifact(other, task, run, now))
	expect("a person without a restriction", project, 0, 0)

	r.link(r.held, "task_messages", msg)
	r.link(second.held, "task_messages", msg)
	expect("one message of two people", project, 2, 1)
	r.link(r.held, "artifacts", r.artifact(project, task, run, now))
	r.link(r.held, "chat_audit_log", r.turn(project, now))
	chunk := r.chunk(project, now, nil)
	r.link(r.held, "project_memory_chunks", chunk)
	named := r.entity(project, time.Time{})
	r.link(r.held, "knowledge_entities", named)
	r.mention(chunk, named)
	r.mention(r.chunk(project, now, nil), named)
	doc := uniqueID("d1474")
	r.exec(`INSERT INTO extracted_documents (id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path, extracted_at)
		VALUES ($1, $2, $1, 'x', '1', 'text/plain', '/nonexistent', $3)`, doc, project, at(now))
	r.link(r.held, "extracted_documents", doc)
	records := 7
	if postgres {
		chat := "member@" + project + "#" + project + ":"
		r.exec(`INSERT INTO channel_sessions (kind, session_id, history, active_project, updated_at) VALUES ('webchat', $1, '[]', $2, $3)`, chat, project, now)
		r.link(r.held, "channel_sessions", "webchat/"+chat)
		records++
	}
	expect("every kind of record", project, 2, records)
	expect("the other project", other, 1, 1)
	// A restriction imposed after the sweeper asked refuses the wipe (GitHub #1494).
	for name, confirmed := range map[string]time.Time{"nobody confirmed": {}, "confirmed before": now.Add(-time.Minute)} {
		var held *persistence.RestrictedError
		if _, err := deleter.DeleteProjectData(ctx, project, confirmed); !errors.As(err, &held) || held.Records != records {
			t.Errorf("%s: %v; want the refusal with %d records", name, err, records)
		}
		expect(name, project, 2, records)
	}
	// A confirmation given between two restrictions covers the first alone.
	r.exec(`UPDATE data_subject_restrictions SET restricted_at = $1 WHERE subject_id = $2`, at(now.Add(-time.Hour)), r.held)
	if got, err := deleter.RestrictedRecords(ctx, project, now.Add(-time.Minute)); err != nil || got.People != 2 || got.NewPeople != 1 {
		t.Errorf("one restriction is new: %+v, %v", got, err)
	}
	// Within the same second too.
	r.exec(`UPDATE data_subject_restrictions SET restricted_at = $1 WHERE subject_id = $2`, at(now.Add(300*time.Millisecond)), r.held)
	for since, want := range map[time.Duration]int{200 * time.Millisecond: 1, 400 * time.Millisecond: 0} {
		if got, err := deleter.RestrictedRecords(ctx, project, now.Add(since)); err != nil || got.NewPeople != want {
			t.Errorf("confirmed %s into the second: %+v, %v; want %d new", since, got, err, want)
		}
	}
	r.lift()
	expect("one lifted", project, 1, 1)
	second.lift()
	expect("both lifted", project, 0, 0)
}

// restrictedRow is one seeded row, and whether the sweep keeps it.
type restrictedRow struct {
	table, id string
	held      bool
}

// restrictedRows seeds the rows of restrictedRecords, and names the messages that go.
func (f *retentionFixture) restrictedRows(r *restricted1474, project string, postgres bool) (_ []restrictedRow, goneMessages []string) {
	old, young := f.daysAgo(400), f.daysAgo(1)
	var rows []restrictedRow
	add := func(held bool, table, id string) string {
		rows = append(rows, restrictedRow{table, id, held})
		return id
	}
	for _, p := range []struct {
		person string
		held   bool
	}{{r.held, true}, {r.free, false}} {
		// A task due by age, with a linked message. Its run is young, and so is
		// the run's artifact: they are due only because the task is.
		task := add(p.held, "tasks", r.task(project, old))
		run := add(p.held, "executions", r.run(project, task, young))
		add(p.held, "artifacts", r.artifact(project, task, run, young))
		msg := add(p.held, "task_messages", r.message(task, run, old))
		r.link(p.person, "task_messages", msg)
		// A living task: the window alone reaches its message.
		live := add(true, "tasks", r.task(project, young))
		windowed := add(p.held, "task_messages", r.message(live, add(true, "executions", r.run(project, live, young)), old))
		r.link(p.person, "task_messages", windowed)
		// It answers a question, which its parent_id does not let go alone.
		question := add(p.held, "task_messages", r.message(live, "", old))
		r.exec(`UPDATE task_messages SET parent_id = $1 WHERE id = $2`, question, windowed)
		if !p.held {
			goneMessages = append(goneMessages, msg, windowed)
		}
		// An old task, whose old run holds a linked file, and one more file.
		ftask := add(p.held, "tasks", r.task(project, old))
		frun := add(p.held, "executions", r.run(project, ftask, old))
		r.link(p.person, "artifacts", add(p.held, "artifacts", r.artifact(project, ftask, frun, old)))
		add(false, "artifacts", r.artifact(project, ftask, frun, old))
		r.link(p.person, "chat_audit_log", add(p.held, "chat_audit_log", r.turn(project, old)))
		if p.held || postgres { // SQLite deletes no chunk
			ended := f.seedTime(f.daysAgo(2))
			r.link(p.person, "project_memory_chunks", add(p.held, "project_memory_chunks", r.chunk(project, old, nil)))
			r.link(p.person, "project_memory_chunks", add(p.held, "project_memory_chunks", r.chunk(project, young, ended)))
			named := add(true, "knowledge_entities", r.entity(project, time.Time{}))
			if !p.held {
				rows = rows[:len(rows)-1] // the sweep parks it: not this test's subject
			}
			r.link(p.person, "knowledge_entities", named)
			r.mention(add(p.held, "project_memory_chunks", r.chunk(project, old, nil)), named)
		}
		if postgres {
			named := add(p.held, "knowledge_entities", r.entity(project, old))
			r.link(p.person, "knowledge_entities", named)
			// Its relation, and what is at the other end: deleting that deletes the relation.
			other := add(p.held, "knowledge_entities", r.entity(project, old))
			add(p.held, "knowledge_edges", r.parkedEdge(project, named, other, old))
		}
	}
	return rows, goneMessages
}
