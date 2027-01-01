package cli

// GitHub #1451: `vornikctl secrets scan-history` ended after ten minutes with
// "context deadline exceeded", printed no counts, and with --apply left no
// admin_audit row for the rows it had already rewritten. These tests run the
// whole run (all six stores, record, report) on SQLite; the Postgres half is
// secrets_scan_run_1451_integration_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// stoppingAudit counts the per-row records and ends the run at the n-th one, as
// a Ctrl-C at that moment would, or fails there when fail is set.
type stoppingAudit struct {
	persistence.SecretRedactionAuditRepository
	at      int
	stop    context.CancelFunc
	fail    error
	records int
}

func (a *stoppingAudit) Record(ctx context.Context, ev []persistence.SecretRedactionEvent) error {
	a.records++
	if a.records == a.at {
		if a.fail != nil {
			return a.fail
		}
		a.stop()
	}
	return a.SecretRedactionAuditRepository.Record(ctx, ev)
}

type run1451 struct {
	scanHistoryRun
	out, progress *bytes.Buffer
	project       string
}

func newRun1451(t *testing.T, env scanEnv, admin persistence.AdminAuditRepository, project string) run1451 {
	t.Helper()
	r := run1451{out: &bytes.Buffer{}, progress: &bytes.Buffer{}, project: project}
	env.progress = &scanProgress{out: r.progress}
	r.scanHistoryRun = scanHistoryRun{env: env, admin: admin, detector: det414(t), sel: strong414(t),
		// The prompt stores have no project; leave what others stored alone.
		since: time.Now().Add(-time.Minute), project: project, apply: true, out: r.out}
	return r
}

