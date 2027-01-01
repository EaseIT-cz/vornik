package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// CompanionPushHarness wires the outbox suite to one driver.
type CompanionPushHarness struct {
	Outbox  persistence.CompanionPushOutbox
	Configs persistence.A2APushConfigRepository
	Actions persistence.BrokerActionRepository
	// SeedTask inserts a tasks row; SetStatus changes its status.
	SeedTask  func(t *testing.T, id, projectID, source, status string)
	SetStatus func(t *testing.T, id, status string)
	// SetCheckpoint sets tasks.open_checkpoint_id ("" clears it) and returns
	// the id it stored: a driver that enforces the task_messages foreign key
	// creates the message, and may name it differently (#1114).
	SetCheckpoint func(t *testing.T, id, checkpointID string) string
	// SetWorkflowID sets tasks.workflow_id (#1114 part 3).
	SetWorkflowID func(t *testing.T, id, workflowID string)
}

// RunCompanionPushSuite is the §7a outbox contract on both drivers.
func RunCompanionPushSuite(t *testing.T, h CompanionPushHarness) {
	t.Run("Terminal_companion_task_is_due_once", func(t *testing.T) { pushTaskDueOnce(t, h) })
	t.Run("A2A_and_running_tasks_are_not_due", func(t *testing.T) { pushTaskNotDue(t, h) })
	t.Run("Mark_is_a_compare_and_set", func(t *testing.T) { pushMarkIsCAS(t, h) })
	t.Run("Actions_are_due_under_front_names", func(t *testing.T) { pushActionsFrontNames(t, h) })
	t.Run("Action_without_config_is_due_with_no_url", func(t *testing.T) { pushActionWithoutConfig(t, h) })
	t.Run("Waiting_task_pushes_once_per_question_1114", func(t *testing.T) { pushWaitingPerQuestion(t, h) })
	t.Run("Approval_wait_pushes_approval_required_1114", func(t *testing.T) { pushApprovalRequired(t, h) })
	t.Run("Waiting_rows_sort_first_1114", func(t *testing.T) { pushWaitingSortsFirst(t, h) })
	t.Run("Scheduled_task_with_a_target_is_pushed_1114p3", func(t *testing.T) { pushScheduledTask(t, h) })
	t.Run("Scheduled_task_without_a_target_is_not_1114p3", func(t *testing.T) { pushScheduledWithoutTarget(t, h) })
	t.Run("Scheduled_task_actions_are_pushed_1114p3", func(t *testing.T) { pushScheduledActions(t, h) })
	t.Run("Abandoned_push_is_not_due_until_a_new_name_1149", func(t *testing.T) { pushAbandonedNotDue(t, h) })
	t.Run("Abandoned_steering_push_clears_on_resume_1149", func(t *testing.T) { pushAbandonedSteeringClears(t, h) })
	t.Run("Abandoned_action_push_is_not_due_1149", func(t *testing.T) { pushAbandonedActionNotDue(t, h) })
	t.Run("Abandoned_pushes_are_listed_1149", func(t *testing.T) { pushAbandonedListed(t, h) })
	t.Run("Abandoned_question_push_clears_on_resume_1149", func(t *testing.T) { pushAbandonedQuestionClears(t, h) })
	t.Run("Abandoned_bare_input_push_clears_on_resume_1149", func(t *testing.T) { pushAbandonedBareInputClears(t, h) })
	t.Run("Closing_a_waiting_task_is_pushed_once_1257", func(t *testing.T) { pushClosed(t, h) })
	t.Run("A_re_park_clears_one_task_1150", func(t *testing.T) { pushReParkClearsOneTask(t, h) })
}

