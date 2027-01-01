package subjectstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// What a person's accounts, keys and chat identities own or started (GitHub
// #1397): the scope, the rows an erasure deletes, and the masking of the
// records of work. The scope is read on both drivers (the access report uses
// it); the writes are Postgres only, as the erasure is.
//
// see LLD § https://docs.vornik.io §15.22

var _ datasubject.PersonRecords = (*Repository)(nil)

// in adds the values and returns their placeholders for an IN list; an empty
// list matches nothing.
func in(a *args, vals []string) string {
	if len(vals) == 0 {
		return "NULL"
	}
	ph := make([]string, len(vals))
	for i, v := range vals {
		ph[i] = "$" + strconv.Itoa(a.add(v))
	}
	return strings.Join(ph, ", ")
}

func withPrefix(prefix string, vals []string) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = prefix + v
	}
	return out
}

func addNew(list []string, vals ...string) []string {
	for _, v := range vals {
		if v != "" && !slices.Contains(list, v) {
			list = append(list, v)
		}
	}
	return list
}

// inBatches runs a query with one IN list over any number of values.
func (r *Repository) inBatches(ctx context.Context, q string, vals []string) ([]string, error) {
	var out []string
	for b := range slices.Chunk(vals, reachBatch) {
		a := &args{}
		got, err := r.strings(ctx, fmt.Sprintf(q, in(a, b)), a.v)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// PersonScope reads what belongs to the subject. Each query filters by an
// account, key, chat identity, turn or task id through an index, except the
// one on missions, a table with one row for each mission ever started.
func (r *Repository) PersonScope(ctx context.Context, subjectID string) (datasubject.PersonScope, error) {
	var s datasubject.PersonScope
	links, err := r.ListLinks(ctx, subjectID)
	if err == nil {
		err = r.scopeIdentities(ctx, subjectID, links, &s)
	}
	if err == nil {
		err = r.scopeWork(ctx, subjectID, &s)
	}
	if err != nil {
		return datasubject.PersonScope{}, fmt.Errorf("subjectstore: what belongs to the person: %w", err)
	}
	return s, nil
}

// scopeIdentities reads the accounts, keys, chat identities and own turns.
func (r *Repository) scopeIdentities(ctx context.Context, subjectID string, links []datasubject.Link, s *datasubject.PersonScope) error {
	links, err := r.withAccounts(ctx, subjectID, links)
	if err != nil {
		return err
	}
	var signIns []string
	for _, l := range links {
		switch l.Table {
		case datasubject.TableUsers:
			s.Accounts = addNew(s.Accounts, l.RowID)
		case datasubject.TableUserIdentities:
			signIns = append(signIns, l.RowID)
		case datasubject.TableChatAuditLog:
			if !l.Exclusivity.TreatAsShared() {
				s.Turns = append(s.Turns, l.RowID)
			}
		}
	}
	identities, err := r.inBatches(ctx, `SELECT channel || ':' || external_id FROM user_identities WHERE id IN (%s)`, signIns)
	if err != nil {
		return err
	}
	for _, id := range identities {
		if key, ok := strings.CutPrefix(id, "api_key:"); ok {
			s.Keys = addNew(s.Keys, key)
		} else {
			s.Speakers = addNew(s.Speakers, id)
		}
	}
	// The other keys of their accounts, unless linked to somebody else.
	a := &args{}
	accounts, subject := in(a, s.Accounts), a.add(subjectID)
	keys, err := r.strings(ctx, fmt.Sprintf(`SELECT external_id FROM user_identities i WHERE channel = 'api_key' AND user_id IN (%s)
		AND NOT EXISTS (SELECT 1 FROM data_subject_links l WHERE l.table_name = 'user_identities' AND l.row_id = i.id AND l.subject_id <> $%d)`,
		accounts, subject), a.v)
	if err != nil {
		return err
	}
	s.Keys = addNew(s.Keys, keys...)
	linked, err := r.inBatches(ctx, `SELECT channel_speaker_id FROM operator_identity_link WHERE operator_id IN (%s)`,
		withPrefix("account:", s.Accounts))
	if err != nil {
		return err
	}
	s.Speakers = addNew(s.Speakers, linked...)
	return r.scopeRecorded(ctx, subjectID, s)
}

// scopeRecorded adds what an administrator or an earlier run recorded, and the
// names that the keys write under.
func (r *Repository) scopeRecorded(ctx context.Context, subjectID string, s *datasubject.PersonScope) error {
	ids, err := r.ListIdentifiers(ctx, subjectID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		switch id.Kind {
		case datasubject.KindAPIKey:
			s.Keys = addNew(s.Keys, id.Value)
		case datasubject.KindWebChat:
			s.WebChats = addNew(s.WebChats, id.Value)
		case datasubject.KindEmail: // the From address is who speaks on that channel
			s.Speakers = addNew(s.Speakers, "email:"+id.Value)
		case datasubject.KindOperatorID, datasubject.KindChannel:
			if strings.Contains(id.Value, ":") && !strings.HasPrefix(id.Value, "account:") {
				s.Speakers = addNew(s.Speakers, id.Value)
			}
		}
		if id.Kind != datasubject.KindName {
			handle := strings.TrimPrefix(id.Value, "telegram:")
			if handle = strings.TrimPrefix(handle, "@"); !strings.Contains(handle, ":") {
				s.Handles = addNew(s.Handles, handle)
			}
		}
	}
	hashes, err := r.inBatches(ctx, `SELECT key_hash FROM api_keys WHERE id IN (%s)`, s.Keys)
	if err != nil {
		return err
	}
	for _, h := range hashes {
		if len(h) >= 16 {
			s.KeyHashes = addNew(s.KeyHashes, h[:16])
		}
	}
	return nil
}

// principals is every form in which a record names the account or key that
// made it.
func principals(s datasubject.PersonScope) []string {
	return slices.Concat(withPrefix("user:", s.Accounts), withPrefix("api_key:", s.Keys),
		withPrefix("console:", s.Accounts), withPrefix("console:", s.Keys))
}

func (r *Repository) scopeWork(ctx context.Context, subjectID string, s *datasubject.PersonScope) error {
	a := &args{}
	var err error
	if s.Missions, err = r.strings(ctx, fmt.Sprintf(`SELECT id FROM missions WHERE created_by IN (%s)
		OR id IN (SELECT mission_id FROM mission_chat_replies WHERE author IN (%s)) ORDER BY id`,
		in(a, principals(*s)), in(a, principals(*s))), a.v); err != nil {
		return err
	}
	if err := r.scopeUnfinished(ctx, subjectID, s); err != nil {
		return err
	}
	turns, err := r.ownTurns(ctx, *s, "")
	if err != nil {
		return err
	}
	for _, t := range turns {
		s.Turns = append(s.Turns, t.id)
	}
	slices.Sort(s.Turns) // a linked turn is there twice
	s.Turns = slices.Compact(s.Turns)
	// The tasks they started, by hand, from a chat or in their missions, and
	// what those started in turn.
	const tree = `WITH RECURSIVE sub(id) AS (SELECT id FROM tasks WHERE %s UNION
		SELECT c.id FROM tasks c JOIN sub ON c.parent_task_id = sub.id) SELECT id FROM sub ORDER BY id`
	for _, by := range []struct {
		where string
		vals  []string
	}{
		{"created_by_actor IN (%s)", principals(*s)},
		{"created_by_api_key_id IN (%s)", s.Keys},
		{"chat_turn_id IN (%s)", s.Turns},
		{"mission_id IN (%s)", s.Missions},
	} {
		got, err := r.inBatches(ctx, fmt.Sprintf(tree, by.where), by.vals)
		if err != nil {
			return err
		}
		s.Tasks = append(s.Tasks, got...)
	}
	slices.Sort(s.Tasks)
	s.Tasks = slices.Compact(s.Tasks)
	for _, q := range []struct {
		sql  string
		vals []string
		to   *[]string
	}{
		{`SELECT DISTINCT project_id FROM chat_audit_log WHERE id IN (%s)`, s.Turns, &s.Projects},
		{`SELECT DISTINCT project_id FROM tasks WHERE id IN (%s)`, s.Tasks, &s.Projects},
		{`SELECT DISTINCT system_prompt_hash FROM chat_audit_log WHERE id IN (%s)`, s.Turns, &s.Prompts},
	} {
		got, err := r.inBatches(ctx, q.sql, q.vals)
		if err != nil {
			return err
		}
		*q.to = addNew(*q.to, got...)
	}
	if r.d.Reminders {
		reminders, err := r.inBatches(ctx, `SELECT id FROM dispatcher_reminders WHERE operator_id IN (%s)`, reminderOwners(*s, s.Accounts))
		if err != nil {
			return err
		}
		s.Reminders = len(reminders)
	}
	return nil
}

// scopeUnfinished adds the tasks, missions, system prompts and projects an
// earlier erasure deferred or failed on, from the last run's report: each run adds
// those of the one before. What tied them to the person, a chat turn or a sign-in,
// may be gone by now.
func (r *Repository) scopeUnfinished(ctx context.Context, subjectID string, s *datasubject.PersonScope) error {
	reports, err := r.strings(ctx, `SELECT report_json FROM data_subject_requests WHERE subject_id = $1 AND kind = 'erasure'`, []any{subjectID})
	if err != nil {
		return err
	}
	for _, blob := range reports {
		var report struct {
			Result struct {
				Deferred, Failed []struct {
					Table datasubject.LinkableTable `json:"table"`
					RowID string                    `json:"row_id"`
				}
			} `json:"result"`
		}
		if json.Unmarshal([]byte(blob), &report) != nil {
			continue // a report of another form names no deferral
		}
		for _, d := range slices.Concat(report.Result.Deferred, report.Result.Failed) {
			switch {
			case d.RowID == "*":
			case d.Table == datasubject.TableTasks:
				s.Tasks = addNew(s.Tasks, d.RowID)
			case d.Table == datasubject.TableMissions:
				s.Missions = addNew(s.Missions, d.RowID)
			case d.Table == datasubject.TableIntentVerdicts:
				s.Projects = addNew(s.Projects, d.RowID)
			case d.Table == datasubject.TableChatSystemPrompts:
				// The prompt's hash, or the id of a turn that still uses it.
				used, err := r.strings(ctx, `SELECT system_prompt_hash FROM chat_audit_log WHERE id = $1`, []any{d.RowID})
				if err != nil {
					return err
				}
				if len(used) == 0 {
					used = []string{d.RowID}
				}
				s.Prompts = addNew(s.Prompts, used...)
			}
		}
	}
	return r.scopeCutOff(ctx, subjectID, reports, s)
}

// scopeCutOff adds what a run was about to erase that wrote no report, because it
// was killed or lost the database. Each run records that before it deletes anything
// (ErasurePlan.Starts); a report holds the id of its run and of those before it
// (GitHub #1533).
func (r *Repository) scopeCutOff(ctx context.Context, subjectID string, reports []string, s *datasubject.PersonScope) error {
	rows, err := r.db.QueryContext(ctx, `SELECT id, after_state FROM admin_audit WHERE action = $1
		AND target IN (SELECT id FROM data_subject_requests WHERE subject_id = $2 AND kind = 'erasure') ORDER BY ts, id`,
		datasubject.AuditEraseStarted, subjectID)
	if err != nil {
		return fmt.Errorf("read the erasures that were begun: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return err
		}
		if slices.ContainsFunc(reports, func(report string) bool { return strings.Contains(report, id) }) {
			continue
		}
		var begun datasubject.UnlinkedScope
		if err := json.Unmarshal([]byte(state), &begun); err != nil {
			return fmt.Errorf("read what the erasure %s was about to do: %w", id, err)
		}
		s.CutOff = append(s.CutOff, id)
		s.Tasks = addNew(s.Tasks, begun.Tasks...)
		s.Missions = addNew(s.Missions, begun.Missions...)
		s.Prompts = addNew(s.Prompts, begun.Prompts...)
		s.Projects = addNew(s.Projects, begun.Projects...)
	}
	return rows.Err()
}

// reminderOwners is each owner a reminder of the person can have.
func reminderOwners(s datasubject.PersonScope, accounts []string) []string {
	return slices.Concat(s.Speakers, withPrefix("account:", accounts))
}

// telegramChats is the numbers of the person's direct Telegram chats.
func telegramChats(s datasubject.PersonScope) (out []string) {
	for _, sp := range s.Speakers {
		if id, ok := strings.CutPrefix(sp, "telegram:"); ok {
			if _, err := strconv.ParseInt(id, 10, 64); err == nil {
				out = append(out, id)
			}
		}
	}
	return out
}

// personalGroup is the name of the group the users page keeps for one account
// (postgres.backingGroupName).
const personalGroup = "auto-user-"

// personDelete deletes for one person inside one transaction and counts by table.
type personDelete struct {
	r  *Repository
	tx *sql.Tx
	n  map[string]int
}

// run fills one IN list for each %s of q. An empty list matches nothing, so the
// statement is left out.
func (d personDelete) run(ctx context.Context, table, q string, lists ...[]string) error {
	a := &args{}
	ph := make([]any, len(lists))
	for i, l := range lists {
		if len(l) == 0 {
			return nil
		}
		ph[i] = in(a, l)
	}
	return d.exec(ctx, table, fmt.Sprintf(q, ph...), a)
}

func (d personDelete) exec(ctx context.Context, table, q string, a *args) error {
	res, err := d.tx.ExecContext(ctx, q, a.v...)
	if err != nil {
		return fmt.Errorf("%s: %w", table, d.r.d.mapErr(err))
	}
	got, err := res.RowsAffected()
	d.n[table] += int(got)
	return err
}

// chatNotes deletes the notes of what was sent to the person's own chats.
func (d personDelete) chatNotes(ctx context.Context, speakers []string) error {
	for _, sp := range speakers {
		channel, chat, _ := strings.Cut(sp, ":")
		for _, table := range []string{"mission_chat_messages", "task_chat_messages"} {
			if err := d.run(ctx, table, `DELETE FROM `+table+` WHERE channel = %s AND chat = %s`, []string{channel}, []string{chat}); err != nil {
				return err
			}
		}
	}
	return nil
}

// cachedAnswers deletes the cached answers that hold an identifier. A cached
// answer has no owner: the text decides. It reads the whole cache.
func (d personDelete) cachedAnswers(ctx context.Context, ids []string) error {
	a := &args{}
	var like []string
	for _, id := range ids {
		for _, form := range addNew(nil, id, strings.Trim(strconv.QuoteToASCII(id), `"`)) {
			form = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(form))
			like = append(like, fmt.Sprintf(`LOWER(response_content) LIKE $%d`, a.add("%"+form+"%")))
		}
	}
	if len(like) == 0 {
		return nil
	}
	return d.exec(ctx, "llm_response_cache", `DELETE FROM llm_response_cache WHERE `+strings.Join(like, " OR "), a)
}

// DeletePersonRows implements datasubject.PersonRecords, in one transaction.
func (r *Repository) DeletePersonRows(ctx context.Context, s datasubject.PersonScope, closed, ids []string) (map[string]int, error) {
	n := map[string]int{}
	owners := reminderOwners(s, closed)
	// The setup conversations name a key as api_key_id:<id>, older ones as api_key:<id>.
	setup := slices.Concat(withPrefix("api_key_id:", s.Keys), principals(s))
	steps := []struct {
		table, sql string
		lists      [][]string
	}{
		{"ui_sessions", `DELETE FROM ui_sessions WHERE user_id IN (%s)`, [][]string{closed}},
		{"ui_sessions", `DELETE FROM ui_sessions WHERE origin_credential_id IN (%s)`, [][]string{s.Keys}},
		{"link_codes", `DELETE FROM link_codes WHERE user_id IN (%s)`, [][]string{closed}},
		{"key_claim_attempts", `DELETE FROM key_claim_attempts WHERE key_id IN (%s)`, [][]string{s.Keys}},
		{"operator_identity_link", `DELETE FROM operator_identity_link WHERE channel_speaker_id IN (%s)`, [][]string{s.Speakers}},
		{"operator_identity_link", `DELETE FROM operator_identity_link WHERE operator_id IN (%s)`, [][]string{withPrefix("account:", closed)}},
		{"dispatcher_reminders", `DELETE FROM dispatcher_reminders WHERE operator_id IN (%s)`, [][]string{owners}},
		{"mission_chats", `DELETE FROM mission_chats WHERE bound_by IN (%s)`, [][]string{s.Accounts}},
		{"mission_chat_replies", `DELETE FROM mission_chat_replies WHERE author IN (%s)`, [][]string{principals(s)}},
		{"profile_use_audit", `DELETE FROM profile_use_audit WHERE operator_id IN (%s)`, [][]string{owners}},
		{"task_watchers", `DELETE FROM task_watchers WHERE chat_id IN (%s)`, [][]string{telegramChats(s)}},
		{"groups", `DELETE FROM groups g WHERE g.name IN (%s) AND NOT EXISTS
				(SELECT 1 FROM group_members m WHERE m.group_id = g.id AND m.user_id NOT IN (%s))`,
			[][]string{withPrefix(personalGroup, closed), closed}},
		{"group_members", `DELETE FROM group_members WHERE user_id IN (%s)`, [][]string{closed}},
		{"chat_memory_write_confirmations", `DELETE FROM chat_memory_write_confirmations WHERE operator_id IN (%s)`, [][]string{reminderOwners(s, s.Accounts)}},
		{"project_wizard_sessions", `DELETE FROM project_wizard_sessions WHERE operator_id IN (%s)`, [][]string{setup}},
		{"fixit_sessions", `DELETE FROM fixit_sessions WHERE operator_id IN (%s)`, [][]string{setup}},
		{"installation_onboarding_sessions", `DELETE FROM installation_onboarding_sessions WHERE operator_id IN (%s)`, [][]string{setup}},
		{"companion_oauth_codes", `DELETE FROM companion_oauth_codes WHERE user_id IN (%s)`, [][]string{closed}},
		{"companion_oauth_device_codes", `DELETE FROM companion_oauth_device_codes WHERE user_id IN (%s)`, [][]string{closed}},
		{"companion_oauth_tokens", `DELETE FROM companion_oauth_tokens WHERE user_id IN (%s)`, [][]string{closed}},
		{"mcp_oauth_tokens", `DELETE FROM mcp_oauth_tokens WHERE owner_user_id IN (%s)`, [][]string{closed}},
		{"agent_integration_approvals", `DELETE FROM agent_integration_approvals WHERE owner_user_id IN (%s)`, [][]string{closed}},
		{"api_keys", `UPDATE api_keys SET name = '` + datasubject.ErasedKeyName + `' WHERE id IN (%s) AND name <> '` + datasubject.ErasedKeyName + `'`,
			[][]string{s.Keys}},
	}
	err := r.personTx(ctx, func(tx *sql.Tx) error {
		d := personDelete{r: r, tx: tx, n: n}
		for _, step := range steps {
			if err := d.run(ctx, step.table, step.sql, step.lists...); err != nil {
				return err
			}
		}
		if err := d.chatNotes(ctx, s.Speakers); err != nil {
			return err
		}
		return d.cachedAnswers(ctx, ids)
	})
	if err != nil {
		return nil, fmt.Errorf("subjectstore: delete the person's own rows: %w", err)
	}
	return n, nil
}

// RunRowsLeft implements datasubject.PersonRecords.
func (r *Repository) RunRowsLeft(ctx context.Context) (map[string]int, error) {
	where := map[string]string{"execution_step_outcomes": persistence.StepOutcomeWordsLeft()}
	for _, t := range persistence.RunTablesFor(true) {
		if t.Text {
			where[t.Name] = t.OwnerGone()
		}
	}
	left := map[string]int{}
	for table, w := range where {
		var n int
		if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+w).Scan(&n); err != nil {
			return nil, fmt.Errorf("subjectstore: count the rows of deleted runs in %s: %w", table, err)
		}
		left[table] = n
	}
	return left, nil
}

