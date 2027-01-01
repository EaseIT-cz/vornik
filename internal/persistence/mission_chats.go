package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Chats that talk to a mission (GitHub #1378; LLD
// 2026-12-23-missions-design.md, 10.30).

// MissionChat binds one chat to a mission: what is typed there goes to it.
type MissionChat struct {
	Channel, SessionID string
	MissionID          string
	// BoundBy is the account that chose the mission.
	BoundBy   string
	CreatedAt time.Time
}

// MissionChatMessage is one message a mission sent to a chat. A reply to it
// goes to that mission.
type MissionChatMessage struct {
	// Chat is the session without its thread: a thread below the message is
	// another session of the same chat.
	Channel, Chat, MessageID string
	MissionID                string
	// Question is the mark of the question it asked, "" for none.
	Question  string
	CreatedAt time.Time
}

// MissionChatReply is one text a person sent from a chat, and the answer the
// mission owes to that chat.
type MissionChatReply struct {
	ID                 int64
	MissionID          string
	Reference          string // of the operator event it made
	Channel, SessionID string
	// Speaker is who wrote it, as the channel names them; Author is their account.
	Speaker, Author string
	// Told: the person knows why the answer takes a while.
	Told bool
	// ReadySeq is the last message of the turn that read the text; nil while
	// no turn has ended with it.
	ReadySeq  *int64
	CreatedAt time.Time
}

// BindChat implements MissionRepository.
func (r *SQLMissionRepository) BindChat(ctx context.Context, c MissionChat) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO mission_chats (channel, session_id, mission_id, bound_by, created_at)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (channel, session_id)
		DO UPDATE SET mission_id = excluded.mission_id, bound_by = excluded.bound_by, created_at = excluded.created_at`,
		c.Channel, c.SessionID, c.MissionID, c.BoundBy, r.at(c.CreatedAt))
	return err
}

// UnbindChat implements MissionRepository.
func (r *SQLMissionRepository) UnbindChat(ctx context.Context, channel, sessionID string) (bool, error) {
	n, err := affected(r.db.ExecContext(ctx, `DELETE FROM mission_chats WHERE channel = $1 AND session_id = $2`, channel, sessionID))
	return n > 0, err
}

// BoundChat implements MissionRepository.
func (r *SQLMissionRepository) BoundChat(ctx context.Context, channel, sessionID string) (*MissionChat, error) {
	c := MissionChat{Channel: channel, SessionID: sessionID}
	var at missionTime
	err := r.db.QueryRowContext(ctx, `SELECT mission_id, bound_by, created_at FROM mission_chats
		WHERE channel = $1 AND session_id = $2`, channel, sessionID).Scan(&c.MissionID, &c.BoundBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = at.value()
	return &c, nil
}

// RememberChatMessage implements MissionRepository.
func (r *SQLMissionRepository) RememberChatMessage(ctx context.Context, m MissionChatMessage) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO mission_chat_messages (channel, chat, message_id, mission_id, question, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (channel, chat, message_id) DO NOTHING`,
		m.Channel, m.Chat, m.MessageID, m.MissionID, m.Question, r.at(m.CreatedAt))
	return err
}

