package persistence

import (
	"context"
	"database/sql"
	"errors"
)

// TaskChatMessage is one message about a task that left for a chat, so that a
// reply to it is known to be about that task, also after a restart (GitHub
// #1382; task-lifecycle-conversational-design.md section 20). It holds no text.
type TaskChatMessage struct {
	// Chat is the session without its thread; a message id is unique in it.
	Channel, Chat, MessageID string
	// Thread is the thread the message was posted into, "" for none.
	Thread string
	TaskID string
	// CheckpointID is the question it asked, "" for none.
	CheckpointID string
	// ToTask: the message asks something. On a channel with a reply gesture, a
	// reply answers the task's question while one is open.
	ToTask bool
}

// TaskChatMessageRepository stores the messages about tasks. A miss is
// ErrNotFound.
type TaskChatMessageRepository interface {
	Remember(ctx context.Context, m TaskChatMessage) error
	Get(ctx context.Context, channel, chat, messageID string) (*TaskChatMessage, error)
	// LastInThread is the newest message about a task in one thread.
	LastInThread(ctx context.Context, channel, chat, thread string) (*TaskChatMessage, error)
}

// SQLTaskChatMessages implements TaskChatMessageRepository on both drivers.
type SQLTaskChatMessages struct{ db DBTX }

var _ TaskChatMessageRepository = (*SQLTaskChatMessages)(nil)

// NewTaskChatMessages works on both drivers.
func NewTaskChatMessages(db DBTX) *SQLTaskChatMessages { return &SQLTaskChatMessages{db: db} }

const taskChatMessageSelect = `SELECT channel, chat, message_id, thread, task_id, checkpoint_id, to_task FROM task_chat_messages `

// Remember implements TaskChatMessageRepository. A message sent twice keeps
// the newer row.
func (r *SQLTaskChatMessages) Remember(ctx context.Context, m TaskChatMessage) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO task_chat_messages (channel, chat, message_id, thread, task_id, checkpoint_id, to_task, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, CURRENT_TIMESTAMP) ON CONFLICT (channel, chat, message_id)
		DO UPDATE SET thread = excluded.thread, task_id = excluded.task_id, checkpoint_id = excluded.checkpoint_id,
			to_task = excluded.to_task, created_at = excluded.created_at`,
		m.Channel, m.Chat, m.MessageID, m.Thread, m.TaskID, m.CheckpointID, m.ToTask)
	return err
}

// Get implements TaskChatMessageRepository.
func (r *SQLTaskChatMessages) Get(ctx context.Context, channel, chat, messageID string) (*TaskChatMessage, error) {
	return scanTaskChatMessage(r.db.QueryRowContext(ctx, taskChatMessageSelect+
		`WHERE channel = $1 AND chat = $2 AND message_id = $3`, channel, chat, messageID))
}

// LastInThread implements TaskChatMessageRepository. Only Slack has threads
// here, and its message ids are timestamps of one length, so the greatest id is
// the newest message.
func (r *SQLTaskChatMessages) LastInThread(ctx context.Context, channel, chat, thread string) (*TaskChatMessage, error) {
	return scanTaskChatMessage(r.db.QueryRowContext(ctx, taskChatMessageSelect+
		`WHERE channel = $1 AND chat = $2 AND thread = $3 AND thread <> '' ORDER BY message_id DESC LIMIT 1`, channel, chat, thread))
}

func scanTaskChatMessage(row *sql.Row) (*TaskChatMessage, error) {
	var m TaskChatMessage
	err := row.Scan(&m.Channel, &m.Chat, &m.MessageID, &m.Thread, &m.TaskID, &m.CheckpointID, &m.ToTask)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}
