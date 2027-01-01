//go:build e2e_journeys

package journeys

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// The other half of the erasure journey (GitHub #1521): everything that is not
// the person's stays exactly as it was, in each row of each table.

// eraseRowSet counts each whole row of each table, written as text.
type eraseRowSet map[string]map[string]int

func eraseAllRows(t *testing.T, db *sql.DB) eraseRowSet {
	t.Helper()
	set := eraseRowSet{}
	for _, table := range eraseRows(t, db, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind = 'r' AND n.nspname = 'public'`) {
		set[table] = map[string]int{}
		for _, row := range eraseRows(t, db, fmt.Sprintf(`SELECT t::text FROM %q t`, table)) {
			set[table][row]++
		}
	}
	return set
}

// eraseMoving are the tables the running daemon and the request itself write;
// each says why. Everything else must hold still.
var eraseMoving = map[string]string{
	"data_subjects":         "the request's own records",
	"data_subject_requests": "the request's own records",
	"daemon_leader_locks":   "the daemon renews its locks every few seconds",
	"embedding_cache":       "keyed by a fingerprint of the text, rebuilt when needed",

	"blackbox_trace_cache_generation": "a counter: the trace cache starts anew",
}

// gone is each row of before that after does not hold as it was.
func (before eraseRowSet) gone(after eraseRowSet) (out []string) {
	for table, rows := range before {
		if eraseMoving[table] != "" {
			continue
		}
		for row, n := range rows {
			if after[table][row] < n {
				out = append(out, table+": "+row)
			}
		}
	}
	sort.Strings(out)
	return out
}

// eraseOnlyHers fails for each row that changed or went and held nothing of the
// person.
func eraseOnlyHers(t *testing.T, before, after eraseRowSet, hers []string) {
	t.Helper()
	rows, gone, named := 0, before.gone(after), len(hers)
	for _, r := range before {
		rows += len(r)
	}
	// What belongs to one of her records without naming her: a row of the queue
	// of her file.
	for _, row := range gone {
		table, rest, _ := strings.Cut(row, ": (")
		id, _, _ := strings.Cut(rest, ",")
		for _, h := range hers[:named] {
			if table == "artifacts" && h != "" && strings.Contains(strings.ToLower(row), strings.ToLower(h)) {
				hers = append(hers, id)
				break
			}
		}
	}
	for _, row := range gone {
		if strings.HasPrefix(row, "chat_system_prompts: (") { // it goes with the last turn that used it: checked below
			continue
		}
		low, found := strings.ToLower(row), false
		for _, h := range hers {
			found = found || h != "" && strings.Contains(low, strings.ToLower(h))
		}
		if !found {
			t.Errorf("the erasure changed a row that holds nothing of hers: %.300s", row)
		}
	}
	t.Logf("compared %d rows of %d tables: %d changed or went", rows, len(before), len(gone))
	if rows < 200 || len(gone) == 0 {
		t.Errorf("compared %d rows, %d changed: this comparison looked at nothing", rows, len(gone))
	}
}

// plantBystander stores another project's texts where an erasure looks without
// a link, in words that hold short names: planning, workshop, will.
func plantBystander(t *testing.T, db *sql.DB) {
	t.Helper()
	const says = "I will plan the annual workshop with Joanna Quill, port 42, step 1. Jana Nováková pays."
	json := `{"text": "` + says + `", "port": 42}`
	for _, q := range []string{
		`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate) VALUES (md5('by'), 'otherco', '` + says + `', 'h', 'min_content')`,
		`INSERT INTO project_wizard_sessions (id, operator_id, transcript) VALUES ('pw-by', 'local:other', '` + json + `')`,
		`INSERT INTO fixit_sessions (id, operator_id, failure_kind, failure_ref_id, transcript) VALUES (md5('by'), 'local:other', 'task', 'x', '` + json + `')`,
		`INSERT INTO approver_devices (id, label, token_hash, paired_at, paired_by, last_used_at) VALUES (md5('by'), 'Joanna''s annual phone', md5('by'), NOW(), 'first-device', NOW())`,
		`INSERT INTO project_skills (id, project_id, name, description, body, body_sha256, author, proposed_at) VALUES (md5('by'), 'otherco', 'by', 'd', 'b', 'x', 'Joanna Willis', NOW())`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// eraseShortNames erases people whose names are in everybody's words. Each has a
// reminder, so the erasure runs to its end, and is named once in another
// project's text: that one sentence loses the name and nothing else changes.
func eraseShortNames(t *testing.T, w *testbed.World, db *sql.DB) {
	t.Helper()
	for i, name := range []string{"Ann", "Jo", "Will", "Jan Novák"} {
		speaker, named := fmt.Sprintf("telegram:88800%d", i), fmt.Sprintf("named%d", i)
		if _, err := db.Exec(`INSERT INTO dispatcher_reminders (id, operator_id, channel, channel_ref, fire_at, content)
			VALUES ('rem-' || $1, $2, 'telegram', '1', NOW() + INTERVAL '9 days', 'water the plants')`, named, speaker); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate)
			VALUES (md5($1), 'otherco', $2, 'h', 'min_content')`, named, "Ask "+name+" about the planning, joining us, willingly."); err != nil {
			t.Fatal(err)
		}
		sub := eraseID(t, eraseCtl(t, w, "subject", "create", "--name", name), "ds_")
		eraseCtl(t, w, "subject", "identify", sub, "--kind", "operator_id", "--value", speaker)
		req := eraseRequest(t, w, sub, "--kind", "erasure", "--ground", "art17_1_b_consent_withdrawn")
		before := eraseAllRows(t, db)
		out := eraseCtl(t, w, eraseCommand(req)...)
		for _, row := range before.gone(eraseAllRows(t, db)) {
			if !strings.Contains(row, speaker) && !strings.Contains(row, "Ask "+name+" about") {
				t.Errorf("erasing %s changed somebody else's row: %.300s", name, row)
			}
		}
		const want = "Ask [person removed] about the planning, joining us, willingly."
		if got := eraseRows(t, db, "SELECT content FROM project_memory_quarantine WHERE id = md5('"+named+"')"); len(got) != 1 || got[0] != want {
			t.Errorf("the text that names %s reads %q", name, got)
		}
		if n := eraseRows(t, db, "SELECT id FROM dispatcher_reminders WHERE operator_id = '"+speaker+"'"); len(n) != 0 {
			t.Errorf("%s's reminder is still there", name)
		}
		if !strings.Contains(out, "request "+req+" actioned") {
			t.Errorf("the erasure of %s is not complete:\n%s", name, out)
		}
	}
}

