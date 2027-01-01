package repotest

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// ActivityHarness is one driver's view for the recent-activity suite.
type ActivityHarness struct {
	DB       *sql.DB
	At       func(time.Time) any // a time as the driver stores it
	Activity *persistence.ActivityRepository
	Tasks    persistence.TaskRepository
	Execs    persistence.ExecutionRepository
	Missions persistence.MissionRepository
	// WebWrites: the driver has the web_write_actions table.
	WebWrites bool
}

// RunActivitySuite pins what Home's "What happened" reads (GitHub #250;
// ui-design-refresh-design.md §25). Times are given, none is waited for.
func RunActivitySuite(t *testing.T, h ActivityHarness) {
	// The integration database is shared: other suites count what they find.
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM executions WHERE project_id LIKE 'p250%'`, `DELETE FROM tasks WHERE project_id LIKE 'p250%'`,
			`DELETE FROM missions WHERE project_id LIKE 'p250%'`, `DELETE FROM broker_actions WHERE project_id LIKE 'p250%'`,
			`DELETE FROM agent_approval_requests WHERE sentence LIKE 'p250%'`} {
			h.exec(t, q)
		}
		if h.WebWrites {
			h.exec(t, `DELETE FROM web_write_actions WHERE project_id LIKE 'p250%'`)
		}
	})
	t.Run("Tasks", func(t *testing.T) { activityTasks(t, h) })
	t.Run("Missions_and_reports", func(t *testing.T) { activityMissions(t, h) })
	t.Run("Decisions", func(t *testing.T) { activityDecisions(t, h) })
}

func (h ActivityHarness) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := h.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func activityTasks(t *testing.T, h ActivityHarness) {
	ctx := context.Background()
	project, other := uniqueID("p250"), uniqueID("p250b")
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-7 * 24 * time.Hour)
	add := func(id string, status persistence.TaskStatus, updated time.Duration, change func(*persistence.Task)) string {
		t.Helper()
		task := &persistence.Task{ID: project + id, ProjectID: project, Status: status, Payload: []byte(`{}`), CreationSource: persistence.TaskCreationSourceUser,
			CreatedAt: now.Add(updated), UpdatedAt: now.Add(updated)}
		if change != nil {
			change(task)
		}
		if err := h.Tasks.Create(ctx, task); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		return task.ID
	}
	ended := func(task string, at time.Duration) {
		t.Helper()
		done := now.Add(at)
		if err := h.Execs.Create(ctx, &persistence.Execution{ID: "e-" + task, TaskID: task, ProjectID: project, Status: persistence.ExecutionStatusCompleted,
			CreatedAt: done.Add(-time.Minute), CompletedAt: &done}); err != nil {
			t.Fatal(err)
		}
	}
	child := func(parent string, source persistence.TaskCreationSource) func(*persistence.Task) {
		return func(x *persistence.Task) { x.ParentTaskID, x.CreationSource = &parent, source }
	}
	why := "it broke"

	// A sweep wrote the row an hour ago; the run ended five hours ago.
	done := add("-done", persistence.TaskStatusCompleted, -time.Hour, nil)
	ended(done, -5*time.Hour)
	add("-closed-bad", persistence.TaskStatusClosed, -2*time.Hour, func(x *persistence.Task) { x.LastError = &why })
	add("-cancelled", persistence.TaskStatusCancelled, -3*time.Hour, nil)
	waits := add("-waits", persistence.TaskStatusAwaitingInput, -4*time.Hour, nil)
	add("-subtask-waits", persistence.TaskStatusAwaitingApproval, -6*time.Hour, child(waits, persistence.TaskCreationSourceDelegation))
	carried := add("-carried-on", persistence.TaskStatusFailed, -7*time.Hour, nil)
	add("-continuation", persistence.TaskStatusCompleted, -8*time.Hour, func(x *persistence.Task) {
		child(carried, persistence.TaskCreationSourceCheckpoint)(x)
		key := persistence.ContinuationKeyPrefix + carried
		x.IdempotencyKey = &key
	})
	add("-elsewhere", persistence.TaskStatusFailed, -9*time.Hour, func(x *persistence.Task) { x.ProjectID = other })
	// None of these is news.
	add("-subtask", persistence.TaskStatusCompleted, -time.Hour, child(waits, persistence.TaskCreationSourceDelegation))
	add("-replay", persistence.TaskStatusCompleted, -time.Hour, func(x *persistence.Task) { x.GoalOrigin = persistence.TaskGoalOriginCounterfactual })
	add("-queued", persistence.TaskStatusQueued, -time.Hour, nil)
	add("-old", persistence.TaskStatusCompleted, -8*24*time.Hour, nil)
	ended(add("-closed-late", persistence.TaskStatusClosed, -time.Hour, nil), -9*24*time.Hour)

	read := func(projects []string, limit int) (string, time.Time) {
		t.Helper()
		rows, cut, err := h.Activity.Tasks(ctx, projects, since, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			word := string(r.Status)
			if r.Failed {
				word += "!"
			}
			out = append(out, fmt.Sprintf("%s %s %d", strings.TrimPrefix(r.ID, project), word, int(now.Sub(r.At).Hours())))
		}
		return strings.Join(out, ", "), cut
	}
	mine := "-done COMPLETED 5, -closed-bad CLOSED! 2, -cancelled CANCELLED 3, -waits AWAITING_INPUT 4, -subtask-waits AWAITING_APPROVAL 6, -continuation COMPLETED 8"
	if got, cut := read([]string{project}, 100); got != mine || !cut.IsZero() {
		t.Errorf("one project:\n got %s (cut %v)\nwant %s", got, cut, mine)
	}
	if got, _ := read([]string{project, other}, 100); got != mine+", -elsewhere FAILED! 9" {
		t.Errorf("two projects: %s", got)
	}
	if got, _ := read([]string{}, 100); got != "" {
		t.Errorf("a person with no project reads %s", got)
	}
	if got, _ := read(nil, 1000); !strings.Contains(got, "-elsewhere") || !strings.Contains(got, "-done") {
		t.Errorf("every project lacks one of the two: %s", got)
	}
	// The limit counts what was read: the two rows closed or written an hour ago.
	if _, cut := read([]string{project}, 2); !cut.Equal(now.Add(-time.Hour)) {
		t.Errorf("cut %v, want an hour ago", cut)
	}
}

func activityMissions(t *testing.T, h ActivityHarness) {
	ctx := context.Background()
	project := uniqueID("p250m")
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-7 * 24 * time.Hour)
	n := 0
	mission := func(name string, status persistence.MissionStatus, set string, args ...any) string {
		t.Helper()
		n++
		at := now.Add(-time.Duration(n) * time.Hour)
		m := &persistence.Mission{ID: project + name, ProjectID: project, Charter: "Goal" + name + "\nmore", Status: persistence.MissionActive,
			DailyTokenLimit: 1000, CreatedBy: "user:u1", CreatedAt: at, UpdatedAt: at}
		if err := h.Missions.Create(ctx, m); err != nil {
			t.Fatal(err)
		}
		h.exec(t, `UPDATE missions SET status = $1, updated_at = $2 WHERE id = $3`, string(status), h.At(at), m.ID)
		if set != "" {
			h.exec(t, `UPDATE missions SET `+set+` WHERE id = '`+m.ID+`'`, args...)
		}
		return m.ID
	}
	later := h.At(now.Add(3 * time.Hour))
	asks := mission("-asks", persistence.MissionWaitingOperator, `notice = 'Which one?'`)
	mission("-ended", persistence.MissionStopped, "")
	mission("-sleeps", persistence.MissionActive, `next_wake_at = $1`, later)
	mission("-over-limit", persistence.MissionActive, `not_before = $1`, later)
	mission("-paused", persistence.MissionPaused, "")
	mission("-thinks", persistence.MissionActive, `next_wake_at = $1, lease_expires_at = $1`, later)
	mission("-retries", persistence.MissionActive, `not_before = $1, failed_turns = 1`, later)
	mission("-due", persistence.MissionActive, `next_wake_at = $1`, h.At(now.Add(-time.Minute)))
	works := mission("-works", persistence.MissionActive, `next_wake_at = $1`, later)
	if err := h.Tasks.Create(ctx, &persistence.Task{ID: project + "-t", ProjectID: project, Status: persistence.TaskStatusQueued, Payload: []byte(`{}`),
		CreationSource: persistence.TaskCreationSourceAutonomous, MissionID: &works, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	old := mission("-old", persistence.MissionStopped, `updated_at = $1`, h.At(now.Add(-8*24*time.Hour)))

	rows, err := h.Activity.Missions(ctx, since, now, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range rows {
		if m.ProjectID != project {
			continue // the integration database is shared
		}
		goal, _, _ := strings.Cut(m.Goal, "\n")
		s := goal + " " + string(m.Status) + " " + m.Notice
		if m.State.Until != nil {
			s += string(m.State.Kind) + " until " + m.State.Until.Sub(now).String()
		}
		got = append(got, s)
	}
	want := "Goal-asks WAITING_OPERATOR Which one?|Goal-ended STOPPED |Goal-sleeps ACTIVE sleeps until 3h0m0s|Goal-over-limit ACTIVE limit until 3h0m0s|Goal-retries ACTIVE failing until 3h0m0s"
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("missions:\n got %s\nwant %s", s, want)
	}
	activityReports(t, h, project, asks, old, now)
}

// activityReports: asks is a mission of the project; the only report of old was
// written before the window.
func activityReports(t *testing.T, h ActivityHarness, project, asks, old string, now time.Time) {
	t.Helper()
	ctx := context.Background()
	since := now.Add(-7 * 24 * time.Hour)
	report := func(mission, body string, outside bool, at time.Duration) {
		t.Helper()
		h.exec(t, `INSERT INTO mission_reports (mission_id, report_hash, body, outside, message_seq, delivery, created_at) VALUES ($1, $2, $3, $4, 1, 'off', $5)`,
			mission, body, body, outside, h.At(now.Add(at)))
	}
	report(old, "too old", false, -8*24*time.Hour)
	report(asks, "first", true, -2*time.Hour)
	report(asks, "second", false, -time.Hour)
	reports, err := h.Activity.Reports(ctx, since, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[0].Body != "second" || reports[0].Outside || reports[1].Body != "first" || !reports[1].Outside ||
		reports[0].ProjectID != project || reports[0].MissionID != asks || !reports[0].At.Equal(now.Add(-time.Hour)) {
		t.Errorf("reports: %+v", reports)
	}
	reports, err = h.Activity.Reports(ctx, since, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports {
		if r.Body == "too old" {
			t.Error("a report from before the window is read")
		}
	}
}

func activityDecisions(t *testing.T, h ActivityHarness) {
	ctx := context.Background()
	project, other := uniqueID("p250d"), uniqueID("p250e")
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-7 * 24 * time.Hour)
	action := func(project, status string, hours int) {
		t.Helper()
		id := uniqueID("bact")
		var decided any
		if hours > 0 {
			decided = h.At(now.Add(-time.Duration(hours) * time.Hour))
		}
		h.exec(t, `INSERT INTO broker_actions (action_id, project_id, task_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at, decided_at)
			VALUES ($1, $2, $3, 'w', 'send_reply', 't', '{}', 'x', $4, $5, $5, $6)`, id, project, "task-"+status, status, h.At(now), decided)
	}
	action(project, "executed", 1)
	action(project, "rejected", 2)
	action(project, "pending", 0)
	action(project, "expired", 1)
	action(project, "failed", 8*24)
	action(other, "approved", 3)
	if h.WebWrites {
		h.exec(t, `INSERT INTO web_write_actions (submission_id, project_id, target_url, target_host, payload_json, selector_bindings, field_table_json, status, decided_at)
			VALUES ($1, $2, 'https://example.com/f', 'example.com', '{}', '{}', '{}', 'submitted', $3)`, uniqueID("ww"), project, h.At(now.Add(-4*time.Hour)))
	}
	read := func(projects []string) string {
		t.Helper()
		// Earlier runs leave their rows in a shared database: 2500 in 3 hours on
		// 2026-12-26 pushed this run's own past a limit of 1000.
		rows, err := h.Activity.ActionDecisions(ctx, projects, since, 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range rows {
			if d.ProjectID == project || d.ProjectID == other {
				out = append(out, fmt.Sprintf("%s %s %s %q %d", d.Kind, d.Text, d.Status, d.TaskID, int(now.Sub(d.At).Hours())))
			}
		}
		return strings.Join(out, "|")
	}
	mine := `broker_action send_reply executed "task-executed" 1|broker_action send_reply rejected "task-rejected" 2`
	web, others := "", `|broker_action send_reply approved "task-approved" 3`
	if h.WebWrites {
		web = `|web_write example.com submitted "" 4`
	}
	if got := read([]string{project}); got != mine+web {
		t.Errorf("one project:\n got %s\nwant %s", got, mine+web)
	}
	if got := read(nil); got != mine+others+web {
		t.Errorf("every project:\n got %s\nwant %s", got, mine+others+web)
	}
	if got := read([]string{}); got != "" {
		t.Errorf("a person with no project reads %s", got)
	}

	// Decided in the future, so that they head the list in a shared database.
	phone := func(kind, status string, ahead int) {
		t.Helper()
		id := uniqueID("apr")
		at := h.At(now.Add(time.Duration(ahead) * time.Hour))
		h.exec(t, `INSERT INTO agent_approval_requests (id, kind, sentence, rendered, rendered_sha256, status, created_at, expires_at, decided_at)
			VALUES ($1, $2, $3, '{}', 'x', $4, $5, $5, $5)`, id, kind, project+" "+kind+" "+status, status, at)
	}
	phone("widening_change", "approved", 48)
	phone("host_action", "rejected", 47)
	phone("broker_action", "approved", 48)
	phone("credential_slot", "expired", 48)
	phone("credential_slot", "approved", -8*24)
	rows, err := h.Activity.PhoneDecisions(ctx, since, 20)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range rows {
		if text, ok := strings.CutPrefix(d.Text, project+" "); ok {
			got = append(got, text)
		}
	}
	if s := strings.Join(got, "|"); s != "widening_change approved|host_action rejected" {
		t.Errorf("phone decisions: %s", s)
	}
}
