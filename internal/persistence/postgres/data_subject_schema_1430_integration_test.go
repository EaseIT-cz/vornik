//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1430 (Art 17 redaction design §15.24): every table is decided, and the
// places no list named are deleted or masked.

func schemaColumns1430(t *testing.T, db *sql.DB, q string) (out []repotest.SchemaColumn) {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c repotest.SchemaColumn
		if err := rows.Scan(&c.Table, &c.Name, &c.Type); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIntegrationSchemaDecidedForErasure_1430(t *testing.T) {
	pg := schemaColumns1430(t, newIntegrationDB(t).DB, `SELECT c.table_name, c.column_name, c.data_type
		FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = current_schema() AND t.table_type = 'BASE TABLE'`)
	repotest.CheckSchemaDecided(t, pg)
	lite := schemaColumns1430(t, sqlitetest.Memory(t).DB, `SELECT m.name, c.name, c.type
		FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	repotest.CheckDecidedTablesExist(t, slices.Concat(pg, lite))
}

func TestIntegrationErase1430_RowsNoListNamed(t *testing.T) {
	p := newPerson1397(t)
	clean := func() {
		for _, q := range []string{`DELETE FROM chat_memory_write_confirmations WHERE session_id LIKE 'q97-%'`,
			`DELETE FROM chat_memory_write_audit WHERE session_id LIKE 'q97-%'`, `DELETE FROM project_wizard_sessions WHERE id LIKE 'q97-%'`,
			`DELETE FROM fixit_sessions WHERE id LIKE 'q97-%'`, `DELETE FROM installation_onboarding_sessions WHERE id LIKE 'q97-%'`,
			`DELETE FROM companion_oauth_clients WHERE id = 'q97-app'`, `DELETE FROM mcp_oauth_tokens WHERE project_id = 'q97'`,
			`DELETE FROM agent_integration_approvals WHERE project_id = 'q97'`, `DELETE FROM project_memory_quarantine WHERE id LIKE 'q97-%'`,
			`DELETE FROM approver_devices WHERE id LIKE 'q97-%'`, `DELETE FROM approver_pairings WHERE code_hash LIKE 'q97-%'`,
			`DELETE FROM project_skills WHERE id LIKE 'q97-%'`, `DELETE FROM cross_project_calls WHERE id LIKE 'q97-%'`,
			`DELETE FROM project_spawns WHERE id LIKE 'q97-%'`} {
			p.exec(q)
		}
	}
	clean()
	t.Cleanup(clean)

	const says = `{"q97":["Jane Doe asks"]}`
	for id, who := range map[string][3]string{ // chat identity, account, key
		"q97-jane": {"telegram:970001", "account:q97-jane", "api_key_id:q97-jane-key"},
		"q97-bob":  {"telegram:970002", "account:q97-bob", "api_key_id:q97-bob-key"},
	} {
		for i, operator := range who[:2] {
			p.exec(`INSERT INTO chat_memory_write_confirmations (channel, session_id, content_fingerprint, scope, operator_id, expires_at)
				VALUES ('telegram', $1, 'f', 'shared', $2, NOW())`, id+string(rune('0'+i)), operator)
			p.exec(`INSERT INTO chat_memory_write_audit (channel, session_id, content_fingerprint, scope, operator_id, proposed_at, acknowledged_at)
				VALUES ('telegram', $1, 'f', 'shared', $2, NOW(), NOW())`, id+string(rune('0'+i)), operator)
		}
		p.exec(`INSERT INTO project_wizard_sessions (id, operator_id, transcript) VALUES ($1, $2, $3::jsonb)`, id, who[2], says)
		p.exec(`INSERT INTO fixit_sessions (id, operator_id, failure_kind, failure_ref_id, transcript) VALUES ($1, $2, 'task', $1, $3::jsonb)`, id, who[2], says)
		p.exec(`INSERT INTO installation_onboarding_sessions (id, operator_id, current_step, selected_use_case, transcript)
			VALUES ($1, $2, 'welcome', '', $3::jsonb)`, id, who[2], says)
		p.exec(`INSERT INTO companion_oauth_clients (id, client_name, redirect_uris, created_at) VALUES ('q97-app', 'a', '[]', NOW()) ON CONFLICT DO NOTHING`)
		p.exec(`INSERT INTO companion_oauth_tokens (id, token_hash, kind, client_id, key_id, user_id, resource, family_id, family_started_at, expires_at, created_at)
			VALUES ($1, $1, 'refresh', 'q97-app', $2, $1, 'r', 'f', NOW(), NOW(), NOW())`, id, id+"-key")
		p.exec(`INSERT INTO companion_oauth_codes (id, code_hash, client_id, key_id, user_id, redirect_uri, code_challenge, resource, family_id, expires_at, created_at)
			VALUES ($1, $1, 'q97-app', $2, $1, 'u', 'c', 'r', 'f', NOW(), NOW())`, id, id+"-key")
		p.exec(`INSERT INTO companion_oauth_device_codes (id, device_code_hash, user_code_hash, client_id, user_id, resource, family_id, status, interval_seconds, expires_at, created_at)
			VALUES ($1, $1, $1, 'q97-app', $1, 'r', 'f', 'pending', 5, NOW(), NOW())`, id)
		p.exec(`INSERT INTO mcp_oauth_tokens (project_id, server_name, resource, client_id, access_token, owner_user_id) VALUES ('q97', 's', 'r', 'c', 't', $1)`, id)
		p.exec(`INSERT INTO agent_integration_approvals (namespace, project_id, integration, kind, url, approved_by_device, approved_at, owner_user_id)
			VALUES ('n', 'q97', 'i', 'mcp', 'u', 'd', NOW(), $1)`, id)
	}
	p.exec(`INSERT INTO mcp_oauth_tokens (project_id, server_name, resource, client_id, access_token) VALUES ('q97', 's', 'r', 'c', 't')`)
	// Opened in the browser: one name for all users, so the text decides.
	p.exec(`INSERT INTO project_wizard_sessions (id, operator_id, transcript, current_proposal) VALUES ('q97-shared', 'q97-everybody', $1::jsonb, $1::jsonb)`, says)
	p.exec(`INSERT INTO fixit_sessions (id, operator_id, failure_kind, failure_ref_id, transcript) VALUES ('q97-shared', 'q97-everybody', 'task', 'x', $1::jsonb)`, says)
	p.exec(`INSERT INTO installation_onboarding_sessions (id, operator_id, current_step, selected_use_case, transcript)
		VALUES ('q97-shared', 'q97-everybody', 'welcome', '', $1::jsonb)`, says)
	p.exec(`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate) VALUES ('q97-held', 'q97', 'Jane Doe asks', 'h', 'g')`)
	p.exec(`INSERT INTO approver_devices (id, label, token_hash, paired_at, paired_by, last_used_at) VALUES ('q97-phone', 'Jane Doe asks', 'q97-h', NOW(), 'x', NOW())`)
	p.exec(`INSERT INTO approver_pairings (code_hash, label, created_at, expires_at) VALUES ('q97-pair', 'Jane Doe asks', NOW(), NOW())`)
	p.exec(`INSERT INTO project_skills (id, project_id, name, description, body, body_sha256, author, proposed_at) VALUES ('q97-skill', 'q97', 'n', 'd', 'b', 'x', 'Jane Doe asks', NOW())`)
	for owner, who := range map[string]string{"q97-t-hers": "user:q97-jane", "q97-t-his": "user:q97-bob"} {
		p.task(owner, "COMPLETED", who, nil)
		p.exec(`UPDATE executions SET forked_prompt_override = 'Jane Doe asks' WHERE task_id = $1`, owner)
		p.exec(`INSERT INTO cross_project_calls (id, caller_task_id, caller_step_id, caller_project, callee_project, callee_workflow, payload, expected_schema, status, error_message)
			VALUES ($1, $1, 's', 'q97', 'q98', 'w', $2::jsonb, 'x', 'completed', 'Jane Doe asks')`, owner, says)
		p.exec(`INSERT INTO project_spawns (id, parent_task_id, parent_project, parent_step_id, spawned_project, template_slug, params)
			VALUES ($1, $1, 'q97', 's', $1, 't', $2::jsonb)`, owner, says)
	}
	// Another person's task asked, and hers answered: the answer is her work.
	p.exec(`INSERT INTO cross_project_calls (id, caller_task_id, caller_step_id, caller_project, callee_project, callee_workflow, callee_task_id, payload, expected_schema, status)
		VALUES ('q97-answered', 'q97-t-his', 's2', 'q98', 'q97', 'w', 'q97-t-hers', $1::jsonb, 'x', 'completed')`, says)

	res := p.erase()
	if !res.Complete() {
		t.Fatalf("deferred %+v, failed %+v", res.Deferred, res.Failed)
	}
	// Deleted: hers only.
	for _, table := range []string{"project_wizard_sessions", "fixit_sessions", "installation_onboarding_sessions",
		"companion_oauth_tokens", "companion_oauth_codes", "companion_oauth_device_codes"} {
		if got := p.text(`SELECT string_agg(id, ',') FROM ` + table + ` WHERE id IN ('q97-jane', 'q97-bob')`); got != "q97-bob" {
			t.Errorf("%s keeps %q, want only the other person's row", table, got)
		}
	}
	if got := p.text(`SELECT string_agg(session_id, ',' ORDER BY session_id) FROM chat_memory_write_confirmations WHERE session_id LIKE 'q97-%'`); got != "q97-bob0,q97-bob1" {
		t.Errorf("open questions of %q are left", got)
	}
	if got := p.text(`SELECT COUNT(*) FROM chat_memory_write_audit WHERE session_id LIKE 'q97-%'`); got != "4" {
		t.Errorf("%s of 4 records of who allowed a shared memory are left; they are kept", got)
	}
	if got := p.text(`SELECT string_agg(COALESCE(owner_user_id, 'shared'), ',' ORDER BY owner_user_id) FROM mcp_oauth_tokens WHERE project_id = 'q97'`); got != "q97-bob,shared" {
		t.Errorf("stored sign-ins left: %q", got)
	}
	if got := p.text(`SELECT string_agg(owner_user_id, ',') FROM agent_integration_approvals WHERE project_id = 'q97'`); got != "q97-bob" {
		t.Errorf("approved connections left: %q", got)
	}
	// Masked.
	for name, q := range map[string]string{
		"wizard":      `SELECT transcript::text || current_proposal::text FROM project_wizard_sessions WHERE id = 'q97-shared'`,
		"repair":      `SELECT transcript::text FROM fixit_sessions WHERE id = 'q97-shared'`,
		"setup":       `SELECT transcript::text FROM installation_onboarding_sessions WHERE id = 'q97-shared'`,
		"held back":   `SELECT content FROM project_memory_quarantine WHERE id = 'q97-held'`,
		"device":      `SELECT label FROM approver_devices WHERE id = 'q97-phone'`,
		"pairing":     `SELECT label FROM approver_pairings WHERE code_hash = 'q97-pair'`,
		"skill":       `SELECT author FROM project_skills WHERE id = 'q97-skill'`,
		"fork":        `SELECT forked_prompt_override FROM executions WHERE task_id = 'q97-t-hers'`,
		"call":        `SELECT payload::text || error_message FROM cross_project_calls WHERE id = 'q97-t-hers'`,
		"answered":    `SELECT payload::text FROM cross_project_calls WHERE id = 'q97-answered'`,
		"new project": `SELECT params::text FROM project_spawns WHERE id = 'q97-t-hers'`,
	} {
		if got := p.text(q); strings.Contains(got, "Jane") || !strings.Contains(got, "[person removed] asks") {
			t.Errorf("%s reads %q", name, got)
		}
	}
	if got := p.text(`SELECT payload::text FROM cross_project_calls WHERE id = 'q97-t-his'`); !strings.Contains(got, "Jane Doe asks") {
		t.Errorf("the request of another person's task was changed: %q", got)
	}
	// The report names what was done, in the right words.
	told := map[string]string{}
	for _, e := range res.Narrative(nil).Entries {
		told[string(e.Table)] = e.Outcome
	}
	for table, want := range map[string]string{"approver_devices": "that named you", "mcp_oauth_tokens": "only yours were deleted",
		"cross_project_calls": "work you started", "chat_memory_write_confirmations": "2 record(s) that were only yours"} {
		if !strings.Contains(told[table], want) {
			t.Errorf("the report says %q of %s, want %q", told[table], table, want)
		}
	}
}