// The doctor's list (GitHub #1149): both kinds, with the total.
func pushAbandonedListed(t *testing.T, h CompanionPushHarness) {
	lister, ok := h.Outbox.(persistence.AbandonedPushLister)
	if !ok {
		t.Fatal("the outbox must list abandoned pushes for the doctor")
	}
	ctx := context.Background()
	_, before, err := lister.AbandonedPushes(ctx, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	pushAbandonedNotDue(t, h)       // one abandoned task push (then re-due)
	pushAbandonedActionNotDue(t, h) // one abandoned action push
	rows, total, err := lister.AbandonedPushes(ctx, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if total != before+2 || len(rows) != total {
		t.Fatalf("total %d (before %d), rows %d; want two more", total, before, len(rows))
	}
	var actions int
	for _, r := range rows {
		if r.ActionID != "" {
			actions++
		}
		if r.URL == "" || len(r.Name) <= len(persistence.PushAbandonedPrefix) {
			t.Fatalf("row %+v lacks its target or name", r)
		}
	}
	if actions == 0 {
		t.Fatal("an abandoned action push is listed with its action id")
	}
	if few, all, err := lister.AbandonedPushes(ctx, 1); err != nil || len(few) != 1 || all != total {
		t.Fatalf("limit 1 gives %d rows of %d (%v), want 1 of %d", len(few), all, err, total)
	}
}

// GitHub #1149 (broker push design, amendment 2026-12-17): a push the
// pusher abandoned (pushed_state = "abandoned:<name>") is not due again, so
// a restart does not retry it; a new name of the same task is due.
func pushAbandonedNotDue(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pabandon")
	h.SeedTask(t, id, "push-p", "COMPANION", "FAILED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/dead"})
	d := pushDueTask(t, h, id)
	if d == nil {
		t.Fatal("a failed companion task is due")
	}
	if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, persistence.PushAbandonedPrefix+d.PushedName); err != nil || !ok {
		t.Fatalf("mark abandoned: %v %v", ok, err)
	}
	if pushDueTask(t, h, id) != nil {
		t.Fatal("an abandoned push must not be due again")
	}
	h.SetStatus(t, id, "COMPLETED")
	if d := pushDueTask(t, h, id); d == nil || d.State != "COMPLETED" {
		t.Fatalf("a new state of an abandoned task is due, got %+v", d)
	}
}

// An abandoned approval-required push is cleared when the task resumes, so
// its next park on the same name is pushed again.
func pushAbandonedSteeringClears(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pabsteer")
	h.SeedTask(t, id, "push-p", "COMPANION", "AWAITING_APPROVAL")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/dead"})
	d := pushDueTask(t, h, id)
	if d == nil || d.PushedName != "approval-required" {
		t.Fatalf("due = %+v", d)
	}
	if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, persistence.PushAbandonedPrefix+d.PushedName); err != nil || !ok {
		t.Fatalf("mark abandoned: %v %v", ok, err)
	}
	h.SetStatus(t, id, "RUNNING")
	pushClearResumed(t, h)
	h.SetStatus(t, id, "AWAITING_APPROVAL")
	if d := pushDueTask(t, h, id); d == nil || d.PushedName != "approval-required" {
		t.Fatalf("a new park after a resume is due again, got %+v", d)
	}
}

// An abandoned question push (abandoned:input-required:<checkpoint>) is
// cleared on resume like any steering name, and a new question is due.
func pushAbandonedQuestionClears(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pabq")
	h.SeedTask(t, id, "push-p", "COMPANION", "AWAITING_INPUT")
	h.SetCheckpoint(t, id, uniqueID("cp_a"))
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/dead"})
	d := pushDueTask(t, h, id)
	if d == nil || len(d.PushedName) <= len("input-required:") {
		t.Fatalf("due = %+v", d)
	}
	if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, persistence.PushAbandonedPrefix+d.PushedName); err != nil || !ok {
		t.Fatalf("mark abandoned: %v %v", ok, err)
	}
	if pushDueTask(t, h, id) != nil {
		t.Fatal("an abandoned question is not due again")
	}
	h.SetStatus(t, id, "RUNNING")
	pushClearResumed(t, h)
	if got := pushDueTask(t, h, id); got != nil {
		t.Fatalf("a running task is not due: %+v", got)
	}
	h.SetStatus(t, id, "AWAITING_INPUT")
	if got := pushDueTask(t, h, id); got == nil || got.PushedState != nil {
		t.Fatalf("after a resume the abandoned name is cleared and the park is due, got %+v", got)
	}
}

