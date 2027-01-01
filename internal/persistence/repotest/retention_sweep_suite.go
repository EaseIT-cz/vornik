package repotest

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
)

// RunRetentionSweepSuite pins the retention sweeper's statements against a
// REAL migrated database on either driver. The sweeper builds its own SQL
// (internal/retention), so the repository suites do not cover it; sqlmock
// checks statement text, not what a predicate selects.
//
// seedTime renders a timestamp the way the driver stores it: the time.Time
// itself on Postgres, persistence.SQLiteTime on SQLite. The suite seeds with
// raw SQL, so it must write what the driver's own writers write — otherwise it
// would test a form production never stores.
//
// The sweeper clock is FIXED (retention.WithClock) so a row can sit on the
// threshold's own UTC date. The suite asserts only on rows it created: the
// global tables are shared by every test on an integration database.
//
// audit 2026-10-13 (GitHub #360): on SQLite the sweeper bound thresholds as
// time.Time, which the driver renders "2026-04-16 01:02:03.5 +0000 UTC" against
// stored "2026-04-16T01:02:03.500000000Z", so every row on the threshold's own
// date read as not-yet-due; every global step failed at to_regclass; the
// artifact delete bound a Postgres array.
//
// see LLD § https://docs.vornik.io §4
func RunRetentionSweepSuite(t *testing.T, db *sql.DB, seedTime func(time.Time) any) {
	t.Helper()
	f := &retentionFixture{t: t, db: db, seedTime: seedTime, now: time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)}
	t.Run("project steps: tool_audit_log floor, firewall horizons, artifacts", func(t *testing.T) {
		f.t = t
		f.projectSteps()
	})
	t.Run("global steps: ratings, apply journal, link codes", func(t *testing.T) {
		f.t = t
		f.globalSteps()
	})
	t.Run("derived copies: blackbox_trace_cache, project_gists (#394)", func(t *testing.T) {
		f.t = t
		f.derivedCopies()
	})
	t.Run("companion OAuth: codes, tokens, idle clients (#673 slice 4a)", func(t *testing.T) {
		f.t = t
		f.companionOAuth()
	})
	t.Run("push configs: purged or settled tasks (#1127)", func(t *testing.T) {
		f.t = t
		f.pushConfigs()
	})
	t.Run("tasks: every ended status, CLOSED too (#1287)", func(t *testing.T) {
		f.t = t
		f.closedTasks()
	})
	t.Run("companion events: 7 days, retention floor; subscriptions kept (#1115)", func(t *testing.T) {
		f.t = t
		f.companionEvents()
	})
	t.Run("web chats: 30 days, both key forms; other channels stay (#1445)", func(t *testing.T) {
		f.t = t
		f.webChats()
	})
	t.Run("task messages: a question stays until its answer is due", func(t *testing.T) {
		f.t = t
		f.answeredQuestions()
	})
	t.Run("restricted records stay (#1474)", func(t *testing.T) {
		f.t = t
		f.restrictedRecords()
	})
}

