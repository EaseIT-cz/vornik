package retention

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/graphsweep"
	"vornik.io/vornik/internal/persistence"
)

// What a person under an active Art 18 restriction asked to keep, no step
// deletes by age (GitHub #1474). Each predicate below is true for a row that may
// go. While no restriction is in force, a statement asks for that once and
// evaluates nothing else.
//
// see LLD § https://docs.vornik.io "Amendment, 2026-12-26: the sweep keeps what a restriction covers"
var (
	// A question stays with a restricted answer to it: the answer's parent_id
	// would refuse the delete, and with it the whole statement.
	messageNotRestricted = persistence.LinkedRowNotRestrictedSQL(persistence.TextTableTaskMessages, "tm.id") + `
		AND NOT EXISTS (SELECT 1 FROM task_messages ans WHERE ans.task_id = tm.task_id AND ans.parent_id = tm.id AND NOT (` +
		persistence.LinkedRowNotRestrictedSQL(persistence.TextTableTaskMessages, "ans.id") + `))`
	artifactNotRestricted = persistence.LinkedRowNotRestrictedSQL(persistence.LinkedTableArtifacts, "id")
	turnNotRestricted     = persistence.LinkedRowNotRestrictedSQL(persistence.TextTableChatAuditLog, "id")
	chunkNotRestricted    = persistence.ChunkNotRestrictedSQL("id")

	// Also without a restriction a question stays until its answer is due, for the
	// same foreign key: with the window's end ($2) between the two, PostgreSQL
	// refused the statement (2026-12-26).
	messageFree = `NOT EXISTS (SELECT 1 FROM task_messages ans WHERE ans.parent_id = tm.id AND ans.created_at >= $2) AND ` +
		persistence.UnlessRestrictedSQL(messageNotRestricted)

	artifactFree = persistence.UnlessRestrictedSQL(artifactNotRestricted)
	chatTurnFree = persistence.UnlessRestrictedSQL(turnNotRestricted)
	chunkFree    = persistence.UnlessRestrictedSQL(chunkNotRestricted)
)

// executionNotRestricted: deleting a run deletes its artifact rows.
func executionNotRestricted(alias string) string {
	return `NOT EXISTS (SELECT 1 FROM artifacts ra WHERE ra.execution_id = ` + alias + `.id AND NOT (` +
		persistence.LinkedRowNotRestrictedSQL(persistence.LinkedTableArtifacts, "ra.id") + `))`
}

// taskNotRestricted: deleting a task deletes its messages and its runs.
func taskNotRestricted(alias string) string {
	return `NOT EXISTS (SELECT 1 FROM task_messages rm WHERE rm.task_id = ` + alias + `.id AND NOT (` +
		persistence.LinkedRowNotRestrictedSQL(persistence.TextTableTaskMessages, "rm.id") + `))
		AND NOT EXISTS (SELECT 1 FROM executions re WHERE re.task_id = ` + alias + `.id AND NOT (` + executionNotRestricted("re") + `))`
}

func executionFree(alias string) string {
	return persistence.UnlessRestrictedSQL(executionNotRestricted(alias))
}

func taskFree(alias string) string { return persistence.UnlessRestrictedSQL(taskNotRestricted(alias)) }