// A park with no question is named plain input-required; abandoned, it is
// cleared on resume too (review 65cd B1).
func pushAbandonedBareInputClears(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pabbare")
	h.SeedTask(t, id, "push-p", "COMPANION", "AWAITING_INPUT")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/dead"})
	d := pushDueTask(t, h, id)
	if d == nil || d.PushedName != "input-required" {
		t.Fatalf("due = %+v", d)
	}
	if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, persistence.PushAbandonedPrefix+d.PushedName); err != nil || !ok {
		t.Fatalf("mark abandoned: %v %v", ok, err)
	}
	h.SetStatus(t, id, "RUNNING")
	pushClearResumed(t, h)
	h.SetStatus(t, id, "AWAITING_INPUT")
	if got := pushDueTask(t, h, id); got == nil || got.PushedState != nil {
		t.Fatalf("after a resume the abandoned bare park is cleared and due, got %+v", got)
	}
}

// GitHub #1150 B3-F4: a re-park clears that task's stored steering name,
// pushed or abandoned, and no other task's; a terminal name stays.
func pushReParkClearsOneTask(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	ids := map[string]string{} // id -> the pushed_state to store
	for _, st := range []string{"approval-required", "abandoned:input-required:cp1", "COMPLETED"} {
		id := uniqueID("prepark")
		ids[id] = st
		h.SeedTask(t, id, "push-p", "COMPANION", "AWAITING_APPROVAL")
		_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/p"})
		d := pushDueTask(t, h, id)
		if d == nil {
			t.Fatalf("seed %s not due", id)
		}
		if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, st); err != nil || !ok {
			t.Fatalf("mark %s: %v %v", st, ok, err)
		}
	}
	other := uniqueID("prepark-other")
	h.SeedTask(t, other, "push-p", "COMPANION", "AWAITING_APPROVAL")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: other, URL: "https://hooks.example/p"})
	if d := pushDueTask(t, h, other); d != nil {
		_, _ = h.Outbox.MarkTaskPushed(ctx, other, d.PushedState, d.PushedName)
	}
	for id, st := range ids {
		if err := h.Outbox.ClearSteeringPush(ctx, id); err != nil {
			t.Fatal(err)
		}
		d := pushDueTask(t, h, id)
		switch st {
		case "COMPLETED":
			// A terminal name is not a steering name: the row still holds it,
			// so the waiting task is due under its own name, not cleared.
			if d == nil || d.PushedState == nil || *d.PushedState != "COMPLETED" {
				t.Fatalf("%s: a terminal name must stay, got %+v", st, d)
			}
		default:
			if d == nil || d.PushedState != nil {
				t.Fatalf("%s: a steering name is cleared and the park is due, got %+v", st, d)
			}
		}
	}
	if pushDueTask(t, h, other) != nil {
		t.Fatal("another task's pushed park is not touched")
	}
}