func (r *Repository) personTx(ctx context.Context, f func(tx *sql.Tx) error) error {
	if !r.d.RowLocks {
		return errors.New("an erasure needs PostgreSQL")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	return r.flushed(ctx, tx.Commit())
}

// textTable is a table whose rows belong to one task or mission, with the
// columns that hold text a person or a model wrote. A row is found by owner and
// changed by key, its whole primary key: a part of it named two ratings of one
// person, and one's reason was written over the other's (GitHub #1475).
// TestIntegrationMaskKeysArePrimaryKeys_1475 compares each key with the schema.
type textTable struct {
	table, key, owner string
	cols              []transcriptCol
}

func text(names ...string) (out []transcriptCol) {
	for _, n := range names {
		out = append(out, transcriptCol{name: n})
	}
	return out
}

func jsonb(names ...string) (out []transcriptCol) {
	for _, n := range names {
		out = append(out, transcriptCol{name: n, json: true})
	}
	return out
}

const (
	byTask      = "task_id = $1"
	byExecution = "execution_id IN (SELECT id FROM executions WHERE task_id = $1)"
	byMission   = "mission_id = $1"
)

// taskTexts is every table with the words of a task. TestIntegrationWorkTables
// fails on a new table of tasks that is neither here nor in workTablesLeft.
var taskTexts = []textTable{
	{"tasks", "id", "id = $1", append(jsonb("payload", "result_envelope"), text("last_error")...)},
	{"executions", "id", byTask, append(jsonb("result", "state_snapshot"), text("error_message", "forked_prompt_override")...)},
	{"execution_live_events", "id", byExecution, jsonb("payload")},
	{"execution_step_outcomes", "id", byExecution, append(jsonb("hallucination_signals"), text("error_detail")...)},
	{"execution_hints", "id", byExecution, text("content")},
	{"execution_hints", "id", byTask, text("content")},
	{"execution_narration", "id", byTask, append(jsonb("metadata"), text("text")...)},
	{"execution_ratings", "execution_id, rater_id", byExecution, text("reason")},
	{"execution_quality_scores", "execution_id", byExecution, append(jsonb("case_evidence"), text("diagnostic")...)},
	{"llm_exchanges", "id", byExecution, text("request_json", "response_json")},
	{"task_judge_verdicts", "id", byTask, append(jsonb("signals"), text("summary")...)},
	{"task_post_mortems", "task_id", byTask, text("summary")},
	{"task_scratchpad", "task_id", byTask, append(jsonb("facts", "open_questions", "phase_history"), text("summary")...)},
	{"task_outside_texts", "task_id, text_hash", byTask, text("body")},
	{"telegram_task_threads", "id", byTask, text("topic_name")},
	{"cross_project_calls", "id", "(caller_task_id = $1 OR callee_task_id = $1)", append(jsonb("payload", "result_envelope"), text("error_message")...)},
	{"project_spawns", "id", "parent_task_id = $1", jsonb("params")},
}

// namedTexts are the texts of rows that say nothing about whose they are (GitHub
// #1430): a text held back from memory, a setup conversation opened in the
// browser under the name all browser users share, a label somebody typed.
var namedTexts = []textTable{
	{"project_memory_quarantine", "id", "TRUE", text("content", "failure_detail")},
	{"project_wizard_sessions", "id", "TRUE", append(jsonb("transcript", "current_proposal", "composition", "bundle"), text("bundle_commit_error")...)},
	{"fixit_sessions", "id", "TRUE", jsonb("transcript", "last_envelope", "applied_actions")},
	{"installation_onboarding_sessions", "id", "TRUE", jsonb("transcript", "proposed_config", "proposed_project", "validation_results")},
	{"approver_devices", "id", "TRUE", text("label")},
	{"approver_pairings", "code_hash", "TRUE", text("label")},
	{"project_skills", "id", "TRUE", text("author")},
}

// MaskNamed implements datasubject.PersonRecords, one transaction for each table.
func (r *Repository) MaskNamed(ctx context.Context, mask datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	out := datasubject.MaskedRecord{Rows: map[string]int{}}
	for _, t := range namedTexts {
		if err := r.personTx(ctx, func(tx *sql.Tx) error { return r.maskTexts(ctx, tx, t, nil, mask, &out) }); err != nil {
			return out, fmt.Errorf("subjectstore: mask the person where a text names them: %w", err)
		}
	}
	return out, nil
}

var missionTexts = []textTable{
	{"missions", "id", "id = $1", text("charter", "summary", "notice")},
	{"mission_messages", "mission_id, seq", byMission, text("content", "tool_calls")},
	{"mission_events", "id", byMission, text("body")},
	{"mission_reports", "id", byMission, text("body")},
	{"mission_chat_messages", "channel, chat, message_id", byMission, text("question")},
	{"mission_sources", "id", byMission, jsonb("sources")},
}

// maskTexts masks the columns of one table's rows for one owner. The rows are
// locked first, so nothing written meanwhile is lost.
func (r *Repository) maskTexts(ctx context.Context, tx *sql.Tx, t textTable, owner []any, mask datasubject.MaskFunc, out *datasubject.MaskedRecord) error {
	cols := make([]string, len(t.cols))
	for i, c := range t.cols {
		cols[i] = r.d.colText(c)
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT %s, %s FROM %s WHERE %s FOR UPDATE`,
		t.key, strings.Join(cols, ", "), t.table, t.owner), owner...)
	if err != nil {
		return fmt.Errorf("%s: %w", t.table, err)
	}
	keys := strings.Split(t.key, ", ")
	type change struct {
		key  []string
		set  []string
		args *args
	}
	var changes []change
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		key := make([]string, len(keys))
		vals := make([]sql.NullString, len(cols))
		var dst []any
		for i := range key {
			dst = append(dst, &key[i])
		}
		for i := range vals {
			dst = append(dst, &vals[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return fmt.Errorf("%s: %w", t.table, err)
		}
		c := change{key: key, args: &args{v: slices.Clone(owner)}}
		for i, v := range vals {
			if !v.Valid {
				continue
			}
			m, ok := mask(v.String, t.cols[i].json)
			if !ok {
				out.Kept = addNew(out.Kept, t.table)
			} else if m != v.String {
				c.set = append(c.set, t.cols[i].name+" = "+r.d.colParam(t.cols[i], c.args.add(m)))
			}
		}
		if len(c.set) > 0 {
			changes = append(changes, c)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", t.table, err)
	}
	_ = rows.Close()
	for _, c := range changes {
		where := t.owner
		for i, k := range keys {
			where += fmt.Sprintf(" AND %s = $%d", k, c.args.add(c.key[i]))
		}
		res, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE %s`, t.table, strings.Join(c.set, ", "), where), c.args.v...)
		if err != nil {
			return fmt.Errorf("%s: %w", t.table, err)
		}
		// The rows are locked, so any other number means the key is not unique.
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("%s: masking one record changed %d (%v); nothing was changed", t.table, n, err)
		}
	}
	if out.Rows == nil {
		out.Rows = map[string]int{}
	}
	out.Rows[t.table] += len(changes)
	return nil
}