// seedTools1451 writes n tool rows that each hold a key, and one that does not.
func seedTools1451(t *testing.T, env scanEnv, project string, n int) {
	t.Helper()
	for i := range n + 1 {
		out := "reply " + gh414 + " done"
		if i == n {
			out = "nothing here"
		}
		if _, err := env.db.Exec(`INSERT INTO tool_audit_log
			(id, project_id, task_id, execution_id, tool_name, tool_input, tool_output, created_at)
			VALUES ($1, $2, 't', 'e', 'bash', '{}', $3, $4)`,
			fmt.Sprintf("%s-%d", project, i), project, out,
			env.bindTime(time.Now().UTC().Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func dirtyTools1451(t *testing.T, env scanEnv, project string) (n int) {
	t.Helper()
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM tool_audit_log WHERE project_id = $1 AND tool_output LIKE $2`,
		project, "%"+gh414+"%").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func adminRows1451(t *testing.T, admin persistence.AdminAuditRepository, project string) (out []map[string]any) {
	t.Helper()
	rows, err := admin.List(context.Background(), persistence.AdminAuditFilter{PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Target != project {
			continue
		}
		var after map[string]any
		if err := json.Unmarshal([]byte(row.After), &after); err != nil {
			t.Fatalf("the After payload is no JSON: %s", row.After)
		}
		after["action"] = row.Action
		out = append(out, after)
	}
	return out
}

// runStoppedApplySuite stops an --apply run while it rewrites the third of five
// rows, then runs it again to the end. Both drivers.
func runStoppedApplySuite1451(t *testing.T, env scanEnv, admin persistence.AdminAuditRepository, project string) {
	seedTools1451(t, env, project, 5)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	realAudit := env.audit
	hooked := &stoppingAudit{SecretRedactionAuditRepository: realAudit, at: 3, stop: stop}
	env.audit = hooked
	r := newRun1451(t, env, admin, project)

	err := r.run(ctx)
	if err == nil || !strings.Contains(err.Error(), "INCOMPLETE") {
		t.Fatalf("a stopped run must end with an error that says so, got %v", err)
	}
	// The row in hand is finished, record included; the next one is not begun.
	if dirty := dirtyTools1451(t, env, project); dirty != 2 || hooked.records != 3 {
		t.Errorf("%d rows still hold the key and %d were recorded; want 2 and 3", dirty, hooked.records)
	}
	var recorded int
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM secret_redaction_audit WHERE project_id = $1 AND source = 'scan'`,
		project).Scan(&recorded); err != nil || recorded != 3 {
		t.Errorf("secret_redaction_audit rows: %d, %v; want 3", recorded, err)
	}
	rows := adminRows1451(t, admin, project)
	if len(rows) != 1 {
		t.Fatalf("admin_audit rows after the stopped run: %d, want 1", len(rows))
	}
	for k, want := range map[string]any{"action": "secrets.scan-history.apply", "complete": false,
		"rows_scanned": 6.0, "rows_matched": 5.0, "rows_redacted": 3.0, "rules": "strong",
		"stopped_in": "tool_audit_log", "stopped_by": "signal"} {
		if rows[0][k] != want {
			t.Errorf("admin_audit %s = %v, want %v", k, rows[0][k], want)
		}
	}
	// Not limited by --project, and the row says so (GitHub #1586).
	if got := fmt.Sprint(rows[0]["every_project"]); got != "[chat_system_prompts step_prompts]" {
		t.Errorf("admin_audit every_project = %s", got)
	}
	report := r.out.String()
	for _, want := range []string{
		"tool_audit_log: scanned 6 row(s), 5 contained secret-shaped value(s), 3 redacted (INCOMPLETE",
		"chat_audit_log: NOT SCANNED", "step_prompts: NOT SCANNED", "\nINCOMPLETE",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	if p := r.progress.String(); !strings.Contains(p, "tool_audit_log: STOPPED, 6 row(s) scanned, 5 matched, 3 redacted") {
		t.Errorf("progress: %s", p)
	}

	// Again, to the end: only the two rows left are rewritten.
	env.audit = realAudit
	r = newRun1451(t, env, admin, project)
	if err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if dirty := dirtyTools1451(t, env, project); dirty != 0 {
		t.Errorf("%d rows still hold the key after the second run", dirty)
	}
	if strings.Contains(r.out.String(), "INCOMPLETE") || strings.Contains(r.out.String(), "NOT SCANNED") {
		t.Errorf("a complete run calls itself incomplete:\n%s", r.out)
	}
	if n := len(adminRows1451(t, admin, project)); n != 2 {
		t.Errorf("admin_audit rows after the second run: %d, want 2", n)
	}
	for _, target := range r.scanTargets() {
		if !strings.Contains(r.progress.String(), target.table+": done") {
			t.Errorf("no progress line for %s:\n%s", target.table, r.progress)
		}
	}
}

func TestScanHistory1451_StoppedApplyKeepsItsRecord_SQLite(t *testing.T) {
	db := sqlitetest.Memory(t)
	runStoppedApplySuite1451(t, sqliteScanEnv(db.DB), sqlite.NewAdminAuditRepository(db.DB), "scan1451-lite")
}

// A run that ends on an error, not a signal, is recorded the same way, and the
// row whose own record failed counts as redacted.
func TestScanHistory1451_FailedApplyKeepsItsRecord(t *testing.T) {
	db := sqlitetest.Memory(t)
	env, admin := sqliteScanEnv(db.DB), sqlite.NewAdminAuditRepository(db.DB)
	seedTools1451(t, env, "p", 4)
	env.audit = &stoppingAudit{SecretRedactionAuditRepository: env.audit, at: 2, fail: errors.New("disk full")}
	r := newRun1451(t, env, admin, "p")
	r.asJSON = true
	if err := r.run(context.Background()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("got %v", err)
	}
	rows := adminRows1451(t, admin, "p")
	if len(rows) != 1 || rows[0]["rows_redacted"] != 2.0 || rows[0]["stopped_by"] != "error" || rows[0]["complete"] != false {
		t.Errorf("admin_audit: %v", rows)
	}
	var out struct {
		RowsRedacted int      `json:"rows_redacted"`
		Incomplete   bool     `json:"incomplete"`
		NotScanned   []string `json:"not_scanned"`
	}
	if err := json.Unmarshal(r.out.Bytes(), &out); err != nil {
		t.Fatalf("stdout is no JSON: %v\n%s", err, r.out)
	}
	if !out.Incomplete || out.RowsRedacted != 2 || len(out.NotScanned) != 6 {
		t.Errorf("report: %+v", out)
	}
}

// A run stopped before it read a row still records that it was started.
func TestScanHistory1451_StoppedSampleAndApplyAreRecorded(t *testing.T) {
	db := sqlitetest.Memory(t)
	env, admin := sqliteScanEnv(db.DB), sqlite.NewAdminAuditRepository(db.DB)
	r := newRun1451(t, env, admin, "p")
	r.sampleN = 3
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := r.run(ctx); err == nil {
		t.Fatal("a stopped run must end with an error")
	}
	got := map[any]any{}
	for _, row := range adminRows1451(t, admin, "p") {
		got[row["action"]] = row["complete"]
	}
	if len(got) != 2 || got["secrets.scan-history.sample"] != false || got["secrets.scan-history.apply"] != false {
		t.Errorf("admin_audit: %v", got)
	}

	// A dry run records nothing, and still ends with an error when stopped.
	dry := newRun1451(t, env, admin, "dry")
	dry.apply = false
	if err := dry.run(ctx); err == nil || !strings.Contains(dry.out.String(), "INCOMPLETE") {
		t.Errorf("stopped dry run: %v\n%s", err, dry.out)
	}
	if n := len(adminRows1451(t, admin, "dry")); n != 0 {
		t.Errorf("a dry run wrote %d admin_audit rows", n)
	}
}

type brokenAdmin1451 struct {
	persistence.AdminAuditRepository
}

func (brokenAdmin1451) Insert(context.Context, *persistence.AdminAuditEntry) error {
	return errors.New("connection refused")
}

type closedPipe1451 struct{}

func (closedPipe1451) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Output that nobody reads costs the report, not the record.
func TestScanHistory1451_ClosedOutputKeepsTheRecord(t *testing.T) {
	db := sqlitetest.Memory(t)
	env, admin := sqliteScanEnv(db.DB), sqlite.NewAdminAuditRepository(db.DB)
	seedTools1451(t, env, "p", 1)
	r := newRun1451(t, env, admin, "p")
	r.env.progress = &scanProgress{out: closedPipe1451{}}
	r.scanHistoryRun.out = closedPipe1451{}
	if err := r.run(context.Background()); err == nil || !strings.Contains(err.Error(), "print the report") {
		t.Errorf("got %v", err)
	}
	if rows := adminRows1451(t, admin, "p"); len(rows) != 1 || rows[0]["complete"] != true {
		t.Errorf("admin_audit: %v", rows)
	}
}

// The insert's error used to be dropped: the rows were rewritten, nothing said
// so, and the command exited 0.
func TestScanHistory1451_AFailedAuditRowIsAnError(t *testing.T) {
	db := sqlitetest.Memory(t)
	env := sqliteScanEnv(db.DB)
	seedTools1451(t, env, "p", 1)
	r := newRun1451(t, env, brokenAdmin1451{}, "p")
	err := r.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "record this by hand") || !strings.Contains(err.Error(), `"rows_redacted":1`) {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(r.out.String(), "1 redacted") {
		t.Errorf("the counts are missing:\n%s", r.out)
	}
}

// A step prompt that holds a key is moved to its new hash whole: part, size and
// age come along, and the outcome row points at it. Until #1451 the INSERT
// lacked two required columns, so an --apply run over any such prompt ended
// there with an error. Both drivers.
func runStepPromptSuite1451(t *testing.T, env scanEnv, project string) {
	ctx, db := context.Background(), env.db
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	body, clean := "Příkaz "+project+" "+gh414+" end", "Příkaz "+project+" [REDACTED:github_pat] end"
	store := contentStores[1]
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM execution_step_outcomes WHERE project_id = $1`, project)
		_, _ = db.Exec(`DELETE FROM step_prompts WHERE hash IN ($1, $2)`, store.hash(body), store.hash(clean))
	})
	if _, err := db.Exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) VALUES ($1, 'user', $2, $3, $4)`,
		store.hash(body), body, len(body), env.bindTime(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO execution_step_outcomes
		(id, project_id, task_id, execution_id, step_id, role, model, outcome, recorded_at, hallucination_signals, prompt_user_hash, prompt_system_hash)
		VALUES ($1, $1, 't', 'e', 'write', 'writer', 'm', 'ok', $2, '[]', $3, 'other')`,
		project, env.bindTime(old), store.hash(body)); err != nil {
		t.Fatal(err)
	}
	res, err := scanContentStore(ctx, env, store, det414(t), time.Time{}, true, strong414(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowsRedacted < 1 {
		t.Errorf("redacted %d rows", res.RowsRedacted)
	}
	// A body that somebody else removed since it was read is not counted, and
	// the outcome row is not pointed at a prompt that does not exist.
	gone := contentStoreHit{oldHash: "other", newBody: "never stored " + project}
	if rewritten, err := rekeyPromptBody(ctx, env, store, gone); rewritten || err != nil {
		t.Errorf("a vanished prompt: rewritten %v, %v", rewritten, err)
	}
	var part, stored, system string
	var size, since int
	if err := db.QueryRow(`SELECT p.part, p.body, p.bytes, o.prompt_system_hash,
			(SELECT COUNT(*) FROM step_prompts q WHERE q.hash = p.hash AND q.created_at = $2)
		FROM execution_step_outcomes o JOIN step_prompts p ON p.hash = o.prompt_user_hash WHERE o.id = $1`,
		project, env.bindTime(old)).Scan(&part, &stored, &size, &system, &since); err != nil {
		t.Fatalf("the outcome row points at no prompt: %v", err)
	}
	if part != "user" || stored != clean || size != len(clean) || since != 1 || system != "other" {
		t.Errorf("part %q, body %q, bytes %d (want %d), age kept %d, system %q", part, stored, size, len(clean), since, system)
	}
	var left int
	if err := db.QueryRow(`SELECT COUNT(*) FROM step_prompts WHERE hash = $1`, store.hash(body)).Scan(&left); err != nil || left != 0 {
		t.Errorf("the raw prompt is still there: %d, %v", left, err)
	}
}

// Every column that refers to a stored text follows it. input_hash and
// result_hash did not: --apply would have left the outcome row pointing at a text
// it had just deleted, and the next sweep would have removed the redacted copy.
// Found at: review (observed at integration), before --apply had ever worked.
func runStepTextColumnsSuite1451(t *testing.T, env scanEnv, project string) {
	ctx, db, store := context.Background(), env.db, contentStores[1]
	at := env.bindTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	for part, column := range map[string]string{"system": "prompt_system_hash", "user": "prompt_user_hash", "tools": "prompt_tools_hash", "input": "input_hash", "result": "result_hash"} {
		id := project + "-" + part
		body, clean := `{"m":"`+id+" "+gh414+`"}`, `{"m":"`+id+` [REDACTED:github_pat]"}`
		t.Cleanup(func() {
			_, _ = db.Exec(`DELETE FROM execution_step_outcomes WHERE id = $1`, id)
			_, _ = db.Exec(`DELETE FROM step_prompts WHERE hash IN ($1, $2)`, store.hash(body), store.hash(clean))
		})
		if _, err := db.Exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) VALUES ($1, $2, $3, $4, $5)`,
			store.hash(body), part, body, len(body), at); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO execution_step_outcomes
			(id, project_id, task_id, execution_id, step_id, role, model, outcome, recorded_at, hallucination_signals, `+column+`)
			VALUES ($1, $2, 't', $1, 'write', 'writer', 'm', 'ok', $3, '[]', $4)`,
			id, project, at, store.hash(body)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := scanContentStore(ctx, env, store, det414(t), time.Time{}, true, strong414(t), 0); err != nil {
		t.Fatal(err)
	}
	for part, column := range map[string]string{"system": "prompt_system_hash", "user": "prompt_user_hash", "tools": "prompt_tools_hash", "input": "input_hash", "result": "result_hash"} {
		id := project + "-" + part
		var stored string
		if err := db.QueryRow(`SELECT p.body FROM execution_step_outcomes o JOIN step_prompts p ON p.hash = o.`+column+` WHERE o.id = $1`, id).Scan(&stored); err != nil {
			t.Errorf("%s: the outcome row points at no text: %v", column, err)
		} else if want := `{"m":"` + id + ` [REDACTED:github_pat]"}`; stored != want {
			t.Errorf("%s: stored %q, want %q", column, stored, want)
		}
	}
}

func TestScanHistory1451_EveryStepTextColumnFollows_SQLite(t *testing.T) {
	db := sqlitetest.Memory(t)
	runStepTextColumnsSuite1451(t, sqliteScanEnv(db.DB), "columns1451-lite")
}

func TestScanHistory1451_StepPromptIsRedacted_SQLite(t *testing.T) {
	db := sqlitetest.Memory(t)
	runStepPromptSuite1451(t, sqliteScanEnv(db.DB), "prompt1451-lite")
}

// Neither progress, nor the report, nor an audit row holds a value, over all
// six stores. The two prompt stores are re-keyed on SQLite here too.
func TestScanHistory1451_NoValueInProgressOrRecord(t *testing.T) {
	db := sqlitetest.Memory(t)
	env, admin := sqliteScanEnv(db.DB), sqlite.NewAdminAuditRepository(db.DB)
	seedTools1451(t, env, "", 2)
	now := env.bindTime(time.Now().UTC())
	body := "Use " + gh414 + " to deploy"
	if _, err := db.Exec(`INSERT INTO chat_system_prompts (hash, body, created_at) VALUES ($1, $2, $3)`,
		persistence.HashChatSystemPrompt(body), body, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO step_prompts (hash, part, body, bytes, created_at) VALUES ($1, 'user', $2, 1, $3)`,
		persistence.HashStepPrompt(body), body, now); err != nil {
		t.Fatal(err)
	}
	r := newRun1451(t, env, admin, "")
	r.sampleN = 2
	everyTime := &scanProgress{out: r.progress}
	r.env.progress = everyTime
	if err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, store := range contentStores {
		if !strings.Contains(r.out.String(), store.table+": scanned 1 row(s), 1 contained secret-shaped value(s), 1 redacted") {
			t.Errorf("%s was not re-keyed:\n%s", store.table, r.out)
		}
	}
	// The lines in between, with their ten seconds passed.
	everyTime.next = time.Time{}
	everyTime.scanned("tool_audit_log", 7)
	everyTime.scanned("tool_audit_log", 8) // too soon
	everyTime.next = time.Time{}
	everyTime.redacted("tool_audit_log", 1, 2)
	p := r.progress.String()
	if !strings.Contains(p, "tool_audit_log: 7 row(s) scanned so far\ntool_audit_log: 1 of 2 row(s) redacted so far\n") {
		t.Errorf("progress lines: %s", p)
	}
	noFragment414(t, "progress", p, gh414)
	noFragment414(t, "the report", r.out.String(), gh414)
	noFragment414(t, "admin_audit", fmt.Sprint(adminRows1451(t, admin, "")), gh414)
}