func pushAbandonedActionNotDue(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	task := uniqueID("pabact")
	h.SeedTask(t, task, "push-p", "COMPANION", "COMPLETED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: task, URL: "https://hooks.example/dead"})
	a := pushStageAction(t, h, task, "reply")
	if _, err := h.Actions.PromoteStaged(ctx, task); err != nil {
		t.Fatal(err)
	}
	d := pushDueAction(t, h, a.ActionID)
	if d == nil {
		t.Fatal("a pending action is due")
	}
	if ok, err := h.Outbox.MarkActionPushed(ctx, a.ActionID, d.PushedState, persistence.PushAbandonedPrefix+d.State); err != nil || !ok {
		t.Fatalf("mark abandoned: %v %v", ok, err)
	}
	if pushDueAction(t, h, a.ActionID) != nil {
		t.Fatal("an abandoned action push must not be due again")
	}
	// An action's front state changes as it is decided: a new name, due
	// again (review 5873).
	if err := h.Actions.Approve(ctx, a.ActionID, "h", "op", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := pushDueAction(t, h, a.ActionID); d == nil || d.State != "approved" {
		t.Fatalf("the approved state of an abandoned action is due, got %+v", d)
	}
}

// GitHub #1114 part 3 (push design, amendment 2026-12-15, change 4): a
// SCHEDULED task whose schedule named a target is pushed like a companion
// task, and its row carries the workflow id for the body's schedule field.
func pushScheduledTask(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("psched")
	h.SeedTask(t, id, "push-p", "SCHEDULED", "RUNNING")
	h.SetWorkflowID(t, id, "ns--p--digest")
	if err := h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/s", Token: "ts"}); err != nil {
		t.Fatal(err)
	}
	if pushDueTask(t, h, id) != nil {
		t.Fatal("a running scheduled task is not due")
	}
	h.SetStatus(t, id, "AWAITING_INPUT")
	d := pushDueTask(t, h, id)
	if d == nil || d.State != "input-required" || d.WorkflowID != "ns--p--digest" || d.Source != "SCHEDULED" || d.Token != "ts" {
		t.Fatalf("waiting scheduled row = %+v", d)
	}
	pushMarkDue(t, h, d)
	h.SetStatus(t, id, "RUNNING")
	pushClearResumed(t, h)
	h.SetStatus(t, id, "COMPLETED")
	d = pushDueTask(t, h, id)
	if d == nil || d.State != "COMPLETED" || d.WorkflowID != "ns--p--digest" {
		t.Fatalf("completed scheduled row = %+v", d)
	}
}

// A SCHEDULED task with no config (a reminder's) is never read.
func pushScheduledWithoutTarget(t *testing.T, h CompanionPushHarness) {
	id := uniqueID("pschednone")
	h.SeedTask(t, id, "push-p", "SCHEDULED", "COMPLETED")
	if pushDueTask(t, h, id) != nil {
		t.Fatal("a scheduled task without a target is due")
	}
}

// A scheduled run's write actions are pushed too.
func pushScheduledActions(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	task := uniqueID("pschedact")
	h.SeedTask(t, task, "push-p", "SCHEDULED", "COMPLETED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: task, URL: "https://hooks.example/sa", Token: "t3"})
	a := pushStageAction(t, h, task, "reply")
	if _, err := h.Actions.PromoteStaged(ctx, task); err != nil {
		t.Fatal(err)
	}
	d := pushDueAction(t, h, a.ActionID)
	if d == nil || d.State != "pending_approval" || d.URL == "" || d.Token != "t3" {
		t.Fatalf("scheduled action due = %+v", d)
	}
}

// pushMarkDue marks a due row with its recorded name, as the pusher does.
func pushMarkDue(t *testing.T, h CompanionPushHarness, d *persistence.TaskPushDue) {
	t.Helper()
	if ok, err := h.Outbox.MarkTaskPushed(context.Background(), d.TaskID, d.PushedState, d.PushedName); err != nil || !ok {
		t.Fatalf("mark %s: %v %v", d.PushedName, ok, err)
	}
}

func pushClearResumed(t *testing.T, h CompanionPushHarness) {
	t.Helper()
	if _, err := h.Outbox.ClearResumedSteeringPushes(context.Background()); err != nil {
		t.Fatalf("clear: %v", err)
	}
}

// GitHub #1114 part 1 (push design, amendment 2026-12-15): a question is
// pushed once, a second question again, a park without a question once per
// park (step 1b clears the name when the task resumes), and the terminal
// state still follows.
func pushWaitingPerQuestion(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pwait")
	h.SeedTask(t, id, "push-p", "COMPANION", "RUNNING")
	if err := h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/w"}); err != nil {
		t.Fatal(err)
	}
	h.SetStatus(t, id, "AWAITING_INPUT")
	q1 := h.SetCheckpoint(t, id, "q1")
	d := pushDueTask(t, h, id)
	if d == nil || d.State != "input-required" || d.PushedName != "input-required:"+q1 || d.CheckpointID != q1 {
		t.Fatalf("first question: due = %+v", d)
	}
	pushMarkDue(t, h, d)
	pushClearResumed(t, h) // still waiting: nothing to clear
	if pushDueTask(t, h, id) != nil {
		t.Fatal("the same question is pushed once")
	}
	q2 := h.SetCheckpoint(t, id, "q2")
	d = pushDueTask(t, h, id)
	if d == nil || d.PushedName != "input-required:"+q2 || d.CheckpointID != q2 {
		t.Fatalf("second question: due = %+v", d)
	}
	pushMarkDue(t, h, d)
	// Resume, then park without a question, twice, with a pass between.
	for i := 0; i < 2; i++ {
		h.SetCheckpoint(t, id, "")
		h.SetStatus(t, id, "RUNNING")
		pushClearResumed(t, h)
		if pushDueTask(t, h, id) != nil {
			t.Fatal("a running task is not due, and clearing sends nothing")
		}
		h.SetStatus(t, id, "AWAITING_INPUT")
		d = pushDueTask(t, h, id)
		if d == nil || d.State != "input-required" || d.PushedName != "input-required" || d.CheckpointID != "" {
			t.Fatalf("park %d without a question: due = %+v", i+1, d)
		}
		pushMarkDue(t, h, d)
	}
	h.SetStatus(t, id, "COMPLETED")
	d = pushDueTask(t, h, id)
	if d == nil || d.State != "COMPLETED" || d.PushedName != "COMPLETED" {
		t.Fatalf("terminal after a steering push: due = %+v", d)
	}
}

func pushApprovalRequired(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pappr")
	h.SeedTask(t, id, "push-p", "COMPANION", "AWAITING_APPROVAL")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/a"})
	d := pushDueTask(t, h, id)
	if d == nil || d.State != "approval-required" || d.PushedName != "approval-required" {
		t.Fatalf("due = %+v", d)
	}
	pushMarkDue(t, h, d)
	if pushDueTask(t, h, id) != nil {
		t.Fatal("an approval wait is pushed once")
	}
	other := uniqueID("pappr-a2a")
	h.SeedTask(t, other, "push-p", "A2A", "AWAITING_APPROVAL")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: other, URL: "https://hooks.example/b"})
	if pushDueTask(t, h, other) != nil {
		t.Fatal("a non-companion task is not due")
	}
}