// MaskTask masks one ended task and its runs, in one transaction that holds the
// task's row, so the task cannot start again meanwhile.
func (r *Repository) MaskTask(ctx context.Context, taskID string, mask datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	var out datasubject.MaskedRecord
	err := r.personTx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = $1 FOR UPDATE`, taskID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if slices.Contains(datasubject.TranscriptLiveStatuses(), status) {
			out.Busy = true
			return nil
		}
		for _, t := range taskTexts {
			if err := r.maskTexts(ctx, tx, t, []any{taskID}, mask, &out); err != nil {
				return err
			}
		}
		return r.maskStepPrompts(ctx, tx, taskID, mask, &out)
	})
	if err != nil {
		return datasubject.MaskedRecord{}, fmt.Errorf("subjectstore: mask the person in task %s: %w", taskID, err)
	}
	return out, nil
}

// stepHashes are the columns of execution_step_outcomes that name a
// step_prompts row.
var stepHashes = persistence.StepPromptHashColumns

// maskStepPrompts masks the prompts of the task's steps. A prompt is stored
// under the hash of its text, so the masked text is a new row, the task's steps
// point at it, and the old row goes once no other step uses it.
func (r *Repository) maskStepPrompts(ctx context.Context, tx *sql.Tx, taskID string, mask datasubject.MaskFunc, out *datasubject.MaskedRecord) error {
	var used []string
	for _, c := range stepHashes {
		used = append(used, fmt.Sprintf(`SELECT %s FROM execution_step_outcomes WHERE %s`, c, byExecution))
	}
	rows, err := tx.QueryContext(ctx, `SELECT hash, body FROM step_prompts WHERE hash IN (`+strings.Join(used, " UNION ")+`)`, taskID)
	if err != nil {
		return fmt.Errorf("step_prompts: %w", err)
	}
	bodies, err := maskBodies(rows, mask)
	if err != nil {
		return fmt.Errorf("step_prompts: %w", err)
	}
	for old, body := range bodies {
		hash := persistence.HashStepPrompt(body)
		if _, err := tx.ExecContext(ctx, `INSERT INTO step_prompts (hash, part, body, bytes, created_at)
			SELECT $1, part, $2, $3, created_at FROM step_prompts WHERE hash = $4 ON CONFLICT (hash) DO NOTHING`,
			hash, body, len(body), old); err != nil {
			return fmt.Errorf("step_prompts: %w", err)
		}
		var gone []string
		for _, c := range stepHashes {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE execution_step_outcomes SET %s = $2 WHERE %s AND %s = $3`,
				c, byExecution, c), taskID, hash, old); err != nil {
				return fmt.Errorf("step_prompts: %w", err)
			}
			gone = append(gone, fmt.Sprintf(`NOT EXISTS (SELECT 1 FROM execution_step_outcomes WHERE %s = $1)`, c))
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM step_prompts WHERE hash = $1 AND `+strings.Join(gone, " AND "), old); err != nil {
			return fmt.Errorf("step_prompts: %w", err)
		}
	}
	out.Rows["step_prompts"] += len(bodies)
	return nil
}

// maskBodies reads (hash, body) rows and returns the masked text of each body
// that names the person, by its old hash.
func maskBodies(rows *sql.Rows, mask datasubject.MaskFunc) (map[string]string, error) {
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var hash, body string
		if err := rows.Scan(&hash, &body); err != nil {
			return nil, err
		}
		if m, _ := mask(body, false); m != body {
			out[hash] = m
		}
	}
	return out, rows.Err()
}

// MaskMission masks one mission that is not active, with its model calls.
func (r *Repository) MaskMission(ctx context.Context, missionID string, mask datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	var out datasubject.MaskedRecord
	err := r.personTx(ctx, func(tx *sql.Tx) error {
		var project, status string
		var since time.Time
		err := tx.QueryRowContext(ctx, `SELECT project_id, status, created_at FROM missions WHERE id = $1 FOR UPDATE`, missionID).
			Scan(&project, &status, &since)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if status == string(persistence.MissionActive) {
			out.Busy = true
			return nil
		}
		for _, t := range missionTexts {
			if err := r.maskTexts(ctx, tx, t, []any{missionID}, mask, &out); err != nil {
				return err
			}
		}
		return r.maskMissionCalls(ctx, tx, project, since, mask, &out)
	})
	if err != nil {
		return datasubject.MaskedRecord{}, fmt.Errorf("subjectstore: mask the person in mission %s: %w", missionID, err)
	}
	return out, nil
}

// ownModelCalls selects the calls to the daemon's own model endpoint and the
// turns without a chat in one project since a time, through the index on
// (project_id, ts). A mission's calls and turns are among them and carry no
// mission id, so the text decides.
const ownModelCalls = `project_id = $1 AND ts >= $2 AND (role_used = 'external_api' OR chat_id = '')`

var (
	ownCallTexts = textTable{"chat_audit_log", "id", ownModelCalls, text("user_message", "response", "tool_calls_json")}
	verdictTexts = textTable{"intent_verdicts", "id", "project_id = $1", text("tool_args", "heuristic_reason", "llm_reason")}
)

func (r *Repository) maskMissionCalls(ctx context.Context, tx *sql.Tx, project string, since time.Time, mask datasubject.MaskFunc, out *datasubject.MaskedRecord) error {
	rows, err := tx.QueryContext(ctx, `SELECT hash, body FROM chat_system_prompts WHERE hash IN
		(SELECT system_prompt_hash FROM chat_audit_log WHERE `+ownModelCalls+`)`, project, since)
	if err != nil {
		return fmt.Errorf("chat_system_prompts: %w", err)
	}
	bodies, err := maskBodies(rows, mask)
	if err != nil {
		return fmt.Errorf("chat_system_prompts: %w", err)
	}
	var old []string
	for hash, body := range bodies {
		old = append(old, hash)
		a := &args{v: []any{project, since}}
		calls := ownCallTexts
		calls.owner = fmt.Sprintf("%s AND system_prompt_hash = $%d", ownModelCalls, a.add(hash))
		if err := r.maskTexts(ctx, tx, calls, a.v, mask, out); err != nil {
			return err
		}
		masked := persistence.HashChatSystemPrompt(body)
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_system_prompts (hash, body, created_at) VALUES ($1, $2, $3) ON CONFLICT (hash) DO NOTHING`,
			masked, body, r.clock()); err != nil {
			return fmt.Errorf("chat_system_prompts: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chat_audit_log SET system_prompt_hash = $4 WHERE `+calls.owner, append(a.v, masked)...); err != nil {
			return fmt.Errorf("chat_system_prompts: %w", err)
		}
	}
	out.Rows["chat_system_prompts"] += len(old)
	return r.dropUnusedPrompts(ctx, tx, old)
}

