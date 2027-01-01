//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// What an erasure does with the rows nobody linked (GitHub #1397; Art 17
// redaction design §15.22), on a real database.

type noArtifacts struct{}

func (noArtifacts) EraseDocument(context.Context, string) (datasubject.ArtifactErasureCounts, string, error) {
	return datasubject.ArtifactErasureCounts{}, "", nil
}

func (noArtifacts) EraseArtifact(context.Context, string) (datasubject.ArtifactErasureCounts, error) {
	return datasubject.ArtifactErasureCounts{}, errors.New("no artifact in this test")
}

type fixedIdentifiers []string

func (f fixedIdentifiers) Identifiers(context.Context, string) ([]string, error) { return f, nil }

type person1397 struct {
	t    *testing.T
	db   *DB
	repo *DataSubjectRepository
}

func (p person1397) exec(q string, args ...any) {
	p.t.Helper()
	if _, err := p.db.DB.ExecContext(context.Background(), q, args...); err != nil {
		p.t.Fatalf("%s: %v", q, err)
	}
}

func (p person1397) text(q string, args ...any) string {
	p.t.Helper()
	var v sql.NullString
	if err := p.db.DB.QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		p.t.Fatalf("%s: %v", q, err)
	}
	return v.String
}

func newPerson1397(t *testing.T) person1397 {
	db, repo := channelSessionRepo(t)
	p := person1397{t, db, repo}
	clean := func() {
		for _, q := range []string{`DELETE FROM missions WHERE id LIKE 'q97-%'`, `DELETE FROM tasks WHERE id LIKE 'q97-%'`,
			`DELETE FROM executions WHERE id LIKE 'q97-%'`, `DELETE FROM execution_step_outcomes WHERE id LIKE 'q97-%'`,
			`DELETE FROM chat_audit_log WHERE id LIKE 'q97-%'`, `DELETE FROM chat_system_prompts WHERE body LIKE '%q97%'`,
			`DELETE FROM step_prompts WHERE body LIKE '%q97%'`, `DELETE FROM intent_verdicts WHERE id LIKE 'q97-%'`,
			`DELETE FROM dispatcher_reminders WHERE id LIKE 'q97-%'`, `DELETE FROM llm_response_cache WHERE cache_key LIKE 'q97-%'`,
			`DELETE FROM api_keys WHERE id LIKE 'q97-%'`, `DELETE FROM key_claim_attempts WHERE id LIKE 'q97-%'`,
			`DELETE FROM operator_identity_link WHERE operator_id LIKE '%q97-%'`, `DELETE FROM groups WHERE id LIKE 'q97-%'`,
			`DELETE FROM users WHERE id LIKE 'q97-%'`, `DELETE FROM execution_live_events WHERE execution_id LIKE 'q97-%'`,
			`DELETE FROM data_subject_requests WHERE subject_id = 'ds_w42_a'`} {
			p.exec(q)
		}
		// What other tests left of runs that never existed keeps every erasure open (GitHub #1450).
		for _, rt := range persistence.RunTablesFor(true) {
			p.exec(`DELETE FROM ` + rt.Name + ` WHERE ` + rt.OwnerGone())
		}
		p.exec(`UPDATE execution_step_outcomes SET ` + persistence.StepOutcomeEmpty() + ` WHERE ` + persistence.StepOutcomeWordsLeft())
	}
	clean()
	t.Cleanup(clean)
	for id, name := range map[string]string{"q97-jane": "Jane Doe", "q97-bob": "Bob Example"} {
		p.exec(`INSERT INTO users (id, display_name) VALUES ($1, $2)`, id, name)
		p.exec(`INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix) VALUES ($1, 'q97', $2, $1, 'sk')`, id+"-key", name+"'s laptop")
		p.exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ($1, $2, 'api_key', $3)`, id+"-idn", id, id+"-key")
		p.exec(`INSERT INTO key_claim_attempts (id, key_id) VALUES ($1, $1)`, id+"-key")
		p.exec(`INSERT INTO ui_sessions (id, token_hash, user_id, provider, expires_at) VALUES ($1, $1, $2, 'local', NOW())`, id+"-ses", id)
		p.exec(`INSERT INTO link_codes (code_hash, user_id, expires_at) VALUES ($1, $2, NOW())`, id+"-code", id)
		p.exec(`INSERT INTO groups (id, name, role) VALUES ($1, $2, 'user')`, id+"-own", "auto-user-"+id)
		p.exec(`INSERT INTO group_members (group_id, user_id) VALUES ($1, $2)`, id+"-own", id)
	}
	p.exec(`INSERT INTO groups (id, name, role) VALUES ('q97-team', 'q97-team', 'user')`)
	p.exec(`INSERT INTO group_members (group_id, user_id) VALUES ('q97-team', 'q97-jane'), ('q97-team', 'q97-bob')`)
	p.exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ('q97-tg', 'q97-jane', 'telegram', '970001')`)
	p.exec(`INSERT INTO operator_identity_link (channel_speaker_id, operator_id) VALUES ('telegram:970001', 'account:q97-jane'), ('telegram:970002', 'account:q97-bob')`)
	for id, who := range map[string]string{"q97-r1": "telegram:970001", "q97-r2": "account:q97-jane", "q97-r3": "telegram:970002"} {
		p.exec(`INSERT INTO dispatcher_reminders (id, operator_id, channel, channel_ref, fire_at, content) VALUES ($1, $2, 'telegram', '1', NOW(), 'milk')`, id, who)
	}
	for _, id := range []string{"q97-jane-idn", "q97-tg"} {
		if err := repo.AddLink(context.Background(), "ds_w42_a", datasubject.Link{Table: datasubject.TableUserIdentities, RowID: id,
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// task stores an ended task with one run whose every text names Jane.
func (p person1397) task(id, status, actor string, parent any) {
	const says = `{"q97":"Jane Doe asks","chat":970001,"deep":"{\"who\":\"Jane Doe\"}"}`
	p.exec(`INSERT INTO tasks (id, project_id, status, payload, result_envelope, last_error, created_by_actor, parent_task_id)
		VALUES ($1, 'q97', $2, $3::jsonb, $3::jsonb, 'Jane Doe broke it', $4, $5)`, id, status, says, sql.NullString{String: actor, Valid: actor != ""}, parent)
	p.exec(`INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status, result, state_snapshot)
		VALUES ($1, $2, 'q97', 'w', '1', 'COMPLETED', $3::jsonb, $3::jsonb)`, id+"-run", id, says)
	p.exec(`INSERT INTO execution_live_events (execution_id, seq, kind, payload) VALUES ($1, 1, 'k', $2::jsonb)`, id+"-run", says)
	prompt := "q97 do what Jane Doe asks"
	p.exec(`INSERT INTO step_prompts (hash, part, body, bytes) VALUES ($1, 'user', $2, $3) ON CONFLICT DO NOTHING`,
		persistence.HashStepPrompt(prompt), prompt, len(prompt))
	p.exec(`INSERT INTO execution_step_outcomes (id, project_id, task_id, execution_id, step_id, role, model, outcome, prompt_user_hash)
		VALUES ($1, 'q97', $2, $3, 's', 'r', 'm', 'success', $4)`, id+"-step", id, id+"-run", persistence.HashStepPrompt(prompt))
	p.exec(`INSERT INTO intent_verdicts (id, project_id, task_id, tool_name, tool_args, heuristic_risk, heuristic_rec, final_risk, final_rec)
		VALUES ($1, 'q97', $2, 't', 'to Jane Doe', 'low', 'allow', 'low', 'allow')`, id+"-verdict", id)
}

// texts is everything stored for a task.
func (p person1397) texts(id string) string {
	return p.text(`SELECT t.payload::text || t.result_envelope::text || t.last_error || e.result::text || e.state_snapshot::text || l.payload::text || s.body || v.tool_args
		FROM tasks t JOIN executions e ON e.task_id = t.id JOIN execution_live_events l ON l.execution_id = e.id
		JOIN execution_step_outcomes o ON o.execution_id = e.id JOIN step_prompts s ON s.hash = o.prompt_user_hash
		JOIN intent_verdicts v ON v.task_id = t.id WHERE t.id = $1`, id)
}

func (p person1397) erase() *datasubject.ErasureResult {
	p.t.Helper()
	res, err := p.tryErase()
	if err != nil {
		p.t.Fatalf("%v: %+v", err, res)
	}
	return res
}

func (p person1397) tryErase() (*datasubject.ErasureResult, error) {
	p.t.Helper()
	ctx := context.Background()
	links, err := p.repo.ListLinks(ctx, "ds_w42_a")
	if err != nil {
		p.t.Fatal(err)
	}
	items, err := p.repo.CollectItems(ctx, "ds_w42_a", links)
	if err != nil {
		p.t.Fatal(err)
	}
	plan, err := datasubject.PlanErasure(datasubject.Request{ID: "q97-req", SubjectID: "ds_w42_a", Kind: datasubject.RequestErasure,
		State: datasubject.StateVerified, VerifiedAt: time.Now(), VerifiedBy: "op", ErasureGround: datasubject.GroundConsentWithdrawn}, items, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	e := &datasubject.Executor{Rows: p.repo, Person: p.repo, Artifacts: noArtifacts{}, Access: NewIdentityRepository(p.db.DB),
		Redact: &datasubject.RedactDeps{Identifiers: fixedIdentifiers{"Jane Doe", "q97-jane", "970001"}, Transcripts: p.repo, ApplyWithoutReview: true}}
	return e.Execute(ctx, plan)
}

func TestIntegrationErase1397_RowsThatAreOnlyThePersons(t *testing.T) {
	p := newPerson1397(t)
	p.exec(`INSERT INTO llm_response_cache (cache_key, model, purpose, response_content) VALUES
		('q97-plain', 'm', 'p', 'JANE DOE said'), ('q97-other', 'm', 'p', 'Jane Do_ said')`)
	res := p.erase()
	if !res.Complete() {
		t.Fatalf("deferred %+v, failed %+v", res.Deferred, res.Failed)
	}
	for q, want := range map[string]string{
		`SELECT string_agg(user_id, ',') FROM ui_sessions WHERE user_id LIKE 'q97-%'`:                                         "q97-bob",
		`SELECT string_agg(user_id, ',') FROM link_codes WHERE user_id LIKE 'q97-%'`:                                          "q97-bob",
		`SELECT string_agg(key_id, ',') FROM key_claim_attempts WHERE key_id LIKE 'q97-%'`:                                    "q97-bob-key",
		`SELECT string_agg(operator_id, ',') FROM operator_identity_link WHERE operator_id LIKE '%q97-%'`:                     "account:q97-bob",
		`SELECT string_agg(id, ',') FROM dispatcher_reminders WHERE id LIKE 'q97-%'`:                                          "q97-r3",
		`SELECT string_agg(id, ',' ORDER BY id) FROM groups WHERE id LIKE 'q97-%'`:                                            "q97-bob-own,q97-team",
		`SELECT string_agg(user_id, ',') FROM group_members WHERE group_id = 'q97-team'`:                                      "q97-bob",
		`SELECT string_agg(name, ',' ORDER BY name) FROM api_keys WHERE id LIKE 'q97-%'`:                                      "Bob Example's laptop," + datasubject.ErasedKeyName,
		`SELECT string_agg(cache_key, ',') FROM llm_response_cache WHERE cache_key LIKE 'q97-%'`:                              "q97-other",
		`SELECT string_agg(display_name, ',' ORDER BY id) FROM users WHERE id LIKE 'q97-%' AND access_revoked_at IS NOT NULL`: datasubject.ErasedAccountName,
	} {
		if got := p.text(q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	// The person reads what was done, by kind of record.
	var told []string
	for _, e := range res.Narrative(nil).Entries {
		told = append(told, string(e.Table)+": "+e.Outcome)
	}
	for _, want := range []string{"dispatcher_reminders: 2 record(s)", "ui_sessions: 1 record(s)", "api_keys: The label of 1 key(s)"} {
		if !slices.ContainsFunc(told, func(s string) bool { return strings.HasPrefix(s, want) }) {
			t.Errorf("the report does not say %q: %q", want, told)
		}
	}
}

// An account with a sign-in that is not part of the erasure stays usable.
func TestIntegrationErase1397_AnAccountInUseKeepsItsRows(t *testing.T) {
	p := newPerson1397(t)
	p.exec(`INSERT INTO user_identities (id, user_id, channel, external_id) VALUES ('q97-mail', 'q97-jane', 'email', 'shared@example.com')`)
	p.erase()
	for _, table := range []string{"ui_sessions", "link_codes", "group_members"} {
		if p.text(`SELECT COUNT(*) FROM `+table+` WHERE user_id = 'q97-jane'`) == "0" {
			t.Errorf("%s: the rows of an account in use went", table)
		}
	}
	if p.text(`SELECT COUNT(*) FROM dispatcher_reminders WHERE id = 'q97-r1'`) != "0" {
		t.Error("her reminder stayed")
	}
}

func TestIntegrationErase1397_TheOnlyAdministratorIsDeferred(t *testing.T) {
	p := newPerson1397(t)
	p.exec(`UPDATE groups SET role = 'admin' WHERE id = 'q97-jane-own'`)
	if n := p.text(`SELECT COUNT(*) FROM group_members m JOIN groups g ON g.id = m.group_id WHERE g.role = 'admin' AND m.user_id <> 'q97-jane'`); n != "0" {
		t.Skipf("the test database has %s other administrators", n)
	}
	res := p.erase()
	if len(res.Deferred) != 1 || res.Deferred[0].Table != datasubject.TableUsers || !strings.Contains(res.Deferred[0].Reason, "only administrator") {
		t.Errorf("deferred: %+v", res.Deferred)
	}
	if p.text(`SELECT COUNT(*) FROM ui_sessions WHERE user_id = 'q97-jane'`) != "1" {
		t.Error("the sessions of a kept account went")
	}
}

func TestIntegrationErase1397_RecordsOfWorkAreMasked(t *testing.T) {
	p := newPerson1397(t)
	p.exec(`INSERT INTO chat_audit_log (id, ts, chat_id, user_id, project_id, role_used, model, system_prompt_hash, user_message, tool_calls_json, response, iterations, duration_ms, cost_usd)
		VALUES ('q97-turn', NOW(), 'telegram:970001', 'telegram:970001', 'q97', 'r', 'm', 'q97-gone', 'hi', '[]', 'ho', 1, 1, 0)`)
	p.exec(`INSERT INTO chat_system_prompts (hash, body) VALUES ('q97-gone', 'q97 about Jane Doe')`)
	if err := p.repo.AddLink(context.Background(), "ds_w42_a", datasubject.Link{Table: datasubject.TableChatAuditLog, RowID: "q97-turn",
		Source: datasubject.SourceAuthenticated, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
	p.task("q97-t-user", "COMPLETED", "user:q97-jane", nil)
	p.task("q97-t-key", "FAILED", "api_key:q97-jane-key", nil)
	p.task("q97-t-child", "COMPLETED", "", "q97-t-user")
	p.task("q97-t-chat", "COMPLETED", "", nil)
	p.exec(`UPDATE tasks SET chat_turn_id = 'q97-turn' WHERE id = 'q97-t-chat'`)
	p.task("q97-t-live", "RUNNING", "user:q97-jane", nil)
	p.task("q97-t-bob", "COMPLETED", "user:q97-bob", nil)
	p.exec(`INSERT INTO intent_verdicts (id, project_id, chat_id, tool_name, tool_args, heuristic_risk, heuristic_rec, final_risk, final_rec)
		VALUES ('q97-v-chat', 'q97', 970001, 't', 'to Jane Doe', 'low', 'allow', 'low', 'allow')`)
	bob, live := p.texts("q97-t-bob"), p.texts("q97-t-live")

	res := p.erase()
	for _, id := range []string{"q97-t-user", "q97-t-key", "q97-t-child", "q97-t-chat"} {
		got := p.texts(id)
		if got == "" || strings.Contains(got, "Jane") || strings.Contains(got, "970001") || !strings.Contains(got, "asks") {
			t.Errorf("%s holds %s", id, got)
		}
	}
	// The check of a tool call is masked for her in every task of the project.
	if got := p.texts("q97-t-bob"); got != strings.TrimSuffix(bob, "to Jane Doe")+"to [person removed]" {
		t.Error("another person's task was changed")
	}
	if !strings.HasPrefix(p.texts("q97-t-live"), strings.TrimSuffix(live, "to Jane Doe")) {
		t.Error("the running task was changed")
	}
	if got := p.text(`SELECT COALESCE(chat_id, 0) || tool_args FROM intent_verdicts WHERE id = 'q97-v-chat'`); got != "0to [person removed]" {
		t.Errorf("the check of her chat's tool call: %q", got)
	}
	if got := p.text(`SELECT body FROM chat_system_prompts WHERE hash = 'q97-gone'`); got != "" {
		t.Errorf("the prompt of her deleted turn: %q", got)
	}
	if len(res.Deferred) != 1 || res.Deferred[0].LiveTaskID != "q97-t-live" {
		t.Fatalf("deferred: %+v", res.Deferred)
	}

	// The sign-ins are gone. The second run finds the task by the first report.
	p.exec(`INSERT INTO data_subject_requests (id, subject_id, kind, state, report_json)
		VALUES ('q97-req', 'ds_w42_a', 'erasure', 'verified', '{"result":{"deferred":[{"table":"tasks","row_id":"q97-t-live"}]}}')`)
	p.exec(`UPDATE tasks SET status = 'COMPLETED' WHERE id = 'q97-t-live'`)
	if res := p.erase(); !res.Complete() {
		t.Errorf("second run: %+v", res.Deferred)
	}
	if got := p.texts("q97-t-live"); got == "" || strings.Contains(got, "Jane") {
		t.Errorf("the ended task holds %s", got)
	}
}

func TestIntegrationErase1397_Missions(t *testing.T) {
	p := newPerson1397(t)
	for id, m := range map[string][2]string{"q97-m-hers": {"PAUSED", "user:q97-jane"}, "q97-m-active": {"ACTIVE", "console:q97-jane"},
		"q97-m-shared": {"STOPPED", "user:q97-bob"}, "q97-m-bob": {"STOPPED", "user:q97-bob"}} {
		p.exec(`INSERT INTO missions (id, project_id, charter, status, daily_token_limit, created_by, created_at, updated_at)
			VALUES ($1, 'q97', 'q97 water the plants. I am Jane Doe', $2, 1, $3, NOW(), NOW())`, id, m[0], m[1])
		p.exec(`INSERT INTO mission_messages (mission_id, seq, turn_no, kind, content, created_at) VALUES ($1, 1, 1, 'operator', 'Jane Doe wants water', NOW())`, id)
	}
	p.exec(`INSERT INTO mission_chat_replies (mission_id, reference, channel, session_id, speaker, author, told, created_at)
		VALUES ('q97-m-shared', 'r', 'telegram', '970001', '970001', 'user:q97-jane', false, NOW())`)
	const prompt = "q97 The charter: water the plants. I am Jane Doe"
	p.exec(`INSERT INTO chat_system_prompts (hash, body) VALUES ($1, $2)`, persistence.HashChatSystemPrompt(prompt), prompt)
	p.exec(`INSERT INTO chat_audit_log (id, ts, chat_id, user_id, project_id, role_used, model, system_prompt_hash, user_message, tool_calls_json, response, iterations, duration_ms, cost_usd)
		VALUES ('q97-call', NOW(), 'api:x', '', 'q97', 'external_api', 'm', $1, 'hi from Jane Doe', '[]', 'ho', 1, 1, 0)`, persistence.HashChatSystemPrompt(prompt))

	// The mission's own turn has neither chat nor person (GitHub #1484).
	const turnPrompt = "q97 You work on a mission: water the plants. I am Jane Doe"
	p.exec(`INSERT INTO chat_system_prompts (hash, body) VALUES ($1, $2)`, persistence.HashChatSystemPrompt(turnPrompt), turnPrompt)
	p.exec(`INSERT INTO chat_audit_log (id, ts, chat_id, user_id, project_id, role_used, model, system_prompt_hash, user_message, tool_calls_json, response, iterations, duration_ms, cost_usd)
		VALUES ('q97-turn', NOW(), '', '', 'q97', 'lead', 'm', $1, 'go on', '[]', 'Jane Doe wants water', 1, 1, 0)`, persistence.HashChatSystemPrompt(turnPrompt))

	res := p.erase()
	all := func(id string) string {
		return p.text(`SELECT m.charter || ' / ' || g.content FROM missions m JOIN mission_messages g ON g.mission_id = m.id WHERE m.id = $1`, id)
	}
	const masked, whole = "q97 water the plants. I am [person removed] / [person removed] wants water", "q97 water the plants. I am Jane Doe / Jane Doe wants water"
	for id, want := range map[string]string{"q97-m-hers": masked, "q97-m-shared": masked, "q97-m-active": whole, "q97-m-bob": whole} {
		if got := all(id); got != want {
			t.Errorf("%s reads %q", id, got)
		}
	}
	if got := p.text(`SELECT p.body || ' / ' || c.user_message FROM chat_audit_log c JOIN chat_system_prompts p ON p.hash = c.system_prompt_hash WHERE c.id = 'q97-call'`); got !=
		"q97 The charter: water the plants. I am [person removed] / hi from [person removed]" {
		t.Errorf("the mission's model call reads %q", got)
	}
	if got := p.text(`SELECT p.body || ' / ' || c.response FROM chat_audit_log c JOIN chat_system_prompts p ON p.hash = c.system_prompt_hash WHERE c.id = 'q97-turn'`); got !=
		"q97 You work on a mission: water the plants. I am [person removed] / [person removed] wants water" {
		t.Errorf("the mission's own turn reads %q", got)
	}
	if n := p.text(`SELECT COUNT(*) FROM chat_system_prompts WHERE body = $1`, prompt); n != "0" {
		t.Error("the prompt with her name is still stored")
	}
	if len(res.Deferred) != 1 || res.Deferred[0].RowID != "q97-m-active" || !strings.Contains(res.Deferred[0].Reason, "stop it, or edit the charter first") {
		t.Errorf("deferred: %+v", res.Deferred)
	}
}

// Every table that belongs to a task, a run or a mission is masked by an
// erasure, or is on the list of those that are not, with the reason. A new one
// fails here until somebody decides.
func TestIntegrationWorkTables(t *testing.T) {
	db, _ := channelSessionRepo(t)
	rows, err := db.DB.Query(`SELECT DISTINCT table_name FROM information_schema.columns JOIN information_schema.tables USING (table_schema, table_name)
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND column_name IN ('task_id', 'execution_id', 'mission_id') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	masked, left := subjectstore.WorkTables()
	n := 0
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		n++
		if slices.Contains(masked, table) == (left[table] != "") {
			t.Errorf("%s: masked %v, reason to leave it %q; want one of the two", table, slices.Contains(masked, table), left[table])
		}
	}
	if err := rows.Err(); err != nil || n < 40 {
		t.Errorf("examined %d tables (%v)", n, err)
	}
	t.Logf("examined %d tables", n)
}
