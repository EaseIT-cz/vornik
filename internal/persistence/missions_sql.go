package persistence

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// One SQL implementation for both drivers: $n placeholders and standard SQL.
// Only the form of a time argument differs, so the constructor takes it.

// SQLMissionRepository implements MissionRepository.
type SQLMissionRepository struct {
	db    DBTX
	at    func(time.Time) any
	audit func(DBTX) AdminAuditRepository
}

var _ MissionRepository = (*SQLMissionRepository)(nil)

// NewSQLMissionRepository builds the repository; at turns a time into the
// driver's argument (SQLite stores text), audit is the driver's constructor of
// the admin audit, for a record in the transaction of the change.
func NewSQLMissionRepository(db DBTX, at func(time.Time) any, audit func(DBTX) AdminAuditRepository) *SQLMissionRepository {
	return &SQLMissionRepository{db: db, at: at, audit: audit}
}

func (r *SQLMissionRepository) atPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return r.at(*t)
}

const missionColumns = `id, project_id, charter, model, status, turn_no, lease_expires_at, next_wake_at, not_before,
	daily_token_limit, tasks_created, idle_turns, failed_turns, notice, notice_sent_at, limit_notice_day,
	created_by, created_at, updated_at, summary, summary_seq, summary_failures, report_mode,
	notify_needs, notify_jobs, notify_status, notice_type`

// missionTime reads a time column of either driver; a NULL leaves t nil.
type missionTime struct{ t *time.Time }

// Scan implements sql.Scanner.
func (m *missionTime) Scan(src any) error {
	m.t = nil
	switch v := src.(type) {
	case nil:
		return nil
	case time.Time:
		u := v.UTC()
		m.t = &u
		return nil
	case []byte:
		return m.parse(string(v))
	case string:
		return m.parse(v)
	}
	return fmt.Errorf("mission time: unexpected type %T", src)
}

func (m *missionTime) parse(s string) error {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return fmt.Errorf("mission time %q: %w", s, err)
	}
	t = t.UTC()
	m.t = &t
	return nil
}

func (m missionTime) value() time.Time {
	if m.t == nil {
		return time.Time{}
	}
	return *m.t
}

func scanMission(row interface{ Scan(...any) error }) (*Mission, error) {
	var m Mission
	var lease, wake, notBefore, sent, created, updated missionTime
	err := row.Scan(&m.ID, &m.ProjectID, &m.Charter, &m.Model, &m.Status, &m.TurnNo, &lease, &wake, &notBefore,
		&m.DailyTokenLimit, &m.TasksCreated, &m.IdleTurns, &m.FailedTurns, &m.Notice, &sent, &m.LimitNoticeDay,
		&m.CreatedBy, &created, &updated, &m.Summary, &m.SummarySeq, &m.SummaryFailures, &m.ReportMode,
		&m.NotifyNeeds, &m.NotifyJobs, &m.NotifyStatus, &m.NoticeType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.LeaseExpiresAt, m.NextWakeAt, m.NotBefore, m.NoticeSentAt = lease.t, wake.t, notBefore.t, sent.t
	m.CreatedAt, m.UpdatedAt = created.value(), updated.value()
	return &m, nil
}

// Create implements MissionRepository.
func (r *SQLMissionRepository) Create(ctx context.Context, m *Mission) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO missions
		(id, project_id, charter, model, status, next_wake_at, daily_token_limit, created_by, created_at, updated_at, report_mode, notify_needs, notify_jobs, notify_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $10, $11, $12, $13)`,
		m.ID, m.ProjectID, m.Charter, m.Model, string(m.Status), r.atPtr(m.NextWakeAt), m.DailyTokenLimit,
		m.CreatedBy, r.at(m.CreatedAt), cmp.Or(m.ReportMode, MissionReportsNone), m.NotifyNeeds, m.NotifyJobs, m.NotifyStatus)
	return err
}

// Get implements MissionRepository.
func (r *SQLMissionRepository) Get(ctx context.Context, id string) (*Mission, error) {
	return scanMission(r.db.QueryRowContext(ctx, `SELECT `+missionColumns+` FROM missions WHERE id = $1`, id))
}

// List implements MissionRepository.
func (r *SQLMissionRepository) List(ctx context.Context, projectID string) ([]*Mission, error) {
	return r.query(ctx, `WHERE project_id = $1 ORDER BY created_at DESC, id`, projectID)
}

// UnsentNotices implements MissionRepository.
func (r *SQLMissionRepository) UnsentNotices(ctx context.Context) ([]*Mission, error) {
	return r.query(ctx, `WHERE notice <> '' AND notice_sent_at IS NULL AND notice_type <> 'off' AND status <> 'STOPPED' ORDER BY updated_at, id`)
}

func (r *SQLMissionRepository) query(ctx context.Context, rest string, args ...any) ([]*Mission, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+missionColumns+` FROM missions `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Mission
	for rows.Next() {
		m, err := scanMission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// missionDueSQL is what wakes a mission at $1 (design 10.3): no turn holds
// it, it is not asleep, and it was interrupted, or has an event or a wake
// time that passed. WAITING_OPERATOR wakes only by the operator's words. A
// failure counts from $2 back (MissionFailedEventDelay).
const missionDueSQL = `(m.lease_expires_at IS NULL OR m.lease_expires_at <= $1)
	AND (m.not_before IS NULL OR m.not_before <= $1)
	AND ((m.status = 'ACTIVE' AND (m.lease_expires_at IS NOT NULL OR m.next_wake_at <= $1
	        OR EXISTS (SELECT 1 FROM mission_events e WHERE e.mission_id = m.id AND e.consumed_turn IS NULL
	            AND (e.task_status <> 'FAILED' OR e.created_at <= $2))))
	  OR (m.status = 'WAITING_OPERATOR' AND EXISTS (SELECT 1 FROM mission_events e
	        WHERE e.mission_id = m.id AND e.consumed_turn IS NULL AND e.kind = 'operator')))`

// ClaimDue implements MissionRepository. The conditional UPDATE decides: of
// two leaders that read the same candidate, one changes the row and the other
// looks again. It asks again whether the mission is due: the turn that ended in
// between may have left a question or a sleep, under the same turn number.
func (r *SQLMissionRepository) ClaimDue(ctx context.Context, now, leaseUntil time.Time) (*Mission, error) {
	failedBefore := r.at(now.Add(-MissionFailedEventDelay))
	for {
		var id string
		var turn int64
		err := r.db.QueryRowContext(ctx, `SELECT m.id, m.turn_no FROM missions m WHERE `+missionDueSQL+`
			ORDER BY COALESCE((SELECT MIN(e.created_at) FROM mission_events e
				WHERE e.mission_id = m.id AND e.consumed_turn IS NULL), m.next_wake_at, m.updated_at), m.id
			LIMIT 1`, r.at(now), failedBefore).Scan(&id, &turn)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		n, err := affected(r.db.ExecContext(ctx, `UPDATE missions AS m
			SET turn_no = turn_no + 1, status = 'ACTIVE', lease_expires_at = $5, updated_at = $1
			WHERE m.id = $3 AND m.turn_no = $4 AND `+missionDueSQL,
			r.at(now), failedBefore, id, turn, r.at(leaseUntil)))
		if err != nil {
			return nil, err
		}
		if n == 1 {
			return r.Get(ctx, id)
		}
	}
}

func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RenewLease implements MissionRepository.
func (r *SQLMissionRepository) RenewLease(ctx context.Context, id string, turn int64, until time.Time) error {
	return fenced(r.db.ExecContext(ctx, `UPDATE missions SET lease_expires_at = $3
		WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE' AND lease_expires_at IS NOT NULL`, id, turn, r.at(until)))
}