// dropUnusedPrompts deletes those system prompts that no chat turn uses. It
// reads chat_audit_log once for each batch: that column has no index.
func (r *Repository) dropUnusedPrompts(ctx context.Context, x persistence.DBTX, hashes []string) error {
	for b := range slices.Chunk(hashes, reachBatch) {
		a := &args{}
		if _, err := x.ExecContext(ctx, fmt.Sprintf(`DELETE FROM chat_system_prompts p WHERE p.hash IN (%s)
			AND NOT EXISTS (SELECT 1 FROM chat_audit_log c WHERE c.system_prompt_hash = p.hash)`, in(a, b)), a.v...); err != nil {
			return fmt.Errorf("chat_system_prompts: %w", err)
		}
	}
	return nil
}

// MaskChatCopies implements datasubject.PersonRecords.
func (r *Repository) MaskChatCopies(ctx context.Context, s datasubject.PersonScope, mask datasubject.MaskFunc) (datasubject.MaskedRecord, error) {
	out := datasubject.MaskedRecord{Rows: map[string]int{}}
	err := r.maskVerdicts(ctx, s, mask, &out)
	if err == nil {
		err = r.flushed(ctx, r.maskTurnPrompts(ctx, s.Prompts, mask, &out))
	}
	if err != nil {
		return datasubject.MaskedRecord{}, fmt.Errorf("subjectstore: mask the copies of the person's chats: %w", err)
	}
	return out, nil
}