func pushWaitingSortsFirst(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	done, wait := uniqueID("psort-done"), uniqueID("psort-wait")
	h.SeedTask(t, done, "push-p", "COMPANION", "COMPLETED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: done, URL: "https://hooks.example/d"})
	h.SeedTask(t, wait, "push-p", "COMPANION", "AWAITING_INPUT")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: wait, URL: "https://hooks.example/w"})
	due, err := h.Outbox.DueTaskPushes(context.Background(), 1_000_000) // unbounded, as pushDueTask (#374)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, d := range due {
		at[d.TaskID] = i
	}
	iw, okw := at[wait]
	id, okd := at[done]
	if !okw || !okd || iw > id {
		t.Fatalf("waiting row at %d (%v), terminal row at %d (%v): a question must not wait behind completions", iw, okw, id, okd)
	}
}

func pushDueTask(t *testing.T, h CompanionPushHarness, taskID string) *persistence.TaskPushDue {
	t.Helper()
	// An unbounded page (#374): the row sorts last by created_at among due pushes earlier tests left, so a fixed page could miss it.
	due, err := h.Outbox.DueTaskPushes(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	for i := range due {
		if due[i].TaskID == taskID {
			return &due[i]
		}
	}
	return nil
}

func pushTaskDueOnce(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("ptask")
	h.SeedTask(t, id, "push-p", "COMPANION", "RUNNING")
	if err := h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/x", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if pushDueTask(t, h, id) != nil {
		t.Fatal("a running task is not due")
	}
	h.SetStatus(t, id, "COMPLETED")
	d := pushDueTask(t, h, id)
	if d == nil || d.State != "COMPLETED" || d.URL != "https://hooks.example/x" || d.Token != "tok" || d.ProjectID != "push-p" {
		t.Fatalf("due = %+v", d)
	}
	if d.PushedName != "COMPLETED" || d.CheckpointID != "" {
		t.Fatalf("a terminal row's recorded name is its status: %+v", d)
	}
	ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, d.PushedName)
	if err != nil || !ok {
		t.Fatalf("mark: %v %v", ok, err)
	}
	if pushDueTask(t, h, id) != nil {
		t.Fatal("still due after it was marked")
	}
}