// fenced turns "changed no row" into ErrMissionFenced.
func fenced(res sql.Result, err error) error {
	n, err := affected(res, err)
	if err == nil && n == 0 {
		return ErrMissionFenced
	}
	return err
}

// StoreSummary implements MissionRepository.
func (r *SQLMissionRepository) StoreSummary(ctx context.Context, id string, turn int64, summary string, upTo int64) error {
	return fenced(r.db.ExecContext(ctx, `UPDATE missions SET summary = $3, summary_seq = $4, summary_failures = 0
		WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE'`, id, turn, summary, upTo))
}

// SummaryFailed implements MissionRepository.
func (r *SQLMissionRepository) SummaryFailed(ctx context.Context, id string, turn int64) error {
	return fenced(r.db.ExecContext(ctx, `UPDATE missions SET summary_failures = summary_failures + 1
		WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE'`, id, turn))
}

// Append implements MissionRepository.
func (r *SQLMissionRepository) Append(ctx context.Context, id string, turn int64, msgs []MissionMessage, consumed []int64) error {
	return RunInTx(ctx, r.db, func(x DBTX) error {
		// First: it holds the row until the commit, so no pause, stop or
		// other turn comes between the check and the writes.
		if err := fenced(x.ExecContext(ctx, `UPDATE missions SET updated_at = updated_at
			WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE'`, id, turn)); err != nil {
			return err
		}
		// What the operator was told is older than their message now. Left there,
		// an answered question looked open (GitHub #1596).
		if slices.ContainsFunc(msgs, func(m MissionMessage) bool { return m.Kind == MissionMessageOperator }) {
			if _, err := x.ExecContext(ctx, `UPDATE missions SET notice = '' WHERE id = $1 AND failed_turns = 0`, id); err != nil {
				return err
			}
		}
		if err := r.insertMessages(ctx, x, id, turn, msgs); err != nil {
			return err
		}
		for _, ev := range consumed {
			if _, err := x.ExecContext(ctx, `UPDATE mission_events SET consumed_turn = $3
				WHERE mission_id = $1 AND id = $2 AND consumed_turn IS NULL`, id, ev, turn); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *SQLMissionRepository) insertMessages(ctx context.Context, x DBTX, id string, turn int64, msgs []MissionMessage) error {
	if len(msgs) == 0 {
		return nil
	}
	var seq int64
	if err := x.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM mission_messages WHERE mission_id = $1`, id).Scan(&seq); err != nil {
		return err
	}
	for _, m := range msgs {
		seq++
		if _, err := x.ExecContext(ctx, `INSERT INTO mission_messages
			(mission_id, seq, turn_no, kind, content, tool_calls, tool_call_id, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			id, seq, turn, m.Kind, m.Content, m.ToolCalls, m.ToolCallID, r.at(m.CreatedAt)); err != nil {
			return err
		}
		for _, src := range m.Sources {
			if _, err := x.ExecContext(ctx, `INSERT INTO mission_sources
				(mission_id, source_hash, requires_review, sources, created_at) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (mission_id, source_hash) WHERE cleared_at IS NULL DO NOTHING`,
				id, src.Hash, src.RequiresReview, nullableText(src.Sources), r.at(m.CreatedAt)); err != nil {
				return err
			}
		}
	}
	return nil
}

// EndTurn implements MissionRepository.
func (r *SQLMissionRepository) EndTurn(ctx context.Context, id string, turn int64, end MissionTurnEnd) error {
	return RunInTx(ctx, r.db, func(x DBTX) error {
		if err := fenced(x.ExecContext(ctx, `UPDATE missions SET lease_expires_at = NULL, status = $3, next_wake_at = $4,
			not_before = $5, idle_turns = $6, failed_turns = $7, notice = `+withoutFailure+`
			WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE'`,
			id, turn, string(end.Status), r.atPtr(end.NextWakeAt), r.atPtr(end.NotBefore), end.IdleTurns, end.FailedTurns)); err != nil {
			return err
		}
		if end.Notice != "" {
			kind, on := MissionNoticeStatus, "notify_status"
			if end.Status == MissionWaitingOperator {
				kind, on = MissionNoticeNeeds, "notify_needs"
			}
			if end.FailedTurns > 0 { // why a turn failed stands on the page and is not sent
				on = "1 = 0"
			}
			if _, err := x.ExecContext(ctx, `UPDATE missions SET notice = $2, notice_sent_at = NULL,
				notice_type = CASE WHEN `+on+` THEN '`+kind+`' ELSE 'off' END WHERE id = $1`, id, end.Notice); err != nil {
				return err
			}
		}
		if end.LimitNoticeDay != "" || end.NotBefore == nil {
			if _, err := x.ExecContext(ctx, `UPDATE missions SET limit_notice_day = $2 WHERE id = $1`, id, end.LimitNoticeDay); err != nil {
				return err
			}
		}
		if err := r.insertMessages(ctx, x, id, turn, end.Messages); err != nil {
			return err
		}
		if end.NotBefore != nil { // failed, or asleep at a limit
			return nil
		}
		return settleChatReplies(ctx, x, id)
	})
}

// Messages implements MissionRepository.
func (r *SQLMissionRepository) Messages(ctx context.Context, id string) ([]MissionMessage, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT seq, turn_no, kind, content, tool_calls, tool_call_id, created_at
		FROM mission_messages WHERE mission_id = $1 ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionMessage
	for rows.Next() {
		var m MissionMessage
		var at missionTime
		if err := rows.Scan(&m.Seq, &m.TurnNo, &m.Kind, &m.Content, &m.ToolCalls, &m.ToolCallID, &at); err != nil {
			return nil, err
		}
		m.CreatedAt = at.value()
		out = append(out, m)
	}
	return out, rows.Err()
}

func nullableText(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// Sources implements MissionRepository.
func (r *SQLMissionRepository) Sources(ctx context.Context, id string) ([]MissionSource, error) {
	return unclearedSources(ctx, r.db, id)
}

func unclearedSources(ctx context.Context, x DBTX, id string) ([]MissionSource, error) {
	rows, err := x.QueryContext(ctx, `SELECT source_hash, requires_review, sources FROM mission_sources
		WHERE mission_id = $1 AND cleared_at IS NULL ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionSource
	for rows.Next() {
		var s MissionSource
		if err := rows.Scan(&s.Hash, &s.RequiresReview, &s.Sources); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// AddReport implements MissionRepository.
func (r *SQLMissionRepository) AddReport(ctx context.Context, turn int64, report MissionReport, dailyMax int) (before *MissionReport, err error) {
	err = RunInTx(ctx, r.db, func(x DBTX) error {
		// First, as in Append: it holds the row until the commit, so two reports
		// of a mission cannot both pass the checks below.
		if err := fenced(x.ExecContext(ctx, `UPDATE missions SET updated_at = updated_at
			WHERE id = $1 AND turn_no = $2 AND status = 'ACTIVE'`, report.MissionID, turn)); err != nil {
			return err
		}
		same, err := missionReportRows(ctx, x, `WHERE r.mission_id = $1 AND r.report_hash = $2`, report.MissionID, report.Hash)
		if err != nil {
			return err
		}
		if len(same) > 0 {
			before = &same[0]
			return nil
		}
		day := report.CreatedAt.UTC().Truncate(24 * time.Hour)
		var today int
		if err := x.QueryRowContext(ctx, `SELECT COUNT(*) FROM mission_reports WHERE mission_id = $1 AND created_at >= $2 AND created_at < $3`,
			report.MissionID, r.at(day), r.at(day.Add(24*time.Hour))).Scan(&today); err != nil {
			return err
		}
		if today >= dailyMax {
			return ErrMissionReportCap
		}
		_, err = x.ExecContext(ctx, `INSERT INTO mission_reports (mission_id, report_hash, body, outside, message_seq, delivery, created_at)
			SELECT id, $2, $3, $4, $5, CASE WHEN report_mode = 'none' THEN 'off' ELSE 'waiting' END, $6 FROM missions WHERE id = $1`,
			report.MissionID, report.Hash, report.Body, report.Outside, report.MessageSeq, r.at(report.CreatedAt))
		return err
	})
	return before, err
}

func missionReportRows(ctx context.Context, x DBTX, rest string, args ...any) ([]MissionReport, error) {
	rows, err := x.QueryContext(ctx, `SELECT r.id, r.mission_id, r.report_hash, r.body, r.outside, r.message_seq, r.delivery, r.created_at
		FROM mission_reports r `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionReport
	for rows.Next() {
		var m MissionReport
		var at missionTime
		if err := rows.Scan(&m.ID, &m.MissionID, &m.Hash, &m.Body, &m.Outside, &m.MessageSeq, &m.Delivery, &at); err != nil {
			return nil, err
		}
		m.CreatedAt = at.value()
		out = append(out, m)
	}
	return out, rows.Err()
}

// Reports implements MissionRepository.
func (r *SQLMissionRepository) Reports(ctx context.Context, id string, limit int) ([]MissionReport, error) {
	return missionReportRows(ctx, r.db, `WHERE r.mission_id = $1 ORDER BY r.id DESC LIMIT $2`, id, limit)
}

// WaitingReports implements MissionRepository.
func (r *SQLMissionRepository) WaitingReports(ctx context.Context, since time.Time) ([]MissionReport, error) {
	return missionReportRows(ctx, r.db, `JOIN missions m ON m.id = r.mission_id
		WHERE r.delivery = 'waiting' AND r.created_at >= $1 AND m.report_mode <> 'none' AND m.status <> 'STOPPED' ORDER BY r.mission_id, r.id`, r.at(since))
}

// MarkReportsSent implements MissionRepository.
func (r *SQLMissionRepository) MarkReportsSent(ctx context.Context, ids []int64) error {
	for _, id := range ids {
		if _, err := r.db.ExecContext(ctx, `UPDATE mission_reports SET delivery = 'sent' WHERE id = $1`, id); err != nil {
			return err
		}
	}
	return nil
}

// Edit implements MissionRepository.
func (r *SQLMissionRepository) Edit(ctx context.Context, id string, edit MissionEdit, at time.Time, entry *AdminAuditEntry) error {
	return RunInTx(ctx, r.db, func(x DBTX) error {
		// The first statement takes the row, so the old values read below are
		// those the edit replaces.
		wake := `, not_before = NULL, notice = ` + withoutFailure + `, failed_turns = 0, next_wake_at = CASE WHEN status = 'ACTIVE' THEN $2 ELSE next_wake_at END`
		if edit.Notice == "" {
			wake = ""
		}
		n, err := affected(x.ExecContext(ctx, `UPDATE missions SET updated_at = $2`+wake+` WHERE id = $1 AND status <> 'STOPPED'`, id, r.at(at)))
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrMissionStopped
		}
		var old Mission
		if err := x.QueryRowContext(ctx, `SELECT charter, model, daily_token_limit, report_mode, notify_needs, notify_jobs, notify_status FROM missions WHERE id = $1`,
			id).Scan(&old.Charter, &old.Model, &old.DailyTokenLimit, &old.ReportMode, &old.NotifyNeeds, &old.NotifyJobs, &old.NotifyStatus); err != nil {
			return err
		}
		if edit.Was != "" && edit.Was != old.Fingerprint() || edit.WasSwitches != "" && edit.WasSwitches != old.SwitchMark() {
			return ErrMissionChanged
		}
		var before MissionEdit
		if edit.Charter != nil {
			before.Charter = &old.Charter
		}
		if edit.Model != nil {
			before.Model = &old.Model
		}
		if edit.DailyTokenLimit != nil {
			before.DailyTokenLimit = &old.DailyTokenLimit
		}
		if edit.ReportMode != nil {
			before.ReportMode = &old.ReportMode
		}
		if edit.Notify.NeedsYou != nil {
			before.Notify.NeedsYou = &old.NotifyNeeds
		}
		if edit.Notify.JobResults != nil {
			before.Notify.JobResults = &old.NotifyJobs
		}
		if edit.Notify.Status != nil {
			before.Notify.Status = &old.NotifyStatus
		}
		// Before and after the change. Before: a SQLite database that got the
		// switches later may still hold reports from when they were on.
		switches := edit.ReportMode != nil || edit.Notify != (MissionNotify{})
		if switches {
			if err := dropUnwanted(ctx, x, id); err != nil {
				return err
			}
		}
		if _, err := x.ExecContext(ctx, `UPDATE missions SET charter = COALESCE($2, charter), model = COALESCE($3, model),
			daily_token_limit = COALESCE($4, daily_token_limit), report_mode = COALESCE($5, report_mode),
			notify_needs = COALESCE($6, notify_needs), notify_jobs = COALESCE($7, notify_jobs), notify_status = COALESCE($8, notify_status) WHERE id = $1`,
			id, edit.Charter, edit.Model, edit.DailyTokenLimit, edit.ReportMode, edit.Notify.NeedsYou, edit.Notify.JobResults, edit.Notify.Status); err != nil {
			return err
		}
		if switches {
			if err := dropUnwanted(ctx, x, id); err != nil {
				return err
			}
		}
		if edit.Notice != "" {
			if err := insertMissionEvent(ctx, x, MissionEvent{MissionID: id, Kind: MissionEventOperator,
				Reference: GenerateID("mmsg"), Text: edit.Notice}, r.at(at)); err != nil {
				return err
			}
		}
		was, err := json.Marshal(before)
		if err != nil {
			return err
		}
		now, err := json.Marshal(edit)
		if err != nil {
			return err
		}
		entry.Before, entry.After = string(was), string(now)
		return r.audit(x).Insert(ctx, entry)
	})
}

// dropUnwanted takes back what waits to be sent and is switched off, so that
// switching it on again sends only what comes after.
func dropUnwanted(ctx context.Context, x DBTX, id string) error {
	for _, q := range []string{
		`UPDATE mission_reports SET delivery = 'off' WHERE mission_id = $1 AND delivery = 'waiting'
			AND EXISTS (SELECT 1 FROM missions WHERE id = $1 AND report_mode = 'none')`,
		`UPDATE mission_events SET delivery = 'off' WHERE mission_id = $1 AND delivery = 'waiting'
			AND EXISTS (SELECT 1 FROM missions WHERE id = $1 AND NOT notify_jobs
				AND NOT (notify_needs AND ` + lacksDependencies("mission_events.task_id") + `))`,
		`UPDATE missions SET notice_type = 'off' WHERE id = $1 AND notice_sent_at IS NULL
			AND (notice_type = 'needs' AND NOT notify_needs OR notice_type = 'status' AND NOT notify_status)`,
	} {
		if _, err := x.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// ClearSources implements MissionRepository.
func (r *SQLMissionRepository) ClearSources(ctx context.Context, id string, at time.Time, entry *AdminAuditEntry) (cleared []MissionSource, err error) {
	err = RunInTx(ctx, r.db, func(x DBTX) error {
		// It holds the row, as Append and a task creation do: what is returned
		// is what is cleared.
		if _, err := x.ExecContext(ctx, `UPDATE missions SET updated_at = $2 WHERE id = $1`, id, r.at(at)); err != nil {
			return err
		}
		var err error
		if cleared, err = unclearedSources(ctx, x, id); err != nil || len(cleared) == 0 {
			return err
		}
		if _, err := x.ExecContext(ctx, `UPDATE mission_sources SET cleared_at = $2, cleared_by = $3
			WHERE mission_id = $1 AND cleared_at IS NULL`, id, r.at(at), entry.Principal); err != nil {
			return err
		}
		before, err := json.Marshal(auditSources(cleared))
		if err != nil {
			return err
		}
		entry.Before = string(before)
		return r.audit(x).Insert(ctx, entry)
	})
	if err != nil {
		return nil, err
	}
	return cleared, nil
}

// auditSources is the whole of each cleared row: its hash, and its blob as it
// is stored, or as text when it is not JSON.
func auditSources(rows []MissionSource) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, s := range rows {
		row := map[string]any{"hash": s.Hash, "requires_review": s.RequiresReview}
		if json.Valid(s.Sources) {
			row["sources"] = json.RawMessage(s.Sources)
		} else if len(s.Sources) > 0 {
			row["sources"] = string(s.Sources)
		}
		out = append(out, row)
	}
	return out
}

// CopyMissionSources gives a task that a mission created what the mission has
// read, and what the daemon gave the task itself. It runs in the creating
// transaction, after the insert; AdmitMissionTask holds the missions row, so no
// source is stored or cleared in between. A child task needs no copy: the gates
// read its ancestors.
func CopyMissionSources(ctx context.Context, x DBTX, task *Task) error {
	if task.MissionID == nil || task.ParentTaskID != nil {
		return nil
	}
	if _, err := x.ExecContext(ctx, `INSERT INTO task_inherited_sources (task_id, source_hash, requires_review, sources)
		SELECT $1, source_hash, requires_review, sources FROM mission_sources
		WHERE mission_id = $2 AND cleared_at IS NULL`, task.ID, *task.MissionID); err != nil {
		return err
	}
	if err := inheritSources(ctx, x, task.ID, task.OutsideSources); err != nil {
		return err
	}
	for _, text := range task.OutsideTexts {
		text.TaskID = task.ID
		if err := NewWriteJudgments(x).AddText(ctx, text); err != nil {
			return err
		}
	}
	return nil
}

// TaskTreeSources implements MissionRepository.
func (r *SQLMissionRepository) TaskTreeSources(ctx context.Context, projectID string, taskIDs []string) ([]TaintedStepRow, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	args := []any{projectID}
	in := make([]string, len(taskIDs))
	for i, id := range taskIDs {
		args = append(args, id)
		in[i] = fmt.Sprintf("$%d", len(args))
	}
	return r.treeSources(ctx, false, `line(id, parent) AS (
			SELECT id, parent_task_id FROM tasks WHERE project_id = $1 AND id IN (`+strings.Join(in, ", ")+`)
			UNION SELECT p.id, p.parent_task_id FROM tasks p JOIN line l ON p.id = l.parent),
		tree(id) AS (
			SELECT id FROM line`, args...)
}

// SourcesBelow implements MissionRepository.
func (r *SQLMissionRepository) SourcesBelow(ctx context.Context, taskID string) ([]TaintedStepRow, error) {
	return r.treeSources(ctx, false, `tree(id) AS (
			SELECT id FROM tasks WHERE id = $1`, taskID)
}

// subtasksOf selects the tasks right below $1 whose text can reach it: not a
// fork of it, and not the first task of a project it created.
const subtasksOf = `SELECT id FROM tasks WHERE parent_task_id = $1
	AND creation_source <> '` + string(TaskCreationSourceFork) + `'
	AND COALESCE(goal_origin, '') <> '` + TaskGoalOriginSpawnProject + `'`

// SubtaskSources implements MissionRepository.
func (r *SQLMissionRepository) SubtaskSources(ctx context.Context, taskID string) ([]TaintedStepRow, error) {
	return r.treeSources(ctx, true, `tree(id) AS (`+subtasksOf, taskID)
}

// treeSources reads the sources of the tasks that start selects and of every
// task below them. start is the head of the recursive query, up to the first
// SELECT of tree. observed adds what a step that never ended has read.
func (r *SQLMissionRepository) treeSources(ctx context.Context, observed bool, start string, args ...any) ([]TaintedStepRow, error) {
	more := ""
	if observed {
		more = `
		UNION ALL
		SELECT task_id, FALSE, sources FROM task_observed_sources
			WHERE task_id IN (SELECT id FROM tree)`
	}
	rows, err := r.db.QueryContext(ctx, `WITH RECURSIVE `+start+`
			UNION SELECT c.id FROM tasks c JOIN tree t ON c.parent_task_id = t.id)
		SELECT task_id, requires_review, untrusted_sources FROM execution_step_outcomes
			WHERE untrusted_content_used = TRUE AND task_id IN (SELECT id FROM tree)
		UNION ALL
		SELECT task_id, requires_review, sources FROM task_inherited_sources
			WHERE task_id IN (SELECT id FROM tree)`+more, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TaintedStepRow
	for rows.Next() {
		var row TaintedStepRow
		var review sql.NullBool
		if err := rows.Scan(&row.TaskID, &review, &row.UntrustedSources); err != nil {
			return nil, err
		}
		row.RequiresReview = review.Bool
		out = append(out, row)
	}
	return out, rows.Err()
}

// InheritSources implements MissionRepository.
func (r *SQLMissionRepository) InheritSources(ctx context.Context, taskID string, sources []MissionSource) error {
	return RunInTx(ctx, r.db, func(x DBTX) error { return inheritSources(ctx, x, taskID, sources) })
}

func inheritSources(ctx context.Context, x DBTX, taskID string, sources []MissionSource) error {
	for _, src := range sources { // the task may have it already
		if _, err := x.ExecContext(ctx, `INSERT INTO task_inherited_sources (task_id, source_hash, requires_review, sources)
			VALUES ($1, $2, $3, $4) ON CONFLICT (task_id, source_hash) DO NOTHING`,
			taskID, src.Hash, src.RequiresReview, nullableText(src.Sources)); err != nil {
			return err
		}
	}
	return nil
}

// PendingEvents implements MissionRepository.
func (r *SQLMissionRepository) PendingEvents(ctx context.Context, id string) ([]MissionEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, mission_id, kind, reference, task_id, task_status, body, created_at
		FROM mission_events WHERE mission_id = $1 AND consumed_turn IS NULL ORDER BY id`, id)
	return missionEventRows(rows, err)
}

// WaitingJobResults implements MissionRepository.
func (r *SQLMissionRepository) WaitingJobResults(ctx context.Context, since time.Time) ([]MissionEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT e.id, e.mission_id, e.kind, e.reference, e.task_id, e.task_status, e.body, e.created_at
		FROM mission_events e JOIN missions m ON m.id = e.mission_id
		WHERE e.delivery = 'waiting' AND e.created_at >= $1 AND m.status <> 'STOPPED' ORDER BY e.mission_id, e.id`, r.at(since))
	return missionEventRows(rows, err)
}

// MarkJobResults implements MissionRepository.
func (r *SQLMissionRepository) MarkJobResults(ctx context.Context, ids []int64, delivery string) error {
	for _, id := range ids {
		if _, err := r.db.ExecContext(ctx, `UPDATE mission_events SET delivery = $2 WHERE id = $1`, id, delivery); err != nil {
			return err
		}
	}
	return nil
}

func missionEventRows(rows *sql.Rows, err error) ([]MissionEvent, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionEvent
	for rows.Next() {
		var e MissionEvent
		var at missionTime
		if err := rows.Scan(&e.ID, &e.MissionID, &e.Kind, &e.Reference, &e.TaskID, &e.TaskStatus, &e.Text, &at); err != nil {
			return nil, err
		}
		e.CreatedAt = at.value()
		out = append(out, e)
	}
	return out, rows.Err()
}

// lacksDependencies is the condition that a task failed because the project's
// dependencies are not installed: only a person can go on from there.
func lacksDependencies(taskID string) string {
	return `EXISTS (SELECT 1 FROM tasks t WHERE t.id = ` + taskID + ` AND t.status = 'FAILED'
		AND t.last_error_class = '` + TaskFailureClassDependenciesMissing + `')`
}

// toldOfDependencies is the condition that the operator was told so and no job
// of the mission has succeeded since: it is not said again at every new try.
var toldOfDependencies = `EXISTS (SELECT 1 FROM mission_events p WHERE p.mission_id = $1 AND p.delivery IN ('waiting', 'sent')
		AND ` + lacksDependencies("p.task_id") + `
		AND NOT EXISTS (SELECT 1 FROM mission_events d WHERE d.mission_id = $1 AND d.task_status = 'COMPLETED' AND d.id > p.id))`

// insertMissionEvent stores an event. The end of a task also waits to be told to
// the operator, where the mission's switch for job results is on, or the one
// for what needs a person and the task lacks its dependencies (GitHub #1421).
func insertMissionEvent(ctx context.Context, x DBTX, e MissionEvent, at any) error {
	delivery := `'off'`
	if e.Kind == MissionEventTask && MissionFinalTaskStatus(e.TaskStatus) {
		delivery = `(SELECT CASE WHEN notify_jobs OR notify_needs AND ` + lacksDependencies("$4") + ` AND NOT ` + toldOfDependencies + `
			THEN 'waiting' ELSE 'off' END FROM missions WHERE id = $1)`
	}
	_, err := x.ExecContext(ctx, `INSERT INTO mission_events
		(mission_id, kind, reference, task_id, task_status, body, created_at, delivery)
		VALUES ($1, $2, $3, $4, $5, $6, $7, `+delivery+`) ON CONFLICT (mission_id, kind, reference) DO NOTHING`,
		e.MissionID, e.Kind, e.Reference, e.TaskID, string(e.TaskStatus), e.Text, at)
	return err
}

// withoutFailure is a mission's notice when a turn's failure no longer holds:
// the reason of the failure (MissionTurnEnd.Notice) goes with it.
const withoutFailure = `CASE WHEN failed_turns > 0 THEN '' ELSE notice END`

// holdForOperator takes the mission's row for a message of the operator;
// ErrMissionStopped when there is no mission to read it. The message ends the
// pause after a failed turn, so the mission tries at once; the count of failed
// turns stays, so the third failure still parks it (GitHub #1421). A sleep at a
// limit has no failed turns and goes on.
func holdForOperator(ctx context.Context, x DBTX, id string, at any) error {
	n, err := affected(x.ExecContext(ctx, `UPDATE missions SET updated_at = $2, summary_failures = 0,
		not_before = CASE WHEN status = 'ACTIVE' AND failed_turns > 0 THEN NULL ELSE not_before END
		WHERE id = $1 AND status <> 'STOPPED'`, id, at))
	if err == nil && n == 0 {
		return ErrMissionStopped
	}
	return err
}

// AddOperatorMessage implements MissionRepository.
func (r *SQLMissionRepository) AddOperatorMessage(ctx context.Context, id, text string, at time.Time) error {
	return RunInTx(ctx, r.db, func(x DBTX) error {
		if err := holdForOperator(ctx, x, id, r.at(at)); err != nil {
			return err
		}
		return insertMissionEvent(ctx, x, MissionEvent{MissionID: id, Kind: MissionEventOperator,
			Reference: GenerateID("mmsg"), Text: text}, r.at(at))
	})
}

// Pause implements MissionRepository. Raising the turn number keeps a turn
// that is still running fenced after a resume.
func (r *SQLMissionRepository) Pause(ctx context.Context, id string, at time.Time) (bool, error) {
	n, err := affected(r.db.ExecContext(ctx, `UPDATE missions
		SET status = 'PAUSED', turn_no = turn_no + 1, lease_expires_at = NULL, updated_at = $2
		WHERE id = $1 AND status IN ('ACTIVE', 'WAITING_OPERATOR')`, id, r.at(at)))
	return n > 0, err
}

// Resume implements MissionRepository: one turn runs at once.
func (r *SQLMissionRepository) Resume(ctx context.Context, id string, at time.Time) (bool, error) {
	n, err := affected(r.db.ExecContext(ctx, `UPDATE missions
		SET status = 'ACTIVE', next_wake_at = $2, not_before = NULL, notice = `+withoutFailure+`, idle_turns = 0, failed_turns = 0, updated_at = $2
		WHERE id = $1 AND status = 'PAUSED'`, id, r.at(at)))
	return n > 0, err
}

// EndLimitSleep implements MissionRepository.
func (r *SQLMissionRepository) EndLimitSleep(ctx context.Context, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE missions SET not_before = NULL, next_wake_at = $2, updated_at = $2
		WHERE id = $1 AND status = 'ACTIVE' AND failed_turns = 0 AND not_before > $2
		AND (lease_expires_at IS NULL OR lease_expires_at <= $2)`, id, r.at(at))
	return err
}

// Stop implements MissionRepository.
func (r *SQLMissionRepository) Stop(ctx context.Context, id string, at time.Time) (bool, error) {
	n, err := affected(r.db.ExecContext(ctx, `UPDATE missions
		SET status = 'STOPPED', turn_no = turn_no + 1, lease_expires_at = NULL, next_wake_at = NULL, updated_at = $2
		WHERE id = $1 AND status <> 'STOPPED'`, id, r.at(at)))
	return n > 0, err
}

// StoppedOpenTasks implements MissionRepository.
func (r *SQLMissionRepository) StoppedOpenTasks(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT t.id FROM missions m JOIN tasks t ON t.mission_id = m.id
		WHERE m.status = 'STOPPED' AND t.status NOT IN (`+EndedTaskStatusesSQL+`) ORDER BY t.created_at, t.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// MarkNoticeSent implements MissionRepository. It names the text, so a newer
// notice stored meanwhile stays unsent.
func (r *SQLMissionRepository) MarkNoticeSent(ctx context.Context, id, notice string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE missions SET notice_sent_at = $3
		WHERE id = $1 AND notice = $2 AND notice_sent_at IS NULL`, id, notice, r.at(at))
	return err
}

// ListAll implements MissionRepository.
func (r *SQLMissionRepository) ListAll(ctx context.Context) ([]*Mission, error) {
	return r.query(ctx, `ORDER BY created_at DESC, id`)
}

// Usage implements MissionRepository.
func (r *SQLMissionRepository) Usage(ctx context.Context, id string) ([]MissionUsage, error) {
	// A notional row can hold calls a provider did bill (AggregateBySource).
	// UNION, not OR: with OR no index serves both halves, and each mission on
	// a page read the whole ledger (779,404 rows for 96, 2026-12-26).
	rows, err := r.db.QueryContext(ctx, `SELECT COALESCE(task_id, ''),
		COALESCE(SUM(CASE WHEN cost_source = 'notional' THEN COALESCE(provider_cost_usd, 0) ELSE cost_usd END), 0),
		COALESCE(SUM(CASE WHEN cost_source = 'notional' THEN cost_usd - COALESCE(provider_cost_usd, 0) ELSE 0 END), 0)
		FROM task_llm_usage
		WHERE id IN (SELECT id FROM task_llm_usage WHERE session_id = $1
			UNION SELECT u.id FROM tasks t JOIN task_llm_usage u ON u.task_id = t.id WHERE t.mission_id = $1)
		GROUP BY COALESCE(task_id, '')`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionUsage
	for rows.Next() {
		var u MissionUsage
		if err := rows.Scan(&u.TaskID, &u.BilledUSD, &u.NotionalUSD); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// TokensToday implements MissionRepository.
func (r *SQLMissionRepository) TokensToday(ctx context.Context, id string, now time.Time) (int64, error) {
	return missionTokens(ctx, r.db, id, r.at(now.UTC().Truncate(24*time.Hour)))
}

// CheckDailyLimit implements MissionRepository.
func (r *SQLMissionRepository) CheckDailyLimit(ctx context.Context, id string, now time.Time) error {
	return checkMissionDailyLimit(ctx, r.db, id, r.at(now.UTC().Truncate(24*time.Hour)))
}

// missionTokens sums what the ledger holds for the mission since a time:
// fresh input, output and both cache counts. A mission's own turns are
// recorded with the mission's id as the session.
func missionTokens(ctx context.Context, x DBTX, id string, since any) (int64, error) {
	var n int64
	err := x.QueryRowContext(ctx, `SELECT COALESCE(SUM(prompt_tokens + completion_tokens + cache_creation_tokens + cache_read_tokens), 0)
		FROM task_llm_usage WHERE recorded_at >= $2
		  AND (session_id = $1 OR task_id IN (SELECT id FROM tasks WHERE mission_id = $1))`, id, since).Scan(&n)
	return n, err
}

// missionTaskFinal and missionTaskParked are the statuses that make an event.
var missionTaskEvents = map[TaskStatus]bool{
	TaskStatusCompleted: true, TaskStatusFailed: true, TaskStatusCancelled: true, TaskStatusClosed: true,
	TaskStatusAwaitingInput: true, TaskStatusAwaitingApproval: true, TaskStatusAwaitingExternal: true, TaskStatusPaused: true,
}

// MissionTaskMayEmit reports whether a task entering to can be a mission
// event. The drivers read the old row only for such a status.
func MissionTaskMayEmit(to TaskStatus) bool { return missionTaskEvents[to] }

// RecordMissionTaskEvent writes the event of a mission's own task that moved
// to a new status, on x, the transaction of that change. A task further down
// reports to its parent, except a continuation of the mission's own task
// (creation source CHECKPOINT): it is the same work and its parent has ended.
// The hook runs once per change of status, so the instant names the
// occurrence.
func RecordMissionTaskEvent(ctx context.Context, x DBTX, taskID string, from, to TaskStatus, now time.Time, at any) error {
	if from == to || !missionTaskEvents[to] {
		return nil
	}
	var mission string
	err := x.QueryRowContext(ctx, `WITH RECURSIVE line(mission_id, parent_task_id, creation_source) AS (
			SELECT mission_id, parent_task_id, creation_source FROM tasks WHERE id = $1 AND mission_id IS NOT NULL
			UNION ALL
			SELECT p.mission_id, p.parent_task_id, p.creation_source FROM tasks p
			JOIN line l ON p.id = l.parent_task_id WHERE l.creation_source = 'CHECKPOINT')
		SELECT mission_id FROM line WHERE parent_task_id IS NULL AND mission_id IS NOT NULL LIMIT 1`, taskID).Scan(&mission)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return insertMissionEvent(ctx, x, MissionEvent{MissionID: mission, Kind: MissionEventTask, TaskID: taskID, TaskStatus: to,
		Reference: fmt.Sprintf("%s/%s/%d", taskID, to, now.UnixNano())}, at)
}

// InheritMission gives a new task its parent's mission. A fork does not
// inherit: it re-runs old work for the operator's analysis.
func InheritMission(ctx context.Context, x DBTX, task *Task) error {
	if task.MissionID != nil || task.ParentTaskID == nil || task.CreationSource == TaskCreationSourceFork {
		return nil
	}
	var mission sql.NullString
	err := x.QueryRowContext(ctx, `SELECT mission_id FROM tasks WHERE id = $1`, *task.ParentTaskID).Scan(&mission)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the foreign key, or the creator, judges a missing parent
	}
	if err == nil && mission.Valid {
		task.MissionID = &mission.String
	}
	return err
}

// AdmitMissionTask is the one rule for every task that carries a mission's id
// (design 10.5), run on x, the creating transaction, before the insert. The
// UPDATE holds the missions row until the commit; a stop writes the same row,
// so the task exists before the stop looks for open tasks, or is never
// created. A creation by the mission's own turn (task.MissionTurn) also has
// to hold the turn. dayStart is the start of the UTC day.
//
// A task of another project joins only below a task of the same mission: as a
// cross-project call, or as a child of called work (GitHub #1308; design 10.20).
//
// A change of a task's status locks the task first and the missions row second
// (the event's foreign key). That is no deadlock on Postgres: this UPDATE
// changes no key column, so it lets the foreign key's lock pass.
func AdmitMissionTask(ctx context.Context, x DBTX, task *Task, dayStart any) error {
	id := *task.MissionID
	parent := ""
	if task.ParentTaskID != nil {
		parent = *task.ParentTaskID
	}
	elsewhere := `p.project_id = $2`
	if task.CrossProjectCallID != nil {
		elsewhere = `TRUE`
	}
	query := `UPDATE missions SET tasks_created = tasks_created + 1 WHERE id = $1 AND status <> 'STOPPED'
		AND (project_id = $2 OR EXISTS (SELECT 1 FROM tasks p
			WHERE p.id = $3 AND p.mission_id = missions.id AND ` + elsewhere + `))`
	args := []any{id, task.ProjectID, parent}
	refused := ErrMissionStopped
	if task.MissionTurn != 0 {
		query += ` AND turn_no = $4 AND status = 'ACTIVE'`
		args = append(args, task.MissionTurn)
		refused = ErrMissionFenced
	}
	n, err := affected(x.ExecContext(ctx, query, args...))
	if err != nil {
		return err
	}
	if n == 0 {
		return refused
	}
	if task.ParentTaskID == nil {
		var open int
		if err := x.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE mission_id = $1 AND parent_task_id IS NULL
			AND status NOT IN (`+EndedTaskStatusesSQL+`)`, id).Scan(&open); err != nil {
			return err
		}
		limit := MissionMaxOpenTasks
		if task.MissionOpenLimit > 0 {
			limit = min(limit, task.MissionOpenLimit)
		}
		if open >= limit {
			return ErrMissionTaskCap
		}
	}
	return checkMissionDailyLimit(ctx, x, id, dayStart)
}

// MissionFinalTaskStatus reports whether a mission's task in s has ended.
func MissionFinalTaskStatus(s TaskStatus) bool {
	return strings.Contains(EndedTaskStatusesSQL, "'"+string(s)+"'")
}

// checkMissionDailyLimit returns ErrMissionDailyLimit when the mission has
// used its tokens since dayStart.
func checkMissionDailyLimit(ctx context.Context, x DBTX, id string, dayStart any) error {
	var limit int64
	if err := x.QueryRowContext(ctx, `SELECT daily_token_limit FROM missions WHERE id = $1`, id).Scan(&limit); err != nil {
		return err
	}
	used, err := missionTokens(ctx, x, id, dayStart)
	if err != nil {
		return err
	}
	if used >= limit {
		return ErrMissionDailyLimit
	}
	return nil
}

// MissionLeaseCapSQL keeps a queued task of a mission queued while
// MissionMaxRunningTasks tasks of any mission run. It counts what the
// project cap counts, and has the same limit: two schedulers that lease at
// the same instant can each see a free slot.
var MissionLeaseCapSQL = fmt.Sprintf(` AND (tasks.mission_id IS NULL OR (SELECT COUNT(*) FROM tasks mt
	WHERE mt.mission_id IS NOT NULL AND (mt.status IN ('LEASED', 'RUNNING')
	   OR (mt.status = 'QUEUED' AND mt.lease_id IS NOT NULL))) < %d)`, MissionMaxRunningTasks)