// maskVerdicts masks the person in the safety checks of tool calls, and removes
// their chat number from them. A check has no author and no index on its task or
// chat, so it reads all checks of each project in scope, and one that another
// person's words about them led to is masked too.
func (r *Repository) maskVerdicts(ctx context.Context, s datasubject.PersonScope, mask datasubject.MaskFunc, out *datasubject.MaskedRecord) error {
	for _, project := range s.Projects {
		if err := r.personTx(ctx, func(tx *sql.Tx) error {
			before := out.Rows["intent_verdicts"]
			if err := r.maskTexts(ctx, tx, verdictTexts, []any{project}, mask, out); err != nil {
				return err
			}
			a := &args{v: []any{project}}
			res, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE intent_verdicts SET chat_id = NULL WHERE project_id = $1 AND chat_id IN (%s)`,
				in(a, telegramChats(s))), a.v...)
			if err != nil {
				return fmt.Errorf("intent_verdicts: %w", err)
			}
			n, err := res.RowsAffected()
			out.Rows["intent_verdicts"] = max(out.Rows["intent_verdicts"], before+int(n))
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// maskTurnPrompts handles the system prompts of the person's chat turns: the
// erasure deleted the turns, so most prompts have no user left and go. One that
// another person's turn uses too is masked for that turn. Each turn moves in its
// own transaction, under the locks of its tasks, so after an error some have moved:
// the executor then reports every prompt by its hash, and the next run goes on with
// those (scopeUnfinished, GitHub #1494).
func (r *Repository) maskTurnPrompts(ctx context.Context, hashes []string, mask datasubject.MaskFunc, out *datasubject.MaskedRecord) error {
	if err := r.dropUnusedPrompts(ctx, r.db, hashes); err != nil {
		return err
	}
	for b := range slices.Chunk(hashes, reachBatch) {
		a := &args{}
		rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT hash, body FROM chat_system_prompts WHERE hash IN (%s)`, in(a, b)), a.v...)
		if err != nil {
			return fmt.Errorf("chat_system_prompts: %w", err)
		}
		bodies, err := maskBodies(rows, mask)
		if err != nil {
			return fmt.Errorf("chat_system_prompts: %w", err)
		}
		for old, body := range bodies {
			hash := persistence.HashChatSystemPrompt(body)
			if _, err := r.db.ExecContext(ctx, `INSERT INTO chat_system_prompts (hash, body, created_at) VALUES ($1, $2, $3) ON CONFLICT (hash) DO NOTHING`,
				hash, body, r.clock()); err != nil {
				return fmt.Errorf("chat_system_prompts: %w", err)
			}
			var moved datasubject.TurnResult
			if err := r.rekeyReferrers(ctx, old, hash, &moved); err != nil {
				return err
			}
			for _, d := range moved.DeferredReferrers {
				if out.PromptsInUse == nil {
					out.PromptsInUse = map[string]string{}
				}
				if out.PromptsInUse[old] == "" {
					out.PromptsInUse[old] = d.LiveTaskID
				}
			}
		}
		out.Rows["chat_system_prompts"] += len(bodies)
	}
	return nil
}

