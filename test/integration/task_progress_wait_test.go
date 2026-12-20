//go:build integration

package integration_test

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// GitHub #1204. The scheduler tests waited a fixed wall-clock budget (5 s,
// 10 s) for a task to reach a final status. Under disk load on the test
// server, single Postgres writes took up to 1.7 s (WALWrite waits) and the
// lease query longer, so a correct two-attempt retry took more than 10 s and
// the test failed with the task mid-flow (LEASED, RUNNING, or QUEUED for its
// second attempt). Captured 2026-12-20 with a row audit trigger and a
// goroutine dump: every transition happened, in order, just late.
//
// A fixed budget cannot tell "slow" from "stuck". waitForTaskFinal waits
// while the task or its executions keep changing, or while the database is
// still executing a query that is not waiting on a lock (a single commit
// waited more than 20 s on WALWrite under load). It fails when neither holds
// for the stall window, or past the overall cap. A real hang (a lost release,
// a write that never lands, a lock wait) still fails, within the stall window.

const (
	taskStallWindow = 20 * time.Second // no row change for this long: stuck
	taskWaitCap     = 2 * time.Minute  // a backstop, never the expected limit
)

// taskProgress is everything a scheduler run changes: the task's status,
// attempt and updated_at, and its executions' count and latest update.
func taskProgress(db *sql.DB, taskID string) (status, fingerprint string, err error) {
	var attempt, execs int
	var updated, execUpdated sql.NullTime
	err = db.QueryRow(`
		SELECT t.status, t.attempt, t.updated_at,
		       (SELECT count(*) FROM executions e WHERE e.task_id = t.id),
		       (SELECT max(e.updated_at) FROM executions e WHERE e.task_id = t.id)
		FROM tasks t WHERE t.id = $1`, taskID).Scan(&status, &attempt, &updated, &execs, &execUpdated)
	if err != nil {
		return "", "", err
	}
	return status, fmt.Sprintf("%s/%d/%v/%d/%v", status, attempt, updated.Time.UnixNano(), execs, execUpdated.Time.UnixNano()), nil
}

// waitForTaskFinal polls until the task reaches one of final and returns that
// status. It returns an error naming the last state when the task makes no
// progress for stall, or when limit passes.
func waitForTaskFinal(db *sql.DB, taskID string, final []string, stall, limit time.Duration) (string, error) {
	start := time.Now()
	lastChange := start
	var last, status string
	for {
		s, fp, err := taskProgress(db, taskID)
		if err == nil {
			status = s
			for _, f := range final {
				if s == f {
					return s, nil
				}
			}
			if fp != last {
				last, lastChange = fp, time.Now()
			} else if time.Since(lastChange) >= stall && serverWorking(db) {
				// The row is unchanged but a session is mid-query (a commit
				// waiting on WALWrite, a read on IO): slow, not stuck.
				lastChange = time.Now()
			}
		}
		now := time.Now()
		if now.Sub(lastChange) >= stall {
			return status, fmt.Errorf("task %s made no progress for %s (last state %s; want %s)%s", taskID, stall, last, strings.Join(final, " or "), dbActivity(db))
		}
		if now.Sub(start) >= limit {
			return status, fmt.Errorf("task %s did not finish within %s (last state %s; want %s)%s", taskID, limit, last, strings.Join(final, " or "), dbActivity(db))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestWaitForTaskFinal_StuckTaskFailsWithinTheStallWindow_1204: the wait does
// not hide a real hang. A RUNNING task nothing touches is reported as stuck
// after the stall window, not waited on until the cap.
func TestWaitForTaskFinal_StuckTaskFailsWithinTheStallWindow_1204(t *testing.T) {
	db := connectDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	projectID := fmt.Sprintf("sched-stall-%d", time.Now().UnixNano())
	taskID := fmt.Sprintf("task-stall-%d", time.Now().UnixNano())
	_, err := db.Exec(`
		INSERT INTO tasks (id, project_id, status, priority, creation_source, attempt, max_attempts, created_at, updated_at)
		VALUES ($1, $2, 'RUNNING', 50, 'USER', 1, 2, NOW(), NOW())`, taskID, projectID)
	require.NoError(t, err)
	t.Cleanup(func() { cleanupIntegrationProject(t, db, projectID) })

	start := time.Now()
	status, err := waitForTaskFinal(db, taskID, []string{"FAILED"}, 500*time.Millisecond, time.Minute)
	require.Error(t, err)
	require.Contains(t, err.Error(), "made no progress")
	require.Equal(t, "RUNNING", status)
	require.Less(t, time.Since(start), 10*time.Second, "a stuck task must fail at the stall window, not the cap")
}

// TestWaitForTaskFinal_ProgressExtendsTheWait_1204: a task that keeps
// changing is waited on past the stall window, and its final status returned.
func TestWaitForTaskFinal_ProgressExtendsTheWait_1204(t *testing.T) {
	db := connectDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	projectID := fmt.Sprintf("sched-slow-%d", time.Now().UnixNano())
	taskID := fmt.Sprintf("task-slow-%d", time.Now().UnixNano())
	_, err := db.Exec(`
		INSERT INTO tasks (id, project_id, status, priority, creation_source, attempt, max_attempts, created_at, updated_at)
		VALUES ($1, $2, 'QUEUED', 50, 'USER', 1, 2, NOW(), NOW())`, taskID, projectID)
	require.NoError(t, err)
	t.Cleanup(func() { cleanupIntegrationProject(t, db, projectID) })

	// Three transitions 400 ms apart: 1.2 s in all, past a 600 ms stall
	// window, but no gap reaches it.
	go func() {
		for _, s := range []string{"LEASED", "RUNNING", "FAILED"} {
			time.Sleep(400 * time.Millisecond)
			_, _ = db.Exec(`UPDATE tasks SET status = $2, updated_at = clock_timestamp() WHERE id = $1`, taskID, s)
		}
	}()
	status, err := waitForTaskFinal(db, taskID, []string{"FAILED"}, 600*time.Millisecond, time.Minute)
	require.NoError(t, err)
	require.Equal(t, "FAILED", status)
}

// serverWorking reports whether another session of the test database is
// running a query that is not waiting on a lock. A session waiting on a lock
// is how a hang looks, so it does not count; one waiting on disk or WAL does.
func serverWorking(db *sql.DB) bool {
	var n int
	err := db.QueryRow(`
		SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
		  AND state = 'active' AND coalesce(wait_event_type, '') <> 'Lock'`).Scan(&n)
	return err == nil && n > 0
}

// dbActivity is what the test database's other sessions are doing when a wait
// gives up: each one's state, what it waits on, who blocks it and its query.
// It tells a stuck run (a session waiting on a lock, or none working on the
// task) from a slow server (sessions waiting on WALWrite or IO).
func dbActivity(db *sql.DB) string {
	rows, err := db.Query(`
		SELECT pid, coalesce(state, ''), coalesce(wait_event_type, '') || '/' || coalesce(wait_event, ''),
		       pg_blocking_pids(pid)::text, left(regexp_replace(query, '\s+', ' ', 'g'), 160)
		FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()`)
	if err != nil {
		return "; database activity unavailable: " + err.Error()
	}
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	b.WriteString("; database sessions:")
	n := 0
	for rows.Next() {
		var pid int
		var state, wait, blockers, query string
		if rows.Scan(&pid, &state, &wait, &blockers, &query) == nil {
			fmt.Fprintf(&b, "\n  pid %d %s wait %s blocked_by %s: %s", pid, state, wait, blockers, query)
			n++
		}
	}
	fmt.Fprintf(&b, "\n  (%d session(s))", n)
	return b.String()
}
