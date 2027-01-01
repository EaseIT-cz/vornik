package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/persistence"
)

// The companion event write sites on Postgres (GitHub #1115, design
// 2026-12-16-companion-event-subscriptions-design.md, amendment section C,
// "As built (stage 2b)"). Each site writes its events on the change's own
// transaction, as the transaction's last statements, so the change and its
// events commit together; Record takes the event lock there, so nothing
// runs after it while other event writers wait (section B). A task's old
// row is read FOR UPDATE, so no other writer moves it between that read and
// the update.

// recordEvents writes evs on x, the change's transaction.
func recordEvents(ctx context.Context, x DBTX, evs ...persistence.CompanionEvent) error {
	repo := &CompanionEventRepository{db: x}
	for _, ev := range evs {
		if _, _, err := companionevents.Record(ctx, repo, x, ev); err != nil {
			return err
		}
	}
	return nil
}

// changedAction is one broker_actions row an UPDATE … RETURNING changed.
type changedAction struct{ id, project string }

// updateActions runs query, an UPDATE of broker_actions that ends with
// RETURNING action_id, project_id, and returns the rows it changed.
func updateActions(ctx context.Context, x DBTX, query string, args ...any) ([]changedAction, error) {
	rows, err := x.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []changedAction
	for rows.Next() {
		var c changedAction
		if err := rows.Scan(&c.id, &c.project); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// recordActionEvents writes the action event of each changed row entering
// status (section C.2); a status that writes none writes nothing.
func recordActionEvents(ctx context.Context, x DBTX, status string, changed []changedAction) error {
	for _, c := range changed {
		ev, ok := companionevents.ActionEvent(c.project, c.id, status)
		if !ok {
			continue
		}
		if err := recordEvents(ctx, x, ev); err != nil {
			return err
		}
	}
	return nil
}

// taskBefore is the part of a task row its transition events need.
type taskBefore struct {
	status  persistence.TaskStatus
	source  persistence.TaskCreationSource
	project string
	mission bool // the task carries a mission's id (GitHub #1230)
}

// readTaskBefore reads id's status, source and project on x before a
// transition. found is false for a missing row.
func readTaskBefore(ctx context.Context, x DBTX, id string) (b taskBefore, found bool, err error) {
	var source, mission sql.NullString
	err = x.QueryRowContext(ctx, `SELECT status, creation_source, project_id, mission_id FROM tasks WHERE id = $1 FOR UPDATE`, id).
		Scan(&b.status, &source, &b.project, &mission)
	if errors.Is(err, sql.ErrNoRows) {
		return b, false, nil
	}
	b.source, b.mission = persistence.TaskCreationSource(source.String), mission.Valid
	return b, err == nil, err
}

// transitionTask runs write, a status change of task id to `to`, and writes
// the change's events (sections C.3 and C.4) in the same transaction. write
// reports whether it changed the row. A task of a mission also writes the
// mission's event there (missions design 10.5). A target that writes no event runs
// write alone, as before.
func (r *TaskRepository) transitionTask(ctx context.Context, id string, to persistence.TaskStatus, write func(x DBTX) (bool, error)) (bool, error) {
	if !companionevents.TaskStatusMayEmit(to) && !persistence.MissionTaskMayEmit(to) {
		return write(r.db)
	}
	var changed bool
	err := persistence.RunInTx(ctx, r.db, func(x DBTX) error {
		before, found, err := readTaskBefore(ctx, x, id)
		if err != nil {
			return err
		}
		if changed, err = write(x); err != nil || !changed || !found {
			return err
		}
		// Before the companion events, whose lock is the transaction's last.
		if before.mission {
			now := time.Now().UTC()
			if err := persistence.RecordMissionTaskEvent(ctx, x, id, before.status, to, now, now); err != nil {
				return err
			}
		}
		return recordEvents(ctx, x, companionevents.TaskTransitionEvents(id, before.project, before.source, before.status, to)...)
	})
	return changed, err
}