// workTablesLeft is every other table with rows of a task, run or mission, and
// why an erasure of the person who started it does not mask them.
var workTablesLeft = map[string]string{
	"artifacts":                 "erased through a link, which only an administrator makes",
	"task_messages":             "the person's own are found by their author; one that names the person, through a link",
	"project_memory_chunks":     "erased through a link: of their own notes, of a confirmed graph entity, or made by an administrator",
	"blackbox_trace_cache":      "every erasure empties it",
	"task_watchers":             "the rows of the person's own chat are deleted",
	"task_chat_messages":        "the rows of the person's own chat are deleted",
	"mission_chats":             "the rows the person made are deleted",
	"mission_chat_replies":      "the rows the person made are deleted",
	"profile_use_audit":         "the rows about the person's profile are deleted",
	"tool_audit_log":            "retained, named in the reports",
	"memory_retrieval_audit":    "retained, named in the reports",
	"autonomy_evaluations":      "retained, named in the reports",
	"ai_output_marks":           "retained, named in the reports",
	"task_llm_usage":            "retained, named in the reports",
	"broker_actions":            "retained, named in the reports",
	"web_write_actions":         "retained, named in the reports",
	"write_decisions":           "retained, named in the reports",
	"task_credentials":          "a stored secret, encrypted; it goes with its task",
	"a2a_push_configs":          "an address of the calling system",
	"task_inherited_sources":    "names of tools and addresses a task read from",
	"task_observed_sources":     "names of tools and addresses a task read from",
	"secret_redaction_audit":    "types and counts",
	"execution_tool_grants":     "names of tools",
	"execution_injected_skills": "ids and hashes",
	"task_end_notices":          "a task's id and a time",
	"webhook_events":            "ids and hashes",
	"tasks_lease_audit":         "status changes and the statement that made them",
	"recovery_events":           "ids and times",
	"budget_reservations":       "amounts",
	"llm_call_failures":         "error codes",
	"instinct_applications":     "ids and results",
	"instinct_tool_error_steps": "names of tools",
	"forge_pr_review_state":     "a pull request's commits",
	"trading_orders":            "orders",
	"trading_funnel_candidates": "trading signals",
	"trading_shadow_decisions":  "trading signals",
}

