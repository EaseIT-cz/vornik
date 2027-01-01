package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// WriteJudgments stores what mode `judge` needs (GitHub #1288; taint-lineage
// design 18): each different outside text a task was given, and each decision.
// In mode `enforce` it stores the hash of each text (GitHub #1292).
type WriteJudgments struct{ db DBTX }

// NewWriteJudgments works on both drivers.
func NewWriteJudgments(db DBTX) *WriteJudgments { return &WriteJudgments{db: db} }

// OutsideText is one answer of a source. The same source with another answer is
// another row.
type OutsideText struct {
	TaskID string
	Source string // "<tool> <reference>"
	Body   string
	Cut    bool // Body is not the whole answer
	// Digest is Hash of the whole answer. It is set on a row that was read, and
	// before Body is shortened.
	Digest string
}

// Hash names the source and its whole text.
func (t OutsideText) Hash() string {
	if t.Digest != "" {
		return t.Digest
	}
	source := CleanText(t.Source)
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s%t%s", len(source), source, t.Cut, CleanText(t.Body)))
	return hex.EncodeToString(sum[:])
}

// WithoutBody keeps the hash alone, which is all that mode enforce stores
// (GitHub #1292; design 19.3).
func (t OutsideText) WithoutBody() OutsideText {
	t.Digest, t.Body, t.Cut = t.Hash(), "", true
	return t
}