func pushTaskNotDue(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	a2a := uniqueID("pa2a")
	h.SeedTask(t, a2a, "push-p", "A2A", "COMPLETED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: a2a, URL: "https://hooks.example/a"})
	noCfg := uniqueID("pnocfg")
	h.SeedTask(t, noCfg, "push-p", "COMPANION", "FAILED")
	if pushDueTask(t, h, a2a) != nil {
		t.Fatal("an A2A task is served by the A2A pusher, not the outbox")
	}
	if pushDueTask(t, h, noCfg) != nil {
		t.Fatal("a task without a push config is not due")
	}
}

func pushMarkIsCAS(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	id := uniqueID("pcas")
	h.SeedTask(t, id, "push-p", "COMPANION", "CANCELLED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/c"})
	d := pushDueTask(t, h, id)
	if d == nil {
		t.Fatal("not due")
	}
	if ok, _ := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, "CANCELLED"); !ok {
		t.Fatal("first mark lost")
	}
	if ok, _ := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, "CANCELLED"); ok {
		t.Fatal("a second mark with a stale prev must not win")
	}
}

func pushStageAction(t *testing.T, h CompanionPushHarness, taskID, kind string) *persistence.BrokerAction {
	t.Helper()
	now := time.Now().UTC()
	a := &persistence.BrokerAction{
		ActionID: uniqueID("pact"), ProjectID: "push-p", TaskID: taskID, ActionKind: kind, Tool: "mcp__w__send",
		ArgsJSON: []byte(`{}`), ArgsSHA256: "h", Status: persistence.BrokerActionStaged,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if _, err := h.Actions.Stage(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func pushDueAction(t *testing.T, h CompanionPushHarness, actionID string) *persistence.ActionPushDue {
	t.Helper()
	// An unbounded page (#374): the row sorts last by created_at among due pushes earlier tests left, so a fixed page could miss it.
	due, err := h.Outbox.DueActionPushes(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	for i := range due {
		if due[i].ActionID == actionID {
			return &due[i]
		}
	}
	return nil
}

func pushActionsFrontNames(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	task := uniqueID("pacttask")
	h.SeedTask(t, task, "push-p", "COMPANION", "COMPLETED")
	_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: task, URL: "https://hooks.example/act", Token: "t2"})
	a := pushStageAction(t, h, task, "reply")
	if pushDueAction(t, h, a.ActionID) != nil {
		t.Fatal("staged is not pushable")
	}
	if _, err := h.Actions.PromoteStaged(ctx, task); err != nil {
		t.Fatal(err)
	}
	d := pushDueAction(t, h, a.ActionID)
	if d == nil || d.State != "pending_approval" || d.Action != "reply" || d.TaskID != task || d.URL == "" || d.Token != "t2" {
		t.Fatalf("pending due = %+v", d)
	}
	if ok, _ := h.Outbox.MarkActionPushed(ctx, a.ActionID, d.PushedState, d.State); !ok {
		t.Fatal("mark lost")
	}
	if pushDueAction(t, h, a.ActionID) != nil {
		t.Fatal("pending_approval pushed twice")
	}
	if err := h.Actions.Approve(ctx, a.ActionID, "h", "op", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := pushDueAction(t, h, a.ActionID); d == nil || d.State != "approved" {
		t.Fatalf("approved due = %+v", d)
	}
	// executing is not pushable: the claim leaves pushed_state behind until
	// the terminal write.
	if ok, _ := h.Actions.ClaimForExecution(ctx, a.ActionID, time.Now().UTC()); !ok {
		t.Fatal("claim")
	}
	if d := pushDueAction(t, h, a.ActionID); d != nil {
		t.Fatalf("executing is not pushable, got %+v", d)
	}
	if err := h.Actions.Finish(ctx, a.ActionID, persistence.BrokerActionUnknown, persistence.BrokerOutcomeTimeout, []byte(`{}`), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := pushDueAction(t, h, a.ActionID); d == nil || d.State != "unknown" {
		t.Fatalf("unknown due = %+v", d)
	}
	// A resolve written from another process is due on the next pass.
	if err := h.Actions.Resolve(ctx, a.ActionID, persistence.BrokerActionExecuted, "op", []byte(`{}`), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := pushDueAction(t, h, a.ActionID); d == nil || d.State != "executed" {
		t.Fatalf("resolved due = %+v", d)
	}
}

func pushActionWithoutConfig(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	task := uniqueID("pnocfgtask")
	h.SeedTask(t, task, "push-p", "COMPANION", "COMPLETED")
	a := pushStageAction(t, h, task, "reply")
	_, _ = h.Actions.PromoteStaged(ctx, task)
	d := pushDueAction(t, h, a.ActionID)
	if d == nil || d.URL != "" {
		t.Fatalf("an action without a config is due with no URL, so it can be marked: %+v", d)
	}
	a2aTask := uniqueID("pa2aact")
	h.SeedTask(t, a2aTask, "push-p", "A2A", "COMPLETED")
	b := pushStageAction(t, h, a2aTask, "reply")
	_, _ = h.Actions.PromoteStaged(ctx, a2aTask)
	if pushDueAction(t, h, b.ActionID) != nil {
		t.Fatal("an A2A task's actions are never pushed by the outbox")
	}
}

// GitHub #1257: a task closed while it waits tells its subscriber that it
// ended; a task whose end was told is closed later without a second notice.
func pushClosed(t *testing.T, h CompanionPushHarness) {
	ctx := context.Background()
	for _, source := range []string{"COMPANION", "SCHEDULED"} {
		id := uniqueID("pclosed")
		h.SeedTask(t, id, "push-p", source, "AWAITING_INPUT")
		_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/c"})
		d := pushDueTask(t, h, id)
		if d == nil {
			t.Fatal("the question is due")
		}
		pushMarkDue(t, h, d)
		h.SetStatus(t, id, "CLOSED")
		if d = pushDueTask(t, h, id); d == nil || d.State != "CLOSED" {
			t.Fatalf("%s: closing a waiting task is due, got %+v", source, d)
		}
		pushMarkDue(t, h, d)
		if pushDueTask(t, h, id) != nil {
			t.Fatal("the close is pushed once")
		}
	}
	for end, source := range map[string]string{"COMPLETED": "COMPANION", "FAILED": "SCHEDULED", "CANCELLED": "COMPANION"} {
		for _, prefix := range []string{"", persistence.PushAbandonedPrefix} {
			id := uniqueID("pclosed-after")
			h.SeedTask(t, id, "push-p", source, end)
			_ = h.Configs.Set(ctx, persistence.A2APushConfig{TaskID: id, URL: "https://hooks.example/c"})
			d := pushDueTask(t, h, id)
			if d == nil {
				t.Fatalf("%s is due", end)
			}
			if ok, err := h.Outbox.MarkTaskPushed(ctx, id, d.PushedState, prefix+d.PushedName); err != nil || !ok {
				t.Fatalf("mark: %v %v", ok, err)
			}
			h.SetStatus(t, id, "CLOSED")
			if d := pushDueTask(t, h, id); d != nil {
				t.Fatalf("closing a task told as %q sends %+v", prefix+end, d)
			}
		}
	}
}