// webChats pins the step for GitHub #1445: a web chat goes 30 days after its last
// write, with the links that name it. A chat of a person under an active Art 18
// restriction stays, and so does every other channel's chat. SQLite stores no
// chat and has no table: the step does nothing there.
func (f *retentionFixture) webChats() {
	t, ctx := f.t, context.Background()
	var there bool
	if err := f.db.QueryRowContext(ctx, `SELECT to_regclass('channel_sessions') IS NOT NULL`).Scan(&there); err != nil {
		counts, err := f.sweeper().SweepHousekeeping(ctx)
		if err != nil || counts.WebChats != 0 {
			t.Errorf("without the table: %d, %v", counts.WebChats, err)
		}
		return
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	person, restricted := uniqueID("ds_ret_chat"), uniqueID("ds_ret_chat_r")
	for _, id := range []string{person, restricted} {
		exec(`INSERT INTO data_subjects (id, display_name) VALUES ($1, 'Test Person')`, id)
	}
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM channel_sessions WHERE session_id LIKE '%' || $1`, `DELETE FROM data_subject_restrictions WHERE subject_id = $1`, `DELETE FROM data_subject_requests WHERE subject_id = $1`,
			`DELETE FROM data_subject_links WHERE subject_id = $1`, `DELETE FROM data_subjects WHERE id = $1`} {
			for _, id := range []string{person, restricted} {
				if _, err := f.db.ExecContext(ctx, q, id); err != nil {
					t.Errorf("clean up: %v", err)
				}
			}
		}
	})
	request := uniqueID("dsreq")
	exec(`INSERT INTO data_subject_requests (id, subject_id, kind, state) VALUES ($1, $2, 'restriction', 'verified')`, request, restricted)
	exec(`INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by) VALUES ($1, $2, $3, 'art18_1_a', 'test')`,
		uniqueID("dsr"), restricted, request)
	limit := f.now.AddDate(0, 0, -retention.WebChatDays)
	due := 0
	for _, c := range []struct {
		kind, key, who string
		at             time.Time
		bare, goes     bool
	}{
		{"webchat", "member@a#alpha:", person, limit.Add(-time.Second), false, true},
		{"webchat", "operator:", person, limit.Add(-time.Second), true, true},
		{"webchat", "member@b#alpha:", person, limit.Add(time.Second), false, false},
		{"webchat", "member@b:", person, limit.Add(time.Second), true, false},
		{"webchat", "member@c#alpha:", restricted, f.daysAgo(400), false, false},
		{"webchat", "member@c:", restricted, f.daysAgo(400), true, false},
		{"telegram", "1", person, f.daysAgo(400), false, false},
		{"slack", "T/C#", person, f.daysAgo(400), false, false},
		{"email", "m", person, f.daysAgo(400), false, false},
		{"github", "o/r#", person, f.daysAgo(400), false, false},
	} {
		id := c.key + c.who
		f.seed("channel_sessions", "session_id", id, !c.goes, `INSERT INTO channel_sessions (kind, session_id, history, updated_at)
			VALUES ($1, $2, '[]', $3)`, c.kind, id, f.seedTime(c.at))
		row := c.kind + "/" + id
		if c.bare {
			row = id
		}
		f.seed("data_subject_links", "row_id", row, !c.goes, `INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity)
			VALUES ($1, 'channel_sessions', $2, 'operator', 'asserted', 'exclusive')`, c.who, row)
		if c.goes {
			due++
		}
	}
	preview, err := f.sweeper().PreviewGlobal(ctx, retention.GlobalPolicy{})
	if err != nil || preview.WebChats < due {
		t.Errorf("preview: %d web chats, %v; want at least %d", preview.WebChats, err, due)
	}
	if preview.RestrictedWebChats < 2 {
		t.Errorf("preview: %d web chats kept under a restriction, want at least the 2 seeded (#1474)", preview.RestrictedWebChats)
	}
	counts, err := f.sweeper().SweepHousekeeping(ctx)
	if err != nil || counts.WebChats != preview.WebChats {
		t.Errorf("sweep: %d web chats, %v; the preview said %d", counts.WebChats, err, preview.WebChats)
	}
	if counts.RestrictedWebChats != preview.RestrictedWebChats {
		t.Errorf("sweep: %d web chats kept, the preview said %d", counts.RestrictedWebChats, preview.RestrictedWebChats)
	}
	f.verify()
}

// companionEvents pins the companion_events step (GitHub #1115, event-
// subscriptions design section B): events older than 7 days are deleted, the
// highest deleted id becomes companion_events_floor.retention_floor in the
// same sweep, and companion_subscriptions is never age-swept, however old.
func (f *retentionFixture) companionEvents() {
	t := f.t
	ctx := context.Background()
	event := func(name string, at time.Time, keep bool) int64 {
		subject := uniqueID(name)
		f.seed("companion_events", "subject_id", subject, keep, `INSERT INTO companion_events
			(kind, subject_id, state, project_id, created_at) VALUES ('run', $1, 'completed', 'proj-events', $2)`,
			subject, f.seedTime(at))
		var id int64
		if err := f.db.QueryRowContext(ctx, `SELECT id FROM companion_events WHERE subject_id = $1`, subject).Scan(&id); err != nil {
			t.Fatalf("read seeded event id: %v", err)
		}
		return id
	}
	// Seeded oldest first: ids follow write order, as Record's lock makes them.
	event("ce-30d", f.daysAgo(30), false)
	oldest := event("ce-8d", f.daysAgo(8), false)
	kept := event("ce-1d", f.daysAgo(1), true)

	key := uniqueID("ret-sub-key")
	if _, err := f.db.ExecContext(ctx, `INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix, created_at)
		VALUES ($1, 'proj-events', 'companion', $2, 'sk-vornik-x', $3)`, key, uniqueID("hash"), f.seedTime(f.daysAgo(100))); err != nil {
		t.Fatalf("seed api_keys: %v", err)
	}
	f.seed("companion_subscriptions", "api_key_id", key, true, `INSERT INTO companion_subscriptions
		(api_key_id, url, kinds, cursor, state, created_at, failing_since)
		VALUES ($1, 'https://hooks.example/e', '["run"]', 0, 'disabled', $2, $2)`, key, f.seedTime(f.daysAgo(60)))

	floor := func() int64 {
		var v int64
		if err := f.db.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT retention_floor FROM companion_events_floor WHERE id = 1), 0)`).Scan(&v); err != nil {
			t.Fatalf("read floor: %v", err)
		}
		return v
	}
	before := floor()
	if _, err := f.sweeper().PreviewGlobal(ctx, retention.GlobalPolicy{}); err != nil {
		t.Errorf("PreviewGlobal: %v", err)
	}
	if got := floor(); got != before {
		t.Errorf("preview moved the floor %d -> %d", before, got)
	}
	counts, err := f.sweeper().SweepGlobal(ctx, retention.GlobalPolicy{})
	if err != nil {
		t.Errorf("SweepGlobal: %v", err)
	}
	if counts.CompanionEvents < 2 {
		t.Errorf("companion events removed = %d, want at least the 2 seeded over 7 days old", counts.CompanionEvents)
	}
	if got := floor(); got < oldest || got >= kept {
		t.Errorf("retention_floor = %d, want the highest deleted id (>= %d, < the kept event's %d)", got, oldest, kept)
	}
	f.verify()
}

type retentionFixture struct {
	t        *testing.T
	db       *sql.DB
	seedTime func(time.Time) any
	now      time.Time
	// expect is every seeded row and whether the sweep must keep it.
	expect []expectedRow
}

type expectedRow struct {
	table, idCol, id string
	keep             bool
}

func (f *retentionFixture) sweeper() *retention.Sweeper {
	return retention.New(f.db, zerolog.Nop(), retention.WithClock(func() time.Time { return f.now }))
}

func (f *retentionFixture) daysAgo(d int) time.Time { return f.now.AddDate(0, 0, -d) }

// seed inserts one row and records whether the sweep must keep it.
func (f *retentionFixture) seed(table, idCol, id string, keep bool, q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(context.Background(), q, args...); err != nil {
		f.t.Fatalf("seed %s: %v\n%s", table, err, q)
	}
	f.expect = append(f.expect, expectedRow{table: table, idCol: idCol, id: id, keep: keep})
}