// AddText stores one answer. An answer the task already has is not an error.
func (r *WriteJudgments) AddText(ctx context.Context, t OutsideText) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO task_outside_texts (task_id, text_hash, source, body, is_cut)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (task_id, text_hash) DO NOTHING`,
		t.TaskID, t.Hash(), CleanText(t.Source), CleanText(t.Body), t.Cut)
	return err
}

// Texts returns every stored answer of the tasks, in a fixed order.
func (r *WriteJudgments) Texts(ctx context.Context, taskIDs []string) ([]OutsideText, error) {
	return r.ofTasks(ctx, "body", taskIDs)
}

// TextHashes is Texts without the bodies.
func (r *WriteJudgments) TextHashes(ctx context.Context, taskIDs []string) ([]OutsideText, error) {
	return r.ofTasks(ctx, "''", taskIDs)
}

func (r *WriteJudgments) ofTasks(ctx context.Context, body string, taskIDs []string) ([]OutsideText, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	in, args := idMarks(taskIDs)
	return r.texts(ctx, body, `task_id IN (`+in+`)`, args...)
}

// MissionTexts returns every stored answer of the mission's tasks.
func (r *WriteJudgments) MissionTexts(ctx context.Context, missionID string) ([]OutsideText, error) {
	return r.texts(ctx, "body", `task_id IN (SELECT id FROM tasks WHERE mission_id = $1)`, missionID)
}

// TextsBelow returns the answers that tasks below these were given, once one of
// these has taken over sources (GitHub #1311; taint-lineage design 20.3). A
// mission's tasks are left out: MissionTexts has theirs.
func (r *WriteJudgments) TextsBelow(ctx context.Context, taskIDs []string) ([]OutsideText, error) {
	return r.below(ctx, "body", taskIDs)
}

// TextHashesBelow is TextsBelow without the bodies.
func (r *WriteJudgments) TextHashesBelow(ctx context.Context, taskIDs []string) ([]OutsideText, error) {
	return r.below(ctx, "''", taskIDs)
}

func (r *WriteJudgments) below(ctx context.Context, body string, taskIDs []string) ([]OutsideText, error) {
	if len(taskIDs) == 0 {
		return nil, nil
	}
	in, args := idMarks(taskIDs)
	return r.texts(ctx, body, `task_id IN (WITH RECURSIVE below(id) AS (
			SELECT id FROM tasks WHERE parent_task_id IN (`+in+`) AND mission_id IS NULL
				AND EXISTS (SELECT 1 FROM task_inherited_sources WHERE task_id IN (`+in+`))
			UNION SELECT c.id FROM tasks c JOIN below b ON c.parent_task_id = b.id)
		SELECT id FROM below)`, args...)
}

// idMarks is "$1, $2, ..." and its arguments.
func idMarks(ids []string) (string, []any) {
	marks, args := make([]string, len(ids)), make([]any, len(ids))
	for i, id := range ids {
		marks[i], args[i] = fmt.Sprintf("$%d", i+1), id
	}
	return strings.Join(marks, ", "), args
}

func (r *WriteJudgments) texts(ctx context.Context, body, where string, args ...any) ([]OutsideText, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT task_id, source, `+body+`, is_cut, text_hash FROM task_outside_texts
		WHERE `+where+` ORDER BY task_id, text_hash`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutsideText
	for rows.Next() {
		var t OutsideText
		if err := rows.Scan(&t.TaskID, &t.Source, &t.Body, &t.Cut, &t.Digest); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// WriteDecision is the judge's answer about one action. Answer stays empty when
// the call never ended.
type WriteDecision struct {
	ID        string
	ProjectID string
	TaskID    string
	MissionID string
	Surface   string // forge | query_api | mcp
	// ActionHash and TextsHash say what was judged: the whole action, and every
	// outside text shown with it.
	ActionHash string
	TextsHash  string
	Action     string // for the operator: redacted and shortened
	Answer     string // allow | deny | unsure
	Cause      string
	Reason     string
	Model      string
	Tokens     int64
	CreatedAt  time.Time
}

const writeDecisionColumns = `id, project_id, task_id, mission_id, surface, action_hash, texts_hash, action,
	answer, cause, reason, model, tokens, created_at`

// decisionTime sorts as text in SQLite, and Postgres reads it as a time.
const decisionTime = "2006-01-02T15:04:05.000000Z07:00"

// Begin stores a decision before the judge is asked.
func (r *WriteJudgments) Begin(ctx context.Context, d WriteDecision) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO write_decisions (`+writeDecisionColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		d.ID, d.ProjectID, d.TaskID, d.MissionID, d.Surface, d.ActionHash, d.TextsHash, CleanText(d.Action),
		d.Answer, d.Cause, CleanText(d.Reason), d.Model, d.Tokens, d.CreatedAt.UTC().Format(decisionTime))
	return err
}

// Finish stores the answer of a decision that Begin stored.
func (r *WriteJudgments) Finish(ctx context.Context, d WriteDecision) error {
	res, err := r.db.ExecContext(ctx, `UPDATE write_decisions SET answer = $2, cause = $3, reason = $4, model = $5, tokens = $6
		WHERE id = $1`, d.ID, d.Answer, d.Cause, CleanText(d.Reason), d.Model, d.Tokens)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ForTask returns the task's decisions, oldest first.
func (r *WriteJudgments) ForTask(ctx context.Context, taskID string) ([]WriteDecision, error) {
	return r.decisions(ctx, `WHERE task_id = $1 ORDER BY created_at, id`, taskID)
}

// ForMission returns the mission's last decisions, newest first.
func (r *WriteJudgments) ForMission(ctx context.Context, missionID string, limit int) ([]WriteDecision, error) {
	return r.decisions(ctx, `WHERE mission_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`, missionID, limit)
}

func (r *WriteJudgments) decisions(ctx context.Context, where string, args ...any) ([]WriteDecision, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+writeDecisionColumns+` FROM write_decisions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WriteDecision
	for rows.Next() {
		var d WriteDecision
		var at missionTime
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.TaskID, &d.MissionID, &d.Surface, &d.ActionHash, &d.TextsHash, &d.Action,
			&d.Answer, &d.Cause, &d.Reason, &d.Model, &d.Tokens, &at); err != nil {
			return nil, err
		}
		d.CreatedAt = at.value()
		out = append(out, d)
	}
	return out, rows.Err()
}