// MaskedColumns returns the columns of a table that an erasure masks by the
// person's identifiers, for the test over the schema.
func MaskedColumns(table string) (cols []string) {
	for _, t := range slices.Concat(taskTexts, missionTexts, namedTexts) {
		if t.table == table {
			for _, c := range t.cols {
				cols = addNew(cols, c.name)
			}
		}
	}
	return cols
}

// MaskKeys returns, for each table maskTexts changes, the columns it finds a row by.
func MaskKeys() map[string][]string {
	out := map[string][]string{}
	for _, t := range slices.Concat(taskTexts, missionTexts, namedTexts, []textTable{ownCallTexts, verdictTexts}) {
		out[t.table] = strings.Split(t.key, ", ")
	}
	return out
}

// WorkTables returns the tables a masking reaches and the others with their
// reason, for the test over the database's own list of tables.
func WorkTables() (masked []string, left map[string]string) {
	for _, t := range slices.Concat(taskTexts, missionTexts) {
		masked = addNew(masked, t.table)
	}
	return addNew(masked, "intent_verdicts"), workTablesLeft
}

// personSource is one kind of record in the access report: a query for (id,
// project, text) with one IN list, and what the text is, in plain words.
type personSource struct {
	table, sql, origin string
	vals               []string
}

func (r *Repository) personSources(s datasubject.PersonScope) []personSource {
	started := `SELECT id, project_id, ` + r.d.colText(payloadCol) + ` FROM tasks WHERE %s ORDER BY id`
	const mine = "the instructions of a task you started"
	from := []personSource{
		{"tasks", fmt.Sprintf(started, "created_by_actor IN (%s)"), mine, principals(s)},
		{"tasks", fmt.Sprintf(started, "created_by_api_key_id IN (%s)"), mine, s.Keys},
		{"tasks", fmt.Sprintf(started, "chat_turn_id IN (%s)"), mine, s.Turns},
		{"missions", `SELECT id, project_id, charter FROM missions WHERE created_by IN (%s) ORDER BY id`, "the charter of a mission you started", principals(s)},
		{"mission_events", `SELECT CAST(e.id AS TEXT), m.project_id, e.body FROM mission_chat_replies c
			JOIN mission_events e ON e.mission_id = c.mission_id AND e.reference = c.reference AND e.kind = 'operator'
			JOIN missions m ON m.id = e.mission_id WHERE c.author IN (%s) ORDER BY e.id`, "a message you wrote to a mission", principals(s)},
	}
	if r.d.Reminders {
		from = append(from, personSource{"dispatcher_reminders", `SELECT id, COALESCE(project_id, ''), content FROM dispatcher_reminders
			WHERE operator_id IN (%s) ORDER BY id`, "a reminder you asked for", reminderOwners(s, s.Accounts)})
	}
	return from
}