// eraseWipe deletes the whole memory of one project, then of the other: only
// rows of that project in the tables of its memory may go (GitHub #1515, #1521).
func eraseWipe(t *testing.T, w *testbed.World, db *sql.DB) {
	t.Helper()
	memory := map[string]bool{"project_memory_chunks": true, "project_memory_quarantine": true, "project_ingest_queue": true,
		"knowledge_entities": true, "knowledge_edges": true, "corpus_epochs": true, "corpus_epochs_active": true, "memory_retrieval_audit": true,
		// They go with a chunk or an entity and name no project.
		"entity_mentions": true, "memory_embed_queue": true, "memory_embed_dlq": true}
	for _, project := range []string{"otherco", testbed.Shop} {
		before := eraseAllRows(t, db)
		if out, err := w.Ctl("memory", "wipe", "--project", project, "--dry-run"); err != nil {
			t.Fatalf("dry run: %v %s", err, out)
		}
		if gone := before.gone(eraseAllRows(t, db)); len(gone) != 0 {
			t.Errorf("the dry run of a wipe changed %.500q", gone)
		}
		if out, err := w.Ctl("memory", "wipe", "--project", project, "--yes"); err != nil {
			t.Fatalf("wipe %s: %v %s", project, err, out)
		}
		gone := before.gone(eraseAllRows(t, db))
		for _, row := range gone {
			table, _, _ := strings.Cut(row, ": (")
			child := table == "entity_mentions" || strings.HasPrefix(table, "memory_embed_")
			if !memory[table] || !child && !strings.Contains(row, project) {
				t.Errorf("the wipe of %s changed %.300s", project, row)
			}
		}
		if len(gone) == 0 {
			t.Errorf("the wipe of %s removed nothing", project)
		}
		if n := eraseRows(t, db, "SELECT principal FROM admin_audit WHERE action = 'memory.wipe' AND target = 'project:"+project+"'"); len(n) != 1 {
			t.Errorf("the wipe of %s left %d audit rows, want 1", project, len(n))
		}
		t.Logf("the wipe of %s removed %d rows", project, len(gone))
	}
}
