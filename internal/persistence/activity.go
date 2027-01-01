package persistence

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Recent activity for the console's Home (GitHub #250; design
// ui-design-refresh-design.md §25). Read only, from the tables that hold the
// events already. Every query is bounded by a time and a limit. The caller
// decides who may see what: projectIDs nil reads every project, an empty list
// reads none.

// ActivityTask is a task that ended or waits for a person.
type ActivityTask struct {
	ID, ProjectID          string
	Status                 TaskStatus
	Failed                 bool // it failed, or was closed after a failure
	MissionID, MissionGoal string
	At                     time.Time
}

// ActivityMission is a mission's present state; earlier ones are not stored.
type ActivityMission struct {
	ID, ProjectID, Goal, Notice string
	Status                      MissionStatus
	State                       MissionState
	At                          time.Time
}

// ActivityReport is one report of a mission.
type ActivityReport struct {
	MissionID, ProjectID, Body string
	Outside                    bool
	At                         time.Time
}

// ActivityDecision is a request that somebody approved or refused.
type ActivityDecision struct {
	Kind, Text        string
	ProjectID, TaskID string // empty for a request on the approver phone
	Status            string // the row's own word
	At                time.Time
}

// activityGoalChars bounds the start of a charter that is read for its first line.
const activityGoalChars = 400

// ActivityRepository reads recent activity on both drivers.
type ActivityRepository struct {
	db        DBTX
	at        func(time.Time) any
	webWrites bool
}

// NewActivityRepository builds the reader. at turns a time into the driver's
// argument; webWrites says that the driver has the web_write_actions table
// (Postgres only).
func NewActivityRepository(db DBTX, at func(time.Time) any, webWrites bool) *ActivityRepository {
	return &ActivityRepository{db: db, at: at, webWrites: webWrites}
}

// activityScope adds the project condition; ok is false when nothing may be read.
func activityScope(projectIDs []string, args []any) (cond string, out []any, ok bool) {
	if projectIDs == nil {
		return "", args, true
	}
	if len(projectIDs) == 0 {
		return "", args, false
	}
	marks := make([]string, len(projectIDs))
	for i, id := range projectIDs {
		args = append(args, id)
		marks[i] = fmt.Sprintf("$%d", len(args))
	}
	return " AND project_id IN (" + strings.Join(marks, ", ") + ")", args, true
}