// countRestricted counts, by table, the rows of the project that are due and stay
// because of a restriction. Nil when there are none.
func (s *Sweeper) countRestricted(ctx context.Context, p Policy, now time.Time) (map[string]int, error) {
	if inForce, err := s.anyRestriction(ctx); err != nil || !inForce {
		return nil, err
	}
	before := func(days int) any { return s.bindTime(now.AddDate(0, 0, -days)) }
	const taskDue = `t.project_id = $1 AND t.updated_at < $2 AND t.status IN (` + persistence.EndedTaskStatusesSQL + `)`
	type count struct {
		table, query string
		args         []any
	}
	counts := []count{
		{"tasks", `SELECT COUNT(*) FROM tasks t WHERE ` + taskDue + ` AND NOT (` + taskNotRestricted("t") + `)`, []any{before(p.TasksDays)}},
		{"executions", `SELECT COUNT(*) FROM executions e WHERE e.project_id = $1 AND e.created_at < $2 AND e.status IN (` + endedExecutionsSQL + `)
			AND NOT (` + executionNotRestricted("e") + `)`, []any{before(p.ExecutionsDays)}},
		{"artifacts", `SELECT COUNT(*) FROM artifacts WHERE NOT (` + artifactNotRestricted + `) AND ((project_id = $1 AND created_at < $2)
			OR execution_id IN (SELECT e.id FROM executions e WHERE e.project_id = $1 AND e.created_at < $3 AND e.status IN (` + endedExecutionsSQL + `))
			OR execution_id IN (SELECT e.id FROM executions e JOIN tasks t ON t.id = e.task_id
				WHERE t.project_id = $1 AND t.updated_at < $4 AND t.status IN (` + persistence.EndedTaskStatusesSQL + `)))`,
			[]any{before(p.ArtifactsDays), before(p.ExecutionsDays), before(p.TasksDays)}},
		{"chat_audit_log", `SELECT COUNT(*) FROM chat_audit_log WHERE project_id = $1 AND ts < $2 AND` + chatAuditLiveTaskWhere +
			` AND NOT (` + turnNotRestricted + `)`, []any{before(p.ChatAuditDays)}},
	}
	// A message goes with its task, or by the window when one is set.
	messageDue, messageArgs := taskDue, []any{before(p.TasksDays)}
	if p.TaskMessagesDays > 0 {
		messageDue = `(` + taskDue + ` OR (t.project_id = $1 AND tm.created_at < $3))`
		messageArgs = append(messageArgs, before(p.TaskMessagesDays))
	}
	counts = append(counts, count{"task_messages", `SELECT COUNT(*) FROM task_messages tm JOIN tasks t ON t.id = tm.task_id
		WHERE ` + messageDue + ` AND NOT (` + messageNotRestricted + `)`, messageArgs})
	if !p.MemoryRequireApproval {
		due, args := `expires_at < $2`, []any{s.bindTime(now)}
		if p.MemoryChunksDays > 0 {
			due += ` OR created_at < $3`
			args = append(args, before(p.MemoryChunksDays))
		}
		counts = append(counts, count{"project_memory_chunks",
			`SELECT COUNT(*) FROM project_memory_chunks WHERE project_id = $1 AND (` + due + `) AND NOT (` + chunkNotRestricted + `)`, args})
	}
	if !s.sqlite && p.GraphQuarantineDays >= 0 { // SQLite parks no graph row
		counts = append(counts, count{"knowledge_entities", `SELECT COUNT(*) FROM knowledge_entities ke WHERE ke.project_id = $1
			AND ke.lifecycle_state = 'quarantined' AND ke.quarantined_at < $2 AND NOT (` + graphsweep.StillEvidenced + `)
			AND NOT ` + graphsweep.EntityFree, []any{before(p.EffectiveGraphQuarantineDays())}})
	}
	var out map[string]int
	for _, c := range counts {
		var n int
		if err := s.db.QueryRowContext(ctx, c.query, append([]any{p.ProjectID}, c.args...)...).Scan(&n); err != nil {
			return out, fmt.Errorf("count %s kept under a restriction: %w", c.table, err)
		}
		if n > 0 {
			if out == nil {
				out = map[string]int{}
			}
			out[c.table] = n
		}
	}
	return out, nil
}

func (s *Sweeper) anyRestriction(ctx context.Context) (inForce bool, err error) {
	if err := s.db.QueryRowContext(ctx, `SELECT `+persistence.AnyRestrictionSQL).Scan(&inForce); err != nil {
		return false, fmt.Errorf("look for a restriction: %w", err)
	}
	return inForce, nil
}

// countRestrictedWebChats counts the web chats that are due and stay.
func (s *Sweeper) countRestrictedWebChats(ctx context.Context, threshold time.Time) (int, error) {
	if inForce, err := s.anyRestriction(ctx); err != nil || !inForce {
		return 0, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_sessions WHERE kind = 'webchat' AND updated_at < $1
		AND NOT (`+webChatNotRestricted+`)`, s.bindTime(threshold)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count web chats kept under a restriction: %w", err)
	}
	return n, nil
}

// unlinkDeletedMessages deletes the data-subject links to task messages that no
// longer exist. No foreign key ties a link to its row.
func (s *Sweeper) unlinkDeletedMessages(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM data_subject_links WHERE table_name = 'task_messages'
		AND NOT EXISTS (SELECT 1 FROM task_messages m WHERE m.id = data_subject_links.row_id)`); err != nil {
		return fmt.Errorf("delete links to deleted messages: %w", err)
	}
	return nil
}