// ChatMessage implements MissionRepository.
func (r *SQLMissionRepository) ChatMessage(ctx context.Context, channel, chat, messageID string) (*MissionChatMessage, error) {
	m := MissionChatMessage{Channel: channel, Chat: chat, MessageID: messageID}
	var at missionTime
	err := r.db.QueryRowContext(ctx, `SELECT mission_id, question, created_at FROM mission_chat_messages
		WHERE channel = $1 AND chat = $2 AND message_id = $3`, channel, chat, messageID).Scan(&m.MissionID, &m.Question, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.CreatedAt = at.value()
	return &m, nil
}

// QuestionShown implements MissionRepository.
func (r *SQLMissionRepository) QuestionShown(ctx context.Context, missionID, channel, chat, question string, since time.Time) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mission_chat_messages
		WHERE mission_id = $1 AND channel = $2 AND chat = $3 AND question = $4 AND created_at >= $5`, missionID, channel, chat, question, r.at(since)).Scan(&n)
	return n > 0, err
}

// AddChatMessage implements MissionRepository.
func (r *SQLMissionRepository) AddChatMessage(ctx context.Context, text string, from MissionChatReply) (added bool, err error) {
	err = RunInTx(ctx, r.db, func(x DBTX) error {
		at := r.at(from.CreatedAt)
		if err := holdForOperator(ctx, x, from.MissionID, at); err != nil {
			return err
		}
		n, err := affected(x.ExecContext(ctx, `INSERT INTO mission_chat_replies (mission_id, reference, channel, session_id, speaker, author, told, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (mission_id, reference) DO NOTHING`,
			from.MissionID, from.Reference, from.Channel, from.SessionID, from.Speaker, from.Author, from.Told, at))
		if err != nil || n == 0 {
			return err
		}
		added = true
		return insertMissionEvent(ctx, x, MissionEvent{MissionID: from.MissionID, Kind: MissionEventOperator,
			Reference: from.Reference, Text: text}, at)
	})
	return added && err == nil, err
}

// settleChatReplies marks the replies a finished turn has answered: those whose
// text a turn has read. The end of a turn that failed or fell asleep at a limit
// does not call it, because the answer is still to come.
func settleChatReplies(ctx context.Context, x DBTX, missionID string) error {
	_, err := x.ExecContext(ctx, `UPDATE mission_chat_replies
		SET ready_seq = (SELECT COALESCE(MAX(seq), 0) FROM mission_messages WHERE mission_id = $1)
		WHERE mission_id = $1 AND ready_seq IS NULL AND reference IN (SELECT reference FROM mission_events
			WHERE mission_id = $1 AND kind = 'operator' AND consumed_turn IS NOT NULL)`, missionID)
	return err
}

// OpenChatReplies implements MissionRepository.
func (r *SQLMissionRepository) OpenChatReplies(ctx context.Context, since time.Time) ([]MissionChatReply, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT c.id, c.mission_id, c.reference, c.channel, c.session_id, c.speaker, c.author, c.told, c.ready_seq, c.created_at
		FROM mission_chat_replies c JOIN missions m ON m.id = c.mission_id
		LEFT JOIN mission_messages e ON e.mission_id = c.mission_id AND e.seq = c.ready_seq
		WHERE c.delivered_at IS NULL AND m.status <> 'STOPPED'
		  AND (e.created_at >= $1 OR (c.ready_seq IS NULL AND NOT c.told AND c.created_at >= $1))
		ORDER BY c.id`, r.at(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MissionChatReply
	for rows.Next() {
		var c MissionChatReply
		var ready sql.NullInt64
		var at missionTime
		if err := rows.Scan(&c.ID, &c.MissionID, &c.Reference, &c.Channel, &c.SessionID, &c.Speaker, &c.Author, &c.Told, &ready, &at); err != nil {
			return nil, err
		}
		if ready.Valid {
			c.ReadySeq = &ready.Int64
		}
		c.CreatedAt = at.value()
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkChatRepliesDelivered implements MissionRepository.
func (r *SQLMissionRepository) MarkChatRepliesDelivered(ctx context.Context, ids []int64, at time.Time) error {
	return RunInTx(ctx, r.db, func(x DBTX) error {
		for _, id := range ids {
			if _, err := x.ExecContext(ctx, `UPDATE mission_chat_replies SET delivered_at = $2 WHERE id = $1`, id, r.at(at)); err != nil {
				return err
			}
		}
		return nil
	})
}

// MarkChatReplyTold implements MissionRepository.
func (r *SQLMissionRepository) MarkChatReplyTold(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE mission_chat_replies SET told = TRUE WHERE id = $1`, id)
	return err
}