// verify checks every seeded row's survival, then forgets them.
func (f *retentionFixture) verify() {
	f.t.Helper()
	for _, r := range f.expect {
		var n int
		if err := f.db.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM `+r.table+` WHERE `+r.idCol+` = $1`, r.id).Scan(&n); err != nil {
			f.t.Fatalf("count %s: %v", r.table, err)
		}
		if got := n == 1; got != r.keep {
			f.t.Errorf("%s %s: present=%v, want %v", r.table, r.id, got, r.keep)
		}
	}
	f.expect = nil
}

// answeredQuestions: the answer's parent_id refuses the delete of its question on
// PostgreSQL. With the window's end between the two, the whole statement failed
// and no message of the project went (found at review of #1474, 2026-12-26).
func (f *retentionFixture) answeredQuestions() {
	project, task := uniqueID("ret-answer"), uniqueID("t")
	f.seed("tasks", "id", task, true, `INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at)
		VALUES ($1, $2, 'RUNNING', '{}', $3, $3)`, task, project, f.seedTime(f.now))
	message := func(kind string, age int, parent any, keep bool) string {
		id := uniqueID("m")
		f.seed("task_messages", "id", id, keep, `INSERT INTO task_messages (id, task_id, author_kind, message_kind, parent_id, content, created_at)
			VALUES ($1, $2, 'operator', $3, $4, 'words', $5)`, id, task, kind, parent, f.seedTime(f.daysAgo(age)))
		return id
	}
	message("answer", 89, message("checkpoint", 91, nil, true), true)
	message("answer", 91, message("checkpoint", 92, nil, false), false)
	message("message", 91, nil, false)
	policy := retention.Policy{ProjectID: project, ToolAuditDays: 180,
		TaskLLMUsageDays: 90, TasksDays: 60, ExecutionsDays: 60, ArtifactsDays: 60, ChatAuditDays: 90, TaskMessagesDays: 90,
		MemoryIngestAuditDays: 90, MemoryPolicyEvalAllowDays: 30, MemoryPolicyEvalBlockDays: 365,
		MemoryEvictionAuditDays: 365}
	preview, err := f.sweeper().Preview(context.Background(), policy)
	if err != nil || preview.TaskMessages != 3 {
		f.t.Errorf("preview: %d messages, %v; want 3", preview.TaskMessages, err)
	}
	if _, err := f.sweeper().Sweep(context.Background(), policy); err != nil {
		f.t.Error(err)
	}
	f.verify()
}

// closedTasks: the tasks sweep takes every task that has ended, a CLOSED one
// too. Before GitHub #1287 its status list left CLOSED out, so a task the
// operator closed was kept forever, with its chat origin row.
func (f *retentionFixture) closedTasks() {
	project := uniqueID("ret-closed")
	task := func(status string, age int, keep bool) {
		id, turn := uniqueID("t"), uniqueID("turn")
		f.seed("chat_audit_log", "id", turn, keep, `INSERT INTO chat_audit_log (id, project_id, chat_id, ts)
			VALUES ($1, $2, 'c', $3)`, turn, project, f.seedTime(f.daysAgo(200)))
		f.seed("tasks", "id", id, keep, `INSERT INTO tasks (id, project_id, status, payload, chat_turn_id, created_at, updated_at)
			VALUES ($1, $2, $3, '{}', $4, $5, $5)`, id, project, status, turn, f.seedTime(f.daysAgo(age)))
	}
	for _, s := range []persistence.TaskStatus{persistence.TaskStatusCompleted, persistence.TaskStatusFailed,
		persistence.TaskStatusCancelled, persistence.TaskStatusClosed} {
		task(string(s), 61, false)
		task(string(s), 59, true)
	}
	for _, s := range persistence.CancellableTaskStatuses() { // not ended: kept, however old
		task(string(s), 400, true)
	}
	if _, err := f.sweeper().Sweep(context.Background(), retention.Policy{ProjectID: project, ToolAuditDays: 180,
		TaskLLMUsageDays: 90, TasksDays: 60, ExecutionsDays: 60, ArtifactsDays: 60, ChatAuditDays: 90,
		MemoryIngestAuditDays: 90, MemoryPolicyEvalAllowDays: 30, MemoryPolicyEvalBlockDays: 365,
		MemoryEvictionAuditDays: 365}); err != nil {
		f.t.Fatal(err)
	}
	f.verify()
}

func (f *retentionFixture) projectSteps() {
	t := f.t
	ctx := context.Background()
	project := uniqueID("ret-proj")
	// A hand-built 30-day tool-audit policy, not through Resolve: the sweeper
	// must still apply the six-month floor (Art 26(6)).
	policy := retention.Policy{ProjectID: project, ToolAuditDays: 30,
		TaskLLMUsageDays: 90, TasksDays: 60, ExecutionsDays: 60, ArtifactsDays: 60, ChatAuditDays: 90,
		MemoryIngestAuditDays: 90, MemoryPolicyEvalAllowDays: 30, MemoryPolicyEvalBlockDays: 365,
		MemoryEvictionAuditDays: 365}
	floor := f.daysAgo(retention.ToolAuditFloorDays)

	audit := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("tool_audit_log", "id", id, keep, `INSERT INTO tool_audit_log
			(id, project_id, task_id, execution_id, tool_name, created_at)
			VALUES ($1, $2, 'task-x', 'exec-x', 'bash', $3)`, id, project, f.seedTime(at))
	}
	audit("ta-29d", f.daysAgo(29), true)
	audit("ta-179d", f.daysAgo(179), true)
	// Same UTC date as the floor threshold, one hour either side of it.
	audit("ta-thr-plus-1h", floor.Add(time.Hour), true)
	audit("ta-thr-minus-1h", floor.Add(-time.Hour), false)
	audit("ta-181d", f.daysAgo(181), false)
	audit("ta-400d", f.daysAgo(400), false)

	// GitHub #172 (2026-10-13): agent_admin_refusals follows the tool-audit
	// window, floor included (retention design §5).
	refusal := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("agent_admin_refusals", "id", id, keep, `INSERT INTO agent_admin_refusals
			(id, project_id, namespace, key_id, verb, rule, created_at)
			VALUES ($1, $2, 'retns', 'akey-x', 'add_api', 'url_not_https', $3)`, id, project, f.seedTime(at))
	}
	refusal("aar-29d", f.daysAgo(29), true)
	refusal("aar-thr-plus-1h", floor.Add(time.Hour), true)
	refusal("aar-thr-minus-1h", floor.Add(-time.Hour), false)
	refusal("aar-400d", f.daysAgo(400), false)

	// GitHub #549 (2026-11-08): memory_retrieval_audit follows the tool-audit
	// window, floor included (retention design §5a). Its query text is
	// retained personal data with no horizon before this.
	retrieval := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("memory_retrieval_audit", "id", id, keep, `INSERT INTO memory_retrieval_audit
			(id, project_id, query, retrieved_at) VALUES ($1, $2, 'what did the plumber say', $3)`,
			id, project, f.seedTime(at))
	}
	retrieval("mra-29d", f.daysAgo(29), true)
	retrieval("mra-thr-plus-1h", floor.Add(time.Hour), true)
	retrieval("mra-thr-minus-1h", floor.Add(-time.Hour), false)
	retrieval("mra-400d", f.daysAgo(400), false)

	// GitHub #870 (2026-11-21): autonomy_evaluations follows the tool-audit
	// window, floor included (retention design §5b). An observe-mode row's
	// proposed_prompt is model text that can name a person.
	tick := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("autonomy_evaluations", "id", id, keep, `INSERT INTO autonomy_evaluations
			(id, project_id, outcome, proposed_prompt, created_at) VALUES ($1, $2, 'WOULD_START', 'ask the plumber', $3)`,
			id, project, f.seedTime(at))
	}
	tick("ae-29d", f.daysAgo(29), true)
	tick("ae-thr-plus-1h", floor.Add(time.Hour), true)
	tick("ae-thr-minus-1h", floor.Add(-time.Hour), false)
	tick("ae-400d", f.daysAgo(400), false)

	// GitHub #1454 (2026-12-30): intent_verdicts follows the tool-audit window,
	// floor included (retention design, amendment of that date). Its arguments
	// can name a person, and only deleting the project removed them.
	verdict := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("intent_verdicts", "id", id, keep, `INSERT INTO intent_verdicts
			(id, project_id, tool_name, tool_args, heuristic_risk, heuristic_rec, final_risk, final_rec, created_at)
			VALUES ($1, $2, 'send_mail', '{"to":"the plumber"}', 'medium', 'allow', 'medium', 'allow', $3)`,
			id, project, f.seedTime(at))
	}
	verdict("iv-29d", f.daysAgo(29), true)
	verdict("iv-thr-plus-1h", floor.Add(time.Hour), true)
	verdict("iv-thr-minus-1h", floor.Add(-time.Hour), false)
	verdict("iv-400d", f.daysAgo(400), false)

	evaluation := func(name, decision string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("memory_policy_evaluations", "id", id, keep, `INSERT INTO memory_policy_evaluations
			(id, project_id, chunk_id, decision, evaluated_at) VALUES ($1, $2, 'chunk-x', $3, $4)`,
			id, project, decision, f.seedTime(at))
	}
	evaluation("ev-allow-29d", "allow", f.daysAgo(29), true)
	evaluation("ev-allow-31d", "allow", f.daysAgo(31), false)
	evaluation("ev-allow-thr-minus-1h", "allow", f.daysAgo(30).Add(-time.Hour), false)
	evaluation("ev-block-364d", "block_expired", f.daysAgo(364), true)
	evaluation("ev-block-366d", "block_expired", f.daysAgo(366), false)

	artifact := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("artifacts", "id", id, keep, `INSERT INTO artifacts
			(id, project_id, name, artifact_class, storage_path, created_at)
			VALUES ($1, $2, 'a.txt', 'OUTPUT', '', $3)`, id, project, f.seedTime(at))
	}
	artifact("art-young", f.daysAgo(10), true)
	artifact("art-old", f.daysAgo(61), false)
	artifact("art-old2", f.daysAgo(400), false)

	preview, err := f.sweeper().Preview(ctx, policy)
	if err != nil {
		t.Errorf("Preview: %v", err)
	}
	swept, err := f.sweeper().Sweep(ctx, policy)
	if err != nil {
		t.Errorf("Sweep: %v", err)
	}
	for _, c := range []struct {
		name           string
		preview, swept int
		want           int
	}{
		{"tool_audit_log", preview.ToolAudit, swept.ToolAudit, 3},
		{"agent_admin_refusals", preview.AgentAdminRefusals, swept.AgentAdminRefusals, 2},
		{"memory_retrieval_audit", preview.MemoryRetrievalAudit, swept.MemoryRetrievalAudit, 2},
		{"autonomy_evaluations", preview.AutonomyEvaluations, swept.AutonomyEvaluations, 2},
		{"intent_verdicts", preview.IntentVerdicts, swept.IntentVerdicts, 2},
		{"allow evaluations", preview.MemoryPolicyEvalAllow, swept.MemoryPolicyEvalAllow, 2},
		{"block evaluations", preview.MemoryPolicyEvalBlock, swept.MemoryPolicyEvalBlock, 1},
		{"artifacts", preview.Artifacts, swept.Artifacts, 2},
	} {
		if c.preview != c.want || c.swept != c.want {
			t.Errorf("%s: preview %d, swept %d, want %d and %d", c.name, c.preview, c.swept, c.want, c.want)
		}
	}
	f.verify()
}

func (f *retentionFixture) globalSteps() {
	t := f.t
	ctx := context.Background()

	rating := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("execution_ratings", "execution_id", id, keep, `INSERT INTO execution_ratings
			(execution_id, rater_id, verdict, created_at, updated_at) VALUES ($1, 'rater', 'up', $2, $2)`,
			id, f.seedTime(at))
	}
	ratingsThreshold := f.daysAgo(retention.DefaultExecutionRatingsDays)
	rating("rate-young", f.daysAgo(399), true)
	rating("rate-old", f.daysAgo(401), false)
	// Same UTC date as the 400-day threshold: the global steps bound
	// time.Time too (review-20261013-fa9b finding 1).
	rating("rate-thr-minus-1h", ratingsThreshold.Add(-time.Hour), false)
	rating("rate-thr-plus-1h", ratingsThreshold.Add(time.Hour), true)

	journal := func(name, state string, terminal any, keep bool) {
		id := uniqueID(name)
		f.seed("config_apply_journal", "id", id, keep, `INSERT INTO config_apply_journal
			(id, proposal_id, state, op_digest, schema_version, deployment_root, affected_projects,
			 writer_epoch, ops, pre_images, read_set, created_at, updated_at, terminal_at)
			VALUES ($1, $1, $2, 'digest', 1, '/x', '[]', 1, '[]', '[]', '[]', $3, $3, $4)`,
			id, state, f.seedTime(f.daysAgo(100)), terminal)
	}
	journal("j-terminal-old", "APPLIED", f.seedTime(f.daysAgo(31)), false)
	journal("j-terminal-young", "APPLIED", f.seedTime(f.daysAgo(29)), true)
	journal("j-drift-old", "DRIFT", f.seedTime(f.daysAgo(90)), true)
	journal("j-open-old", "APPLYING", nil, true)

	user := uniqueID("ret-user")
	if _, err := f.db.ExecContext(ctx, `INSERT INTO users (id, display_name, created_at) VALUES ($1, 'Retention', $2)`,
		user, f.seedTime(f.daysAgo(100))); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	code := func(name string, expires time.Time, used any, keep bool) {
		id := uniqueID(name)
		f.seed("link_codes", "code_hash", id, keep, `INSERT INTO link_codes
			(code_hash, user_id, created_at, expires_at, used_at) VALUES ($1, $2, $3, $4, $5)`,
			id, user, f.seedTime(f.daysAgo(20)), f.seedTime(expires), used)
	}
	// `$1` appears twice in the link-code predicate.
	code("code-expired-old", f.daysAgo(10), nil, false)
	code("code-used-old", f.now.Add(time.Hour), f.seedTime(f.daysAgo(10)), false)
	code("code-expired-recent", f.daysAgo(3), nil, true)
	code("code-fresh", f.now.Add(time.Hour), nil, true)

	if _, err := f.sweeper().PreviewGlobal(ctx, retention.GlobalPolicy{}); err != nil {
		t.Errorf("PreviewGlobal: %v", err)
	}
	if _, err := f.sweeper().SweepGlobal(ctx, retention.GlobalPolicy{}); err != nil {
		t.Errorf("SweepGlobal: %v", err)
	}
	f.verify()
}

// derivedCopies pins the two derived-copy horizons of GitHub #394 (retention
// design §8.2.1, §8.2.2), on the compiled defaults (zero GlobalPolicy): a
// blackbox trace older than one day and a gist not refreshed for seven days
// are deleted, and a narrative not rewritten for seven days is cleared under
// a term row that stays.
//
// Found at: review (the Art 17 copies inventory, design 2026-07-29 §15.11.2);
// observed at integration — the rows outlived every source they were derived
// from because nothing deleted them.
//
// Both tables are Postgres-only. On SQLite the steps must be no-ops that report
// zero examined rather than errors.
//
// see LLD § https://docs.vornik.io §8
func (f *retentionFixture) derivedCopies() {
	t := f.t
	ctx := context.Background()
	sw := f.sweeper()

	var present bool
	if err := f.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE name = 'blackbox_trace_cache')`).Scan(&present); err == nil {
		// SQLite: neither table exists, so neither step may fail or count.
		g, err := sw.SweepGlobal(ctx, retention.GlobalPolicy{})
		if err != nil {
			t.Fatalf("SweepGlobal on SQLite: %v", err)
		}
		if present || g.BlackboxTraceCacheExamined != 0 || g.ProjectGistsExamined != 0 ||
			g.BlackboxTraceCache != 0 || g.ProjectGists != 0 || g.ProjectGistNarratives != 0 {
			t.Fatalf("SQLite has no derived-copy tables; got present=%v counts=%+v", present, g)
		}
		return
	}

	trace := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("blackbox_trace_cache", "task_id", id, keep, `INSERT INTO blackbox_trace_cache
			(task_id, project_id, trace_digest, schema_ver, payload, assembled_at, expires_at)
			VALUES ($1, 'ret-bb', 'digest', 1, '{"events":["a transcript line"]}', $2, $3)`,
			id, f.seedTime(at), f.seedTime(at.Add(24*time.Hour)))
	}
	trace("bb-2d", f.daysAgo(2), false)
	trace("bb-25h", f.now.Add(-25*time.Hour), false)
	trace("bb-23h", f.now.Add(-23*time.Hour), true)
	trace("bb-1h", f.now.Add(-time.Hour), true)

	gist := func(name string, generated time.Time, narrativeAt any, keep bool) string {
		id := uniqueID(name)
		f.seed("project_gists", "project_id", id, keep, `INSERT INTO project_gists
			(project_id, terms_json, chunks_scanned, generated_at, duration_ms,
			 narrative, narrative_model, narrative_generated_at)
			VALUES ($1, '[{"term":"alice","count":3}]', 3, $2, 1, 'Alice wrote about her appointment.', 'm', $3)`,
			id, f.seedTime(generated), narrativeAt)
		return id
	}
	gist("gist-8d", f.daysAgo(8), f.seedTime(f.daysAgo(8)), false)
	gist("gist-6d", f.daysAgo(6), f.seedTime(f.daysAgo(6)), true)
	staleNarrative := gist("gist-fresh-stale-narrative", f.now.Add(-10*time.Minute), f.seedTime(f.daysAgo(8)), true)
	freshNarrative := gist("gist-fresh-fresh-narrative", f.now.Add(-10*time.Minute), f.seedTime(f.now.Add(-time.Hour)), true)

	pre, err := sw.PreviewGlobal(ctx, retention.GlobalPolicy{})
	if err != nil {
		t.Fatalf("PreviewGlobal: %v", err)
	}
	// Denominators (CLAUDE.md §4): every seeded row was examined.
	if pre.BlackboxTraceCacheExamined < 4 || pre.ProjectGistsExamined < 4 {
		t.Errorf("examined counts must include the seeded rows: %+v", pre)
	}
	if pre.BlackboxTraceCache < 2 || pre.ProjectGists < 1 || pre.ProjectGistNarratives < 1 {
		t.Errorf("preview must count the due rows: %+v", pre)
	}
	g, err := sw.SweepGlobal(ctx, retention.GlobalPolicy{})
	if err != nil {
		t.Fatalf("SweepGlobal: %v", err)
	}
	if g.BlackboxTraceCache < 2 || g.ProjectGists < 1 || g.ProjectGistNarratives < 1 {
		t.Errorf("sweep must report what it removed: %+v", g)
	}
	f.verify()

	narrative := func(id string) (string, bool) {
		var n sql.NullString
		if err := f.db.QueryRowContext(ctx, `SELECT narrative FROM project_gists WHERE project_id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("read narrative %s: %v", id, err)
		}
		return n.String, n.Valid
	}
	if text, ok := narrative(staleNarrative); ok {
		t.Errorf("a narrative not rewritten for 7 days must be cleared, still %q", text)
	}
	if _, ok := narrative(freshNarrative); !ok {
		t.Errorf("a narrative rewritten an hour ago must be kept")
	}
	_, _ = f.db.ExecContext(ctx, `DELETE FROM project_gists WHERE project_id IN ($1, $2)`, staleNarrative, freshNarrative)
}

// companionOAuth pins the three companion OAuth sweeps (retention design,
// amendment 2026-12-05; LLD 25 F2.10, GitHub #673 slice 4a): codes expired
// over a day, tokens expired or revoked over 7 days, and clients idle 30 days
// that hold no token row at all. Found at: review (LLD 25 slice 3a, review
// 3ff0 F2: nothing removed these rows). The clients' rows go before the
// client in one sweep, and a client with any token left is kept.
func (f *retentionFixture) companionOAuth() {
	t := f.t
	ctx := context.Background()
	key := uniqueID("ret-oauth-key")
	if _, err := f.db.ExecContext(ctx, `INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix, created_at)
		VALUES ($1, 'proj-oauth', 'connector', $2, 'sk-vornik-x', $3)`, key, uniqueID("hash"), f.seedTime(f.daysAgo(100))); err != nil {
		t.Fatalf("seed api_keys: %v", err)
	}
	client := func(name string, created time.Time, lastUsed any, keep bool) string {
		id := uniqueID(name)
		f.seed("companion_oauth_clients", "id", id, keep, `INSERT INTO companion_oauth_clients
			(id, client_name, redirect_uris, created_at, last_used_at) VALUES ($1, 'Claude', '[]', $2, $3)`,
			id, f.seedTime(created), lastUsed)
		return id
	}
	token := func(name, clientID string, expires time.Time, revoked any, keep bool) {
		id := uniqueID(name)
		f.seed("companion_oauth_tokens", "id", id, keep, `INSERT INTO companion_oauth_tokens
			(id, token_hash, kind, client_id, key_id, resource, family_id, family_started_at, expires_at, created_at, revoked_at)
			VALUES ($1, $2, 'refresh', $3, $4, 'https://v.example/api/v1/mcp/companion', 'fam', $5, $6, $5, $7)`,
			id, uniqueID("th"), clientID, key, f.seedTime(f.daysAgo(60)), f.seedTime(expires), revoked)
	}
	code := func(name, clientID string, expires time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("companion_oauth_codes", "id", id, keep, `INSERT INTO companion_oauth_codes
			(id, code_hash, client_id, key_id, redirect_uri, code_challenge, resource, family_id, expires_at, created_at)
			VALUES ($1, $2, $3, $4, 'https://claude.ai/cb', 'ch', 'https://v.example/api/v1/mcp/companion', 'fam', $5, $5)`,
			id, uniqueID("ch"), clientID, key, f.seedTime(expires))
	}

	device := func(name, clientID string, expires time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("companion_oauth_device_codes", "id", id, keep, `INSERT INTO companion_oauth_device_codes
			(id, device_code_hash, user_code_hash, client_id, resource, family_id, status, interval_seconds, expires_at, created_at)
			VALUES ($1, $2, $3, $4, 'https://v.example/api/v1/mcp/companion', 'fam', 'pending', 5, $5, $5)`,
			id, uniqueID("dch"), uniqueID("uch"), clientID, f.seedTime(expires))
	}

	mark := func(name string, revoked time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("companion_oauth_revoked_families", "family_id", id, keep, `INSERT INTO companion_oauth_revoked_families
			(family_id, revoked_at) VALUES ($1, $2)`, id, f.seedTime(revoked))
	}
	// Revocation marks (GitHub #1026): over 7 days old go; younger stay.
	mark("ofam-old", f.daysAgo(8), false)
	mark("ofam-young", f.daysAgo(6), true)

	active := client("oc-active", f.daysAgo(40), f.seedTime(f.daysAgo(1)), true)
	// Call tickets (GitHub #1227): expired over a day ago go, used or not;
	// younger ones stay.
	ticket := func(name string, expires time.Time, keep bool) {
		h := uniqueID(name)
		f.seed("companion_call_tickets", "ticket_hash", h, keep, `INSERT INTO companion_call_tickets
			(ticket_hash, key_id, tool, created_at, expires_at) VALUES ($1, $2, 'delegate', $3, $3)`,
			h, key, f.seedTime(expires))
	}
	ticket("tk-old", f.daysAgo(2), false)
	ticket("tk-young", f.now.Add(-time.Hour), true)
	// GitHub #1430: nothing deleted these two. A question expired over a day ago
	// goes, answered or not; the record of who allowed a memory goes after 97 days.
	question := func(name string, expires time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("chat_memory_write_confirmations", "session_id", id, keep, `INSERT INTO chat_memory_write_confirmations
			(channel, session_id, content_fingerprint, scope, operator_id, proposed_at, expires_at) VALUES ('telegram', $1, 'f', 'shared', 'telegram:1', $2, $2)`,
			id, f.seedTime(expires))
	}
	question("cq-old", f.daysAgo(2), false)
	question("cq-young", f.now.Add(-time.Hour), true)
	allowed := func(name string, at time.Time, keep bool) {
		id := uniqueID(name)
		f.seed("chat_memory_write_audit", "session_id", id, keep, `INSERT INTO chat_memory_write_audit
			(channel, session_id, content_fingerprint, scope, operator_id, proposed_at, acknowledged_at, granted_at)
			VALUES ('telegram', $1, 'f', 'shared', 'telegram:1', $2, $2, $2)`, id, f.seedTime(at))
	}
	allowed("ca-old", f.daysAgo(98), false)
	allowed("ca-young", f.daysAgo(96), true)
	// Device codes (GitHub #1024): expired over a day ago go; younger stay.
	device("odev-old", active, f.daysAgo(2), false)
	device("odev-young", active, f.now.Add(-time.Hour), true)
	// Codes: expired over a day ago go; younger ones stay.
	code("ocode-old", active, f.daysAgo(2), false)
	code("ocode-young", active, f.now.Add(-time.Hour), true)
	// Tokens: expired or revoked over 7 days ago go; a revocation 6 days old
	// and a live token stay. `$1` appears twice in the predicate.
	token("otok-expired-old", active, f.daysAgo(8), nil, false)
	token("otok-revoked-old", active, f.now.AddDate(0, 0, 20), f.seedTime(f.daysAgo(8)), false)
	token("otok-revoked-young", active, f.now.AddDate(0, 0, 20), f.seedTime(f.daysAgo(6)), true)
	token("otok-live", active, f.now.AddDate(0, 0, 20), nil, true)

	// Clients idle 30 days with no token row go; any token row keeps one.
	client("oc-idle-empty", f.daysAgo(31), nil, false)
	idleLive := client("oc-idle-live", f.daysAgo(60), f.seedTime(f.daysAgo(31)), true)
	token("otok-idle-live", idleLive, f.now.AddDate(0, 0, 50), nil, true)
	client("oc-recent", f.daysAgo(29), nil, true)
	// A client whose last token was revoked 8 days ago goes with it, in one sweep.
	idleDead := client("oc-idle-dead", f.daysAgo(60), f.seedTime(f.daysAgo(40)), false)
	token("otok-idle-dead", idleDead, f.now.AddDate(0, 0, 50), f.seedTime(f.daysAgo(8)), false)

	// Preview deletes nothing.
	if _, err := f.sweeper().PreviewGlobal(ctx, retention.GlobalPolicy{}); err != nil {
		t.Errorf("PreviewGlobal: %v", err)
	}
	for _, r := range f.expect {
		var n int
		if err := f.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+r.table+` WHERE `+r.idCol+` = $1`, r.id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("preview removed %s %s (n=%d, err=%v)", r.table, r.id, n, err)
		}
	}
	counts, err := f.sweeper().SweepGlobal(ctx, retention.GlobalPolicy{})
	if err != nil {
		t.Errorf("SweepGlobal: %v", err)
	}
	if counts.CallTickets != 1 {
		t.Errorf("call tickets removed = %d, want 1", counts.CallTickets)
	}
	if counts.ChatMemoryConfirmations != 1 || counts.ChatMemoryAudit != 1 {
		t.Errorf("chat memory questions removed = %d, records of who allowed one = %d, want 1 and 1", counts.ChatMemoryConfirmations, counts.ChatMemoryAudit)
	}
	if counts.OAuthRevokedFamilies != 1 {
		t.Errorf("revocation marks removed = %d, want 1", counts.OAuthRevokedFamilies)
	}
	if counts.OAuthCodes != 1 || counts.OAuthTokens != 3 || counts.OAuthClients != 2 || counts.OAuthDeviceCodes != 1 {
		t.Errorf("counts codes=%d tokens=%d clients=%d device codes=%d, want 1, 3, 2, 1",
			counts.OAuthCodes, counts.OAuthTokens, counts.OAuthClients, counts.OAuthDeviceCodes)
	}
	f.verify()
}

// pushConfigs pins the a2a_push_configs step (GitHub #1127, retention design
// amendment 2026-12-16): a push target and its bearer token go 7 days after
// the task is purged, or after the task and every broker action of it
// settled. Before the fix nothing deleted these rows, so every "goes" row
// below survived the sweep. Each "stays" row is kept by exactly one term of
// retention's pushConfigSettledWhere, so deleting any single term makes that
// row's keep expectation fail in f.verify(), which asserts every seeded row's
// presence matches its keep flag.
// pushGraceDays mirrors retention's pushConfigGraceDays (unexported).
const pushGraceDays = 7

func (f *retentionFixture) pushConfigs() {
	t := f.t
	ctx := context.Background()
	project := uniqueID("ret-push")
	task := func(name, status string, updated time.Time) string {
		id := uniqueID(name)
		if _, err := f.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at)
			VALUES ($1, $2, $3, '{}', $4, $4)`, id, project, status, f.seedTime(updated)); err != nil {
			t.Fatalf("seed tasks: %v", err)
		}
		return id
	}
	action := func(taskID, status string, decided, executed any, expires time.Time) {
		if _, err := f.db.ExecContext(ctx, `INSERT INTO broker_actions
			(action_id, project_id, task_id, workflow_id, action_kind, tool, args_json, args_sha256, status,
			 created_at, expires_at, decided_at, executed_at)
			VALUES ($1, $2, $3, 'wf', $4, 'gmail_send', $5, 'sha', $6, $7, $8, $9, $10)`,
			uniqueID("act"), project, taskID, uniqueID("kind"), []byte("{}"), status,
			f.seedTime(f.daysAgo(40)), f.seedTime(expires), decided, executed); err != nil {
			t.Fatalf("seed broker_actions: %v", err)
		}
	}
	config := func(taskID string, created time.Time, keep bool) {
		f.seed("a2a_push_configs", "task_id", taskID, keep, `INSERT INTO a2a_push_configs
			(task_id, url, token, created_at) VALUES ($1, 'https://hooks.example/p', 'bearer-x', $2)`,
			taskID, f.seedTime(created))
	}
	// The exact count below holds only because f.now is pinned in the past:
	// rows other tests write at the real time are then never old enough.
	if !f.now.Before(time.Now().AddDate(0, 0, -pushGraceDays)) {
		t.Fatalf("f.now %v is not pinned at least %d days in the past", f.now, pushGraceDays)
	}
	old := f.daysAgo(40)
	at := func(d int) any { return f.seedTime(f.daysAgo(d)) }

	// The task row is already gone: the config goes once it is 7 days old.
	// A 6-day-old config stays, because the writer that creates the task and
	// the config may not have committed yet.
	config(uniqueID("pc-purged-old"), f.daysAgo(8), false)
	config(uniqueID("pc-purged-young"), f.daysAgo(6), true)

	// Goes: a task ended 8 days ago with no actions.
	config(task("pt-done", "COMPLETED", f.daysAgo(8)), old, false)
	// Goes: a task closed 8 days ago; until 2026-12-24 its token stayed.
	config(task("pt-closed", "CLOSED", f.daysAgo(8)), old, false)
	// Goes: ...with an action executed 8 days ago.
	settled := task("pt-done-executed", "COMPLETED", f.daysAgo(8))
	action(settled, "executed", at(9), at(8), f.daysAgo(30))
	config(settled, old, false)
	// Goes: ...with one action in each other final status, every timestamp
	// old. The status CHECK on both drivers refuses a misspelt status, so
	// this row also pins the vocabulary the predicate names.
	final := task("pt-done-final", "FAILED", f.daysAgo(30))
	for _, st := range []string{"failed", "rejected", "expired", "discarded", "proposal_missing", "proposal_invalid"} {
		action(final, st, at(31), nil, f.daysAgo(30))
	}
	config(final, old, false)

	f.pushConfigsKept(task, action, config, old, at)

	if _, err := f.sweeper().PreviewGlobal(ctx, retention.GlobalPolicy{}); err != nil {
		t.Errorf("PreviewGlobal: %v", err)
	}
	for _, r := range f.expect {
		var n int
		if err := f.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+r.table+` WHERE `+r.idCol+` = $1`, r.id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("preview removed %s %s (n=%d, err=%v)", r.table, r.id, n, err)
		}
	}
	counts, err := f.sweeper().SweepGlobal(ctx, retention.GlobalPolicy{})
	if err != nil {
		t.Errorf("SweepGlobal: %v", err)
	}
	if counts.A2APushConfigs != 5 {
		t.Errorf("push configs removed = %d, want the 5 seeded above (pc-purged-old, pt-done, pt-closed, pt-done-executed, pt-done-final)", counts.A2APushConfigs)
	}
	f.verify()
}

