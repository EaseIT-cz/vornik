package repotest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// oneProject limits the monitor's lists to the suite's own project: the
// integration database is shared.
type oneProject struct {
	persistence.TaskRepository
	id string
}

func (p oneProject) List(ctx context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
	f.ProjectID = &p.id
	return p.TaskRepository.List(ctx, f)
}

// waitScan is the suite's fixture: rows to scan, and the monitor over them.
type waitScan struct {
	tasks persistence.TaskRepository
	start func(persistence.TaskRepository) (stop func())
}

func (w waitScan) create(t *testing.T, project string, status persistence.TaskStatus, at time.Time) string {
	t.Helper()
	task := newQueuedTask(project)
	task.Status, task.CreatedAt, task.UpdatedAt = status, at, at
	if err := w.tasks.Create(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// wait creates a task that waits for an outside event until expectedBy.
func (w waitScan) wait(t *testing.T, project string, created, expectedBy time.Time) string {
	t.Helper()
	id := w.create(t, project, persistence.TaskStatusRunning, created)
	moved, err := w.tasks.TransitionConditional(context.Background(), id, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusAwaitingExternal, persistence.TransitionOpts{ExpectedBy: &expectedBy})
	if err != nil || !moved {
		t.Fatalf("setup: %s did not start waiting: %v", id, err)
	}
	return id
}

func (w waitScan) status(t *testing.T, id string) persistence.TaskStatus {
	t.Helper()
	got, err := w.tasks.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got.Status
}

// reaches runs the monitor until id has the status, or fails after 20 s.
func (w waitScan) reaches(t *testing.T, project, id string, want persistence.TaskStatus) {
	t.Helper()
	stop := w.start(oneProject{w.tasks, project})
	defer stop()
	for deadline := time.Now().Add(20 * time.Second); w.status(t, id) != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("task is %s, want %s: the page of other tasks hid it", w.status(t, id), want)
		}
	}
}

// RunExternalWaitScanSuite runs the real external-wait monitor over a full
// page of tasks that are not its business and one that is (GitHub #1248).
// The monitor listed a page of waiting tasks, newest first, and only then
// looked for due ones, so the due task behind the page was never re-queued.
// The closure-grace sweep beside it had the same shape with a page of 500.
//
// start runs the monitor over the given repository and returns its stop. exec
// runs one statement: the message repository stamps the task's updated_at (and
// on Postgres a trigger does so on any update), so an old proposal is written
// as a row.
func RunExternalWaitScanSuite(t *testing.T, tasks persistence.TaskRepository,
	start func(persistence.TaskRepository) (stop func()), exec func(query string) error,
) {
	t.Helper()
	w := waitScan{tasks, start}
	now := time.Now().UTC()

	t.Run("the_due_one_of_101_waiting_tasks_is_requeued", func(t *testing.T) {
		project := uniqueID("wait1248")
		due := w.wait(t, project, now.Add(-time.Hour), now.Add(-time.Minute))
		var later string
		for i := 0; i < 100; i++ {
			later = w.wait(t, project, now.Add(-time.Duration(i)*time.Second), now.Add(24*time.Hour))
		}
		w.reaches(t, project, due, persistence.TaskStatusQueued)
		if got := w.status(t, later); got != persistence.TaskStatusAwaitingExternal {
			t.Fatalf("a task that is not due is %s, want it still waiting", got)
		}
	})

	t.Run("the_longest_overdue_come_first", func(t *testing.T) {
		project := uniqueID("order1248")
		second := w.wait(t, project, now.Add(-3*time.Hour), now.Add(-time.Hour))
		first := w.wait(t, project, now.Add(-4*time.Hour), now.Add(-2*time.Hour))
		third := w.wait(t, project, now.Add(-5*time.Hour), now)
		w.wait(t, project, now, now.Add(time.Hour))
		w.create(t, project, persistence.TaskStatusQueued, now) // no expected_by
		got := listMirroredByCount(t, tasks, persistence.TaskFilter{ProjectID: &project, DueBy: &now})
		var ids []string
		for _, task := range got {
			ids = append(ids, task.ID)
		}
		if want := []string{first, second, third}; fmt.Sprint(ids) != fmt.Sprint(want) {
			t.Fatalf("due tasks %v, want %v (expected_by, the bound included)", ids, want)
		}
	})

	t.Run("an_old_proposal_behind_500_finished_tasks_is_closed", func(t *testing.T) {
		project := uniqueID("closure1248")
		old := now.Add(-60 * 24 * time.Hour)
		proposes := w.create(t, project, persistence.TaskStatusCompleted, old)
		if err := exec(fmt.Sprintf(`INSERT INTO task_messages (id, task_id, author_kind, message_kind, content, created_at) VALUES ('%s', '%s', '%s', '%s', 'close it', '%s')`,
			uniqueID("msg"), proposes, persistence.TaskMessageAuthorLead, persistence.TaskMessageKindClosureRequest, persistence.SQLiteTime(old))); err != nil {
			t.Fatal(err)
		}
		var plain string
		for i := 0; i < 500; i++ {
			plain = w.create(t, project, persistence.TaskStatusCompleted, old.Add(time.Duration(i+1)*time.Minute))
		}
		kind := persistence.TaskMessageKindClosureRequest
		if got := listMirroredByCount(t, tasks, persistence.TaskFilter{ProjectID: &project, HasMessageKind: &kind}); len(got) != 1 || got[0].ID != proposes {
			t.Fatalf("HasMessageKind selected %d tasks, want only the one that proposes to close", len(got))
		}
		w.reaches(t, project, proposes, persistence.TaskStatusClosed)
		if got := w.status(t, plain); got != persistence.TaskStatusCompleted {
			t.Fatalf("a finished task with no proposal is %s, want COMPLETED", got)
		}
	})
}
