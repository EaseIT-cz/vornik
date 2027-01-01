package postgres

import (
	"context"
	"database/sql"

	"vornik.io/vornik/internal/persistence"
)

// CompanionPushOutbox implements persistence.CompanionPushOutbox — the
// broker write-actions design §7a outbox over a2a_push_configs and
// broker_actions.
type CompanionPushOutbox struct{ db persistence.DBTX }

// NewCompanionPushOutbox builds the outbox.
func NewCompanionPushOutbox(db persistence.DBTX) *CompanionPushOutbox {
	return &CompanionPushOutbox{db: db}
}

// actionFrontStateSQL maps a pushable status to its §6 name; other statuses
// are excluded by the WHERE clause.
const actionFrontStateSQL = `CASE a.status WHEN 'pending' THEN 'pending_approval' ELSE a.status END`

// DueTaskPushes implements persistence.CompanionPushOutbox.
func (o *CompanionPushOutbox) DueTaskPushes(ctx context.Context, limit int) ([]persistence.TaskPushDue, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := o.db.QueryContext(ctx, `
		SELECT task_id, project_id, workflow_id, source, state, pushed_name, checkpoint_id, url, token, pushed_state FROM (
			SELECT c.task_id, t.project_id, COALESCE(t.workflow_id, '') AS workflow_id, t.creation_source::text AS source, c.url, COALESCE(c.token, '') AS token, c.pushed_state, c.created_at,
			       COALESCE(t.open_checkpoint_id, '') AS checkpoint_id,
			       t.status::text IN ('AWAITING_INPUT', 'AWAITING_APPROVAL') AS waiting,
			       CASE t.status::text WHEN 'AWAITING_INPUT' THEN 'input-required'
			                 WHEN 'AWAITING_APPROVAL' THEN 'approval-required'
			                 ELSE t.status::text END AS state,
			       CASE t.status::text WHEN 'AWAITING_INPUT' THEN
			                   CASE WHEN COALESCE(t.open_checkpoint_id, '') = '' THEN 'input-required'
			                        ELSE 'input-required:' || t.open_checkpoint_id END
			                 WHEN 'AWAITING_APPROVAL' THEN 'approval-required'
			                 ELSE t.status::text END AS pushed_name
			FROM a2a_push_configs c JOIN tasks t ON t.id = c.task_id
			WHERE t.creation_source::text IN ('COMPANION', 'SCHEDULED')
			  AND t.status::text IN ('COMPLETED', 'FAILED', 'CANCELLED', 'CLOSED', 'AWAITING_INPUT', 'AWAITING_APPROVAL')
			  -- A finished task is closed later: its end was told already (#1257).
			  AND NOT (t.status::text = 'CLOSED' AND COALESCE(c.pushed_state, '') IN ('COMPLETED', 'FAILED', 'CANCELLED',
			      'abandoned:COMPLETED', 'abandoned:FAILED', 'abandoned:CANCELLED'))
		) d
		WHERE pushed_state IS NULL OR (pushed_state <> pushed_name AND pushed_state <> ('abandoned:' || pushed_name))
		ORDER BY waiting DESC, created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.TaskPushDue
	for rows.Next() {
		var d persistence.TaskPushDue
		var pushed sql.NullString
		if err := rows.Scan(&d.TaskID, &d.ProjectID, &d.WorkflowID, &d.Source, &d.State, &d.PushedName, &d.CheckpointID, &d.URL, &d.Token, &pushed); err != nil {
			return nil, err
		}
		d.PushedState = pushNullToPtr(pushed)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ClearResumedSteeringPushes implements persistence.CompanionPushOutbox
// (#1114 part 1, step 1b).
func (o *CompanionPushOutbox) ClearResumedSteeringPushes(ctx context.Context) (int64, error) {
	res, err := o.db.ExecContext(ctx, `
		UPDATE a2a_push_configs SET pushed_state = NULL
		WHERE (pushed_state IN ('approval-required', 'input-required', 'abandoned:approval-required', 'abandoned:input-required')
		       OR pushed_state LIKE 'input-required:%' OR pushed_state LIKE 'abandoned:input-required:%')
		  AND task_id IN (SELECT id FROM tasks WHERE creation_source::text IN ('COMPANION', 'SCHEDULED')
		      AND status::text NOT IN ('COMPLETED', 'FAILED', 'CANCELLED', 'CLOSED', 'AWAITING_INPUT', 'AWAITING_APPROVAL'))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// MarkTaskPushed implements persistence.CompanionPushOutbox.
func (o *CompanionPushOutbox) MarkTaskPushed(ctx context.Context, taskID string, prev *string, state string) (bool, error) {
	return casPushedPG(ctx, o.db, `UPDATE a2a_push_configs SET pushed_state = $1 WHERE task_id = $2 AND pushed_state IS NOT DISTINCT FROM $3`, state, taskID, prev)
}

// DueActionPushes implements persistence.CompanionPushOutbox.
func (o *CompanionPushOutbox) DueActionPushes(ctx context.Context, limit int) ([]persistence.ActionPushDue, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := o.db.QueryContext(ctx, `
		SELECT a.task_id, a.project_id, a.action_id, a.action_kind, `+actionFrontStateSQL+`,
		       COALESCE(c.url, ''), COALESCE(c.token, ''), a.pushed_state
		FROM broker_actions a
		JOIN tasks t ON t.id = a.task_id
		LEFT JOIN a2a_push_configs c ON c.task_id = a.task_id
		WHERE t.creation_source::text IN ('COMPANION', 'SCHEDULED')
		  AND a.status IN ('pending', 'approved', 'rejected', 'expired', 'executed', 'failed', 'unknown')
		  AND (a.pushed_state IS NULL OR (a.pushed_state <> `+actionFrontStateSQL+` AND a.pushed_state <> ('abandoned:' || `+actionFrontStateSQL+`)))
		ORDER BY a.created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.ActionPushDue
	for rows.Next() {
		var d persistence.ActionPushDue
		var pushed sql.NullString
		if err := rows.Scan(&d.TaskID, &d.ProjectID, &d.ActionID, &d.Action, &d.State, &d.URL, &d.Token, &pushed); err != nil {
			return nil, err
		}
		d.PushedState = pushNullToPtr(pushed)
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkActionPushed implements persistence.CompanionPushOutbox.
func (o *CompanionPushOutbox) MarkActionPushed(ctx context.Context, actionID string, prev *string, state string) (bool, error) {
	return casPushedPG(ctx, o.db, `UPDATE broker_actions SET pushed_state = $1 WHERE action_id = $2 AND pushed_state IS NOT DISTINCT FROM $3`, state, actionID, prev)
}

// casPushed runs the compare-and-set; IS NOT DISTINCT FROM matches NULL to NULL.
func casPushedPG(ctx context.Context, db persistence.DBTX, query, state, id string, prev *string) (bool, error) {
	var p any
	if prev != nil {
		p = *prev
	}
	res, err := db.ExecContext(ctx, query, state, id, p)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func pushNullToPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

// abandonedPushesSQL lists both kinds of abandoned push (GitHub #1149).
const abandonedPushesSQL = `
	SELECT task_id, '' AS action_id, pushed_state, url FROM a2a_push_configs
	WHERE pushed_state LIKE 'abandoned:%'
	UNION ALL
	SELECT a.task_id, a.action_id, a.pushed_state, COALESCE(c.url, '') FROM broker_actions a
	LEFT JOIN a2a_push_configs c ON c.task_id = a.task_id
	WHERE a.pushed_state LIKE 'abandoned:%'`

// AbandonedPushes implements persistence.AbandonedPushLister (GitHub #1149).
// The window count gives the total in the same read, so each table is
// scanned once per doctor run (GitHub #1175 C4-F7).
func (o *CompanionPushOutbox) AbandonedPushes(ctx context.Context, limit int) ([]persistence.AbandonedPush, int, error) {
	if limit <= 0 { // no row would carry the total
		limit = 100
	}
	rows, err := o.db.QueryContext(ctx, `
		SELECT task_id, action_id, pushed_state, url, COUNT(*) OVER ()
		FROM (`+abandonedPushesSQL+`) x ORDER BY task_id, action_id LIMIT $1`, limit)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.AbandonedPush
	var total int
	for rows.Next() {
		var a persistence.AbandonedPush
		if err := rows.Scan(&a.TaskID, &a.ActionID, &a.Name, &a.URL, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// ClearSteeringPush implements persistence.CompanionPushOutbox (GitHub #1150
// B3-F4).
func (o *CompanionPushOutbox) ClearSteeringPush(ctx context.Context, taskID string) error {
	_, err := o.db.ExecContext(ctx, `
		UPDATE a2a_push_configs SET pushed_state = NULL
		WHERE task_id = $1
		  AND (pushed_state IN ('approval-required', 'input-required', 'abandoned:approval-required', 'abandoned:input-required')
		       OR pushed_state LIKE 'input-required:%' OR pushed_state LIKE 'abandoned:input-required:%')`, taskID)
	return err
}