// Tasks returns the tasks that ended or began to wait since a time, at most
// limit. A subtask is in it only when it waits, a replay never, and a task that
// a continuation carried on is not a failure. cut is the zero time when all
// were read; else what is missing is not newer than cut.
//
// The limit is taken by updated_at, which is never older than the event; the
// time returned is the event's own where one is stored.
func (r *ActivityRepository) Tasks(ctx context.Context, projectIDs []string, since time.Time, limit int) (out []ActivityTask, cut time.Time, err error) {
	scope, args, ok := activityScope(projectIDs, []any{r.at(since), limit})
	if !ok {
		return nil, cut, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.id, r.project_id, r.status, r.failed, r.failed_at, r.updated_at, COALESCE(r.mission_id, ''),
		       COALESCE((SELECT SUBSTR(m.charter, 1, `+fmt.Sprint(activityGoalChars)+`) FROM missions m WHERE m.id = r.mission_id), ''),
		       (SELECT MAX(e.completed_at) FROM executions e WHERE e.task_id = r.id),
		       CASE WHEN r.failed AND EXISTS (SELECT 1 FROM tasks c
		            WHERE c.project_id = r.project_id AND c.idempotency_key = '`+ContinuationKeyPrefix+`' || r.id) THEN 1 ELSE 0 END
		FROM (SELECT id, project_id, status, mission_id, failed_at, updated_at,
		             (status = 'FAILED' OR (status = 'CLOSED' AND (COALESCE(last_error, '') <> '' OR COALESCE(last_error_class, '') <> ''))) AS failed
		      FROM tasks
		      WHERE updated_at >= $1`+scope+`
		        AND status IN (`+EndedTaskStatusesSQL+`, 'AWAITING_INPUT', 'AWAITING_APPROVAL')
		        AND (parent_task_id IS NULL OR creation_source = 'CHECKPOINT' OR status IN ('AWAITING_INPUT', 'AWAITING_APPROVAL'))
		        AND `+NotReplayRowSQL+`
		      ORDER BY updated_at DESC, id LIMIT $2) r
		ORDER BY r.updated_at DESC, r.id`, args...)
	if err != nil {
		return nil, cut, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var t ActivityTask
		var failedAt, updated, completed missionTime
		var continued int
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.Status, &t.Failed, &failedAt, &updated, &t.MissionID, &t.MissionGoal, &completed, &continued); err != nil {
			return nil, cut, err
		}
		if n++; n == limit {
			cut = updated.value()
		}
		t.At = updated.value()
		switch {
		case t.Failed && failedAt.t != nil:
			t.At = failedAt.value()
		case (t.Failed || t.Status == TaskStatusCompleted || t.Status == TaskStatusClosed) && completed.t != nil:
			t.At = completed.value()
		}
		if continued == 0 && !t.At.Before(since) {
			out = append(out, t)
		}
	}
	return out, cut, rows.Err()
}

// Missions returns the missions that ask, fail, sleep or ended, the newest first.
func (r *ActivityRepository) Missions(ctx context.Context, since, now time.Time, limit int) ([]ActivityMission, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT m.id, m.project_id, SUBSTR(m.charter, 1, `+fmt.Sprint(activityGoalChars)+`), m.notice, m.status, m.updated_at,
		       m.lease_expires_at, m.next_wake_at, m.not_before, m.failed_turns,
		       CASE WHEN EXISTS (SELECT 1 FROM tasks t WHERE t.mission_id = m.id AND t.status NOT IN (`+EndedTaskStatusesSQL+`)) THEN 1 ELSE 0 END
		FROM (SELECT * FROM missions WHERE updated_at >= $1 AND status <> 'PAUSED' ORDER BY updated_at DESC, id LIMIT $2) m
		ORDER BY m.updated_at DESC, m.id`, r.at(since), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ActivityMission
	for rows.Next() {
		var m ActivityMission
		var updated, lease, wake, notBefore missionTime
		var row Mission
		var working int
		if err := rows.Scan(&m.ID, &m.ProjectID, &m.Goal, &m.Notice, &m.Status, &updated, &lease, &wake, &notBefore, &row.FailedTurns, &working); err != nil {
			return nil, err
		}
		m.At = updated.value()
		row.Status, row.Notice, row.LeaseExpiresAt, row.NextWakeAt, row.NotBefore = m.Status, m.Notice, lease.t, wake.t, notBefore.t
		m.State = row.State(now)
		switch m.State.Kind {
		case MissionStateThinks, MissionStateStandsBy:
			continue // it works
		case MissionStateSleeps:
			if working != 0 {
				continue
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Reports returns the newest reports of every mission since a time.
func (r *ActivityRepository) Reports(ctx context.Context, since time.Time, limit int) ([]ActivityReport, error) {
	// The ids rise with the time, so the primary key finds the newest.
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.mission_id, m.project_id, r.body, r.outside, r.created_at
		FROM (SELECT * FROM mission_reports ORDER BY id DESC LIMIT $2) r JOIN missions m ON m.id = r.mission_id
		WHERE r.created_at >= $1 ORDER BY r.id DESC`, r.at(since), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ActivityReport
	for rows.Next() {
		var a ActivityReport
		var at missionTime
		if err := rows.Scan(&a.MissionID, &a.ProjectID, &a.Body, &a.Outside, &at); err != nil {
			return nil, err
		}
		a.At = at.value()
		out = append(out, a)
	}
	return out, rows.Err()
}

// ActivityWebWrite is the kind of a decision on a web write.
const ActivityWebWrite = "web_write"

// ActionDecisions returns the broker actions and web writes that were approved
// or refused since a time, at most limit of each.
func (r *ActivityRepository) ActionDecisions(ctx context.Context, projectIDs []string, since time.Time, limit int) ([]ActivityDecision, error) {
	scope, args, ok := activityScope(projectIDs, []any{r.at(since), limit})
	if !ok {
		return nil, nil
	}
	out, err := r.decisions(ctx, `SELECT 'broker_action', action_kind, project_id, task_id, status, decided_at FROM broker_actions
		WHERE status IN ('approved', 'executing', 'executed', 'failed', 'unknown', 'rejected') AND decided_at >= $1`+scope+`
		ORDER BY decided_at DESC, action_id LIMIT $2`, args)
	if err != nil || !r.webWrites {
		return out, err
	}
	web, err := r.decisions(ctx, `SELECT '`+ActivityWebWrite+`', target_host, project_id, COALESCE(task_id, ''), status, decided_at FROM web_write_actions
		WHERE status IN ('approved', 'submitting', 'submitted', 'failed', 'unknown', 'rejected') AND decided_at >= $1`+scope+`
		ORDER BY decided_at DESC, submission_id LIMIT $2`, args)
	return append(out, web...), err
}

// PhoneDecisions returns the requests decided on an approver phone since a
// time. A broker action is left to ActionDecisions, which knows its project.
func (r *ActivityRepository) PhoneDecisions(ctx context.Context, since time.Time, limit int) ([]ActivityDecision, error) {
	return r.decisions(ctx, `SELECT kind, sentence, '', '', status, decided_at FROM agent_approval_requests
		WHERE status IN ('approved', 'rejected') AND kind <> 'broker_action' AND decided_at >= $1
		ORDER BY decided_at DESC, id LIMIT $2`, []any{r.at(since), limit})
}

func (r *ActivityRepository) decisions(ctx context.Context, query string, args []any) ([]ActivityDecision, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ActivityDecision
	for rows.Next() {
		var d ActivityDecision
		var at missionTime
		if err := rows.Scan(&d.Kind, &d.Text, &d.ProjectID, &d.TaskID, &d.Status, &at); err != nil {
			return nil, err
		}
		d.At = at.value()
		out = append(out, d)
	}
	return out, rows.Err()
}