// pushConfigsKept seeds the rows the sweep must keep, each kept by one term
// of pushConfigSettledWhere (split from pushConfigs for length).
func (f *retentionFixture) pushConfigsKept(task func(string, string, time.Time) string,
	action func(string, string, any, any, time.Time), config func(string, time.Time, bool),
	old time.Time, at func(int) any) {
	// Stays, one reason each: a task ended 30 days ago whose only action is
	// in a non-final status, every timestamp old.
	for _, st := range []string{"staged", "pending", "approved", "executing", "unknown"} {
		id := task("pt-open-"+st, "COMPLETED", f.daysAgo(30))
		action(id, st, nil, nil, f.daysAgo(29))
		config(id, old, true)
	}
	// Stays: a final action decided 3 days ago (decided_at alone).
	decided := task("pt-recent-decided", "COMPLETED", f.daysAgo(30))
	action(decided, "rejected", at(3), nil, f.daysAgo(29))
	config(decided, old, true)
	// Stays: an action executed 6 days ago (executed_at alone).
	executed := task("pt-recent-executed", "COMPLETED", f.daysAgo(20))
	action(executed, "executed", at(8), at(6), f.daysAgo(10))
	config(executed, old, true)
	// Stays: an action expired 3 days ago (expires_at alone; an expiry
	// writes no other timestamp).
	expired := task("pt-recent-expired", "COMPLETED", f.daysAgo(30))
	action(expired, "expired", nil, nil, f.daysAgo(3))
	config(expired, old, true)
	// Stays: a final action whose expires_at is 3 days ago (the expires_at
	// term applies to every status, so it only ever keeps a row longer).
	rejectedLate := task("pt-recent-expires-final", "COMPLETED", f.daysAgo(30))
	action(rejectedLate, "rejected", at(31), nil, f.daysAgo(3))
	config(rejectedLate, old, true)
	// Stays: a settled task whose config was set again 6 days ago.
	config(task("pt-config-reset", "COMPLETED", f.daysAgo(30)), f.daysAgo(6), true)
	// Stays: a task ended 6 days ago.
	config(task("pt-done-young", "CANCELLED", f.daysAgo(6)), old, true)
	// Stays: a task still running after 30 days.
	config(task("pt-running", "RUNNING", f.daysAgo(30)), old, true)
}
