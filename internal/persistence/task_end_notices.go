package persistence

import "context"

// TaskEndNoticeRepository records that the end of a task was told to the chat
// or the webhook that waits for it (GitHub #1520; 05-scheduler.md).
type TaskEndNoticeRepository interface {
	// MarkTold records it for a task that has a chat or a webhook, and does
	// nothing for any other.
	MarkTold(ctx context.Context, taskID string) error
	// Untold lists the ended tasks with a chat or a webhook whose end nobody
	// told, or that ended again after a retry. A task with a parent is not
	// listed: the notice of its parent speaks for it.
	Untold(ctx context.Context) ([]string, error)
	// RetriedSinceTold says that the task was retried after its end was told,
	// so its next end is news.
	RetriedSinceTold(ctx context.Context, taskID string) (bool, error)
}

// SQLTaskEndNotices implements TaskEndNoticeRepository on both drivers.
type SQLTaskEndNotices struct{ db DBTX }

var _ TaskEndNoticeRepository = (*SQLTaskEndNotices)(nil)

// NewTaskEndNotices works on both drivers.
func NewTaskEndNotices(db DBTX) *SQLTaskEndNotices { return &SQLTaskEndNotices{db: db} }

// taskEndIsAwaited: a chat asked for the task, or a webhook waits for it.
const taskEndIsAwaited = `(t.chat_turn_id <> '' OR t.id IN (SELECT task_id FROM a2a_push_configs))`

const taskHasEnded = `t.status IN ('COMPLETED', 'FAILED', 'CANCELLED', 'CLOSED')`

// TaskEndNoticesBackfill counts every end before the table existed as told, so
// that an update repeats none.
const TaskEndNoticesBackfill = `INSERT INTO task_end_notices (task_id, told_end)
	SELECT t.id, t.updated_at FROM tasks t WHERE ` + taskHasEnded

// MarkTold implements TaskEndNoticeRepository. told_end is a time of the task's
// own row, so Untold compares two values that one writer formatted.
func (r *SQLTaskEndNotices) MarkTold(ctx context.Context, taskID string) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO task_end_notices (task_id, told_end)
		SELECT t.id, t.updated_at FROM tasks t WHERE t.id = $1 AND `+taskEndIsAwaited+`
		ON CONFLICT (task_id) DO UPDATE SET told_end = excluded.told_end`, taskID)
	return err
}

// RetriedSinceTold implements TaskEndNoticeRepository.
func (r *SQLTaskEndNotices) RetriedSinceTold(ctx context.Context, taskID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks t JOIN task_end_notices n ON n.task_id = t.id
		WHERE t.id = $1 AND n.told_end < t.retry_requested_at`, taskID).Scan(&n)
	return n > 0, err
}

// Untold implements TaskEndNoticeRepository.
func (r *SQLTaskEndNotices) Untold(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT t.id FROM tasks t LEFT JOIN task_end_notices n ON n.task_id = t.id
		WHERE t.parent_task_id IS NULL AND `+taskHasEnded+` AND `+taskEndIsAwaited+`
		AND (n.task_id IS NULL OR n.told_end < t.retry_requested_at) ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