// PersonRecordItems is what the access report says of the tasks the person
// started, their missions, what they wrote to a mission, and their reminders. A
// message to a mission is theirs only when its author was recorded, as it is
// for one sent from a chat.
func (r *Repository) PersonRecordItems(ctx context.Context, subjectID string) ([]datasubject.Item, error) {
	s, err := r.PersonScope(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	var out []datasubject.Item
	seen := map[string]bool{}
	for _, f := range r.personSources(s) {
		for b := range slices.Chunk(f.vals, reachBatch) {
			items, err := r.personItems(ctx, f, b)
			if err != nil {
				return nil, fmt.Errorf("subjectstore: %s for the access report: %w", f.table, r.d.mapErr(err))
			}
			for _, it := range items {
				if key := f.table + " " + it.RowID; !seen[key] {
					seen[key] = true
					out = append(out, it)
				}
			}
		}
	}
	return out, nil
}

func (r *Repository) personItems(ctx context.Context, f personSource, vals []string) (out []datasubject.Item, err error) {
	a := &args{}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(f.sql, in(a, vals)), a.v...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, project string
		var content sql.NullString
		if err := rows.Scan(&id, &project, &content); err != nil {
			return nil, err
		}
		text := content.String
		if text == "" {
			continue
		}
		// Written by the person, so scanned for credentials as any export text.
		if f.table == "tasks" {
			text = redactExportJSON("payload", text)
		} else {
			text = redactExportText(exportDetectorFn(), text)
		}
		out = append(out, datasubject.Item{Table: datasubject.LinkableTable(f.table), RowID: id, ProjectID: project,
			Source: datasubject.SourceAuthenticated, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow,
			Content: text, Context: f.table + " record " + id, Origin: f.origin, ProvidedBySubject: true})
	}
	return out, rows.Err()
}
