package repotest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// MissionHarness is one driver's view for the missions suite (GitHub #1230).
type MissionHarness struct {
	DB    *sql.DB
	Usage persistence.TaskLLMUsageRepository
	Steps persistence.ExecutionStepOutcomeRepository
	// On builds a mission repository over any handle, for a hook between two of
	// its statements.
	On func(persistence.DBTX) persistence.MissionRepository
	// Tasks builds a task repository over the pool or over a transaction.
	Tasks func(persistence.DBTX) persistence.TaskRepository
}

// RunMissionSuite pins what the missions design (2026-12-23, section 10)
// promises about storage: who wakes, the fence, the one rule for every task
// that carries a mission's id, the events, and the cap on running tasks.
func RunMissionSuite(t *testing.T, repo persistence.MissionRepository, h MissionHarness) {
	for name, f := range map[string]func(*testing.T, *missionFixture){
		"Wake_rules":                             missionWakeRules,
		"A_claim_rechecks_that_it_is_due":        missionClaimRecheck,
		"A_failure_waits_for_its_continuation":   missionFailureDelay,
		"Longest_waiting_first":                  missionWakeOrder,
		"A_turn_that_lost_the_mission_is_fenced": missionFence,
		"Pause_fences_for_good":                  missionPause,
		"Append_consumes_events_once":            missionAppend,
		"An_edit_changes_only_what_it_names":     missionEdit,
		"An_edit_over_a_newer_one_is_refused":    missionEditGuard,
		"Every_projects_missions":                missionListAll,
		"Usage_by_task_and_who_pays":             missionUsage,
		"Children_inherit_and_obey_stop":         missionInherit,
		"Stop_while_a_creation_is_under_way":     missionStopRace,
		"Own_turn_creation_needs_the_turn":       missionTurnCreate,
		"Five_open_tasks":                        missionTaskCap,
		"Daily_limit_counts_descendants":         missionDaily,
		"Events_of_own_tasks":                    missionEvents,
		"An_event_commits_with_its_status":       missionEventAtomic,
		"Two_running_tasks_for_all_missions":     missionLeaseCap,
		"Notice_stays_unsent_until_marked":       missionNotice,
		"Chats_that_talk_to_a_mission":           missionChats,
		"An_answer_is_owed_to_a_chat":            missionChatReplies,
		"Reports":                                missionReports,
		"Switches_for_notices":                   missionNoticeSwitches,
		"The_switch_for_job_results":             missionJobResults,
		"A_message_ends_the_pause_of_a_failure":  missionFailurePause,
		"A_job_that_lacks_its_dependencies":      missionLacksDependencies,
		"A_switch_has_a_check_of_its_own":        missionSwitchGuard,
		"The_choice_how_reports_arrive":          missionReportMode,
		"Operator_message_refused_when_stopped":  missionOperatorMessage,
		"Sources_go_to_new_tasks":                missionSourcesCopied,
		"What_the_daemon_gave_a_task":            missionOutside,
		"Sources_of_a_task_tree":                 missionTreeSources,
		"Summary_changes_as_one":                 missionSummary,
		"Observed_sources":                       observedSources,
		"Subtask_sources":                        subtaskSources,
		"Write_judgments":                        writeJudgments,
		"Hash_only_texts":                        hashOnlyTexts,
		"Called_work_in_another_project":         missionCalledWork,
	} {
		t.Run(name, func(t *testing.T) { f(t, newMissionFixture(t, repo, h)) })
	}
}

type missionFixture struct {
	MissionHarness
	Missions persistence.MissionRepository
	ctx      context.Context
	tasks    persistence.TaskRepository
	project  string
	now      time.Time
	n        int
}

func newMissionFixture(t *testing.T, repo persistence.MissionRepository, h MissionHarness) *missionFixture {
	f := &missionFixture{MissionHarness: h, Missions: repo, ctx: context.Background(), tasks: h.Tasks(h.DB),
		project: persistence.GenerateID("p1230"), now: time.Now().UTC().Truncate(time.Millisecond)}
	// The integration database is shared, and a claim looks at every mission.
	clean := func() {
		for _, q := range []string{`DELETE FROM task_llm_usage WHERE project_id LIKE 'p1230%'`,
			`DELETE FROM tasks WHERE project_id LIKE 'p1230%'`, `DELETE FROM mission_events`, `DELETE FROM mission_messages`, `DELETE FROM missions`} {
			if _, err := h.DB.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
	return f
}

func (f *missionFixture) mission(t *testing.T) *persistence.Mission {
	t.Helper()
	m := &persistence.Mission{ID: persistence.GenerateID("msn"), ProjectID: f.project, Charter: "do it", Model: "m1",
		Status: persistence.MissionActive, NextWakeAt: &f.now, DailyTokenLimit: 1000, NotifyNeeds: true, CreatedBy: "user:u1", CreatedAt: f.now}
	if err := f.Missions.Create(f.ctx, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *missionFixture) claim(t *testing.T, at time.Time) *persistence.Mission {
	t.Helper()
	m, err := f.Missions.ClaimDue(f.ctx, at, at.Add(2*time.Minute))
	if errors.Is(err, persistence.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *missionFixture) endTurn(t *testing.T, m *persistence.Mission, end persistence.MissionTurnEnd) {
	t.Helper()
	if err := f.Missions.EndTurn(f.ctx, m.ID, m.TurnNo, end); err != nil {
		t.Fatal(err)
	}
}

func (f *missionFixture) newTask(mission, parent string) *persistence.Task {
	f.n++
	task := &persistence.Task{ID: persistence.GenerateID("task"), ProjectID: f.project, Status: persistence.TaskStatusQueued,
		CreationSource: persistence.TaskCreationSourceAutonomous, Payload: []byte(`{}`), Priority: f.n}
	if mission != "" {
		task.MissionID = &mission
	}
	if parent != "" {
		task.ParentTaskID = &parent
		task.CreationSource = persistence.TaskCreationSourceDelegation
	}
	return task
}

func (f *missionFixture) create(t *testing.T, task *persistence.Task) *persistence.Task {
	t.Helper()
	if err := f.tasks.Create(f.ctx, task); err != nil {
		t.Fatal(err)
	}
	return task
}

func (f *missionFixture) move(t *testing.T, id string, to persistence.TaskStatus) {
	t.Helper()
	if err := f.tasks.UpdateStatus(f.ctx, id, to); err != nil {
		t.Fatal(err)
	}
}

func (f *missionFixture) events(t *testing.T, id string) []persistence.MissionEvent {
	t.Helper()
	evs, err := f.Missions.PendingEvents(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func (f *missionFixture) taskCount(t *testing.T, mission string) int {
	t.Helper()
	rows, err := f.tasks.List(f.ctx, persistence.TaskFilter{MissionID: &mission})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func missionWakeRules(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	if got := f.claim(t, f.now.Add(-time.Second)); got != nil {
		t.Fatal("woken before its wake time")
	}
	got := f.claim(t, f.now)
	if got == nil || got.ID != m.ID || got.TurnNo != 1 || got.Charter != "do it" || got.Model != "m1" || got.CreatedBy != "user:u1" {
		t.Fatalf("claimed %+v", got)
	}
	if f.claim(t, f.now) != nil {
		t.Fatal("two turns at once")
	}
	// A lease that ran out is an interrupted turn: due without an event.
	got = f.claim(t, f.now.Add(2*time.Minute))
	if got == nil || got.TurnNo != 2 {
		t.Fatalf("interrupted turn not taken over: %+v", got)
	}
	later := f.now.Add(time.Hour)
	f.endTurn(t, got, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &later, NotBefore: &later})
	task := f.create(t, f.newTask(m.ID, ""))
	f.move(t, task.ID, persistence.TaskStatusCompleted)
	if f.claim(t, f.now.Add(30*time.Minute)) != nil {
		t.Fatal("an event woke a mission that is asleep until later")
	}
	got = f.claim(t, later)
	if got == nil {
		t.Fatal("not due after its sleep")
	}
	// WAITING_OPERATOR: a task event does not wake it, the operator does.
	f.endTurn(t, got, persistence.MissionTurnEnd{Status: persistence.MissionWaitingOperator, NextWakeAt: &f.now})
	if f.claim(t, later) != nil {
		t.Fatal("a task event or a wake time woke a mission that waits for the operator")
	}
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "go on", later); err != nil {
		t.Fatal(err)
	}
	got = f.claim(t, later)
	if got == nil || got.Status != persistence.MissionActive {
		t.Fatalf("the operator's message did not wake it: %+v", got)
	}
}

// beforeClaim runs a hook between ClaimDue's read and its update.
type beforeClaim struct {
	*sql.DB
	hook func()
}

func (b *beforeClaim) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if b.hook != nil {
		hook := b.hook
		b.hook = nil
		hook()
	}
	return b.DB.ExecContext(ctx, query, args...)
}

// A second leader reads a mission whose lease ran out; before it claims, the
// old turn ends. The turn number is the same, so what the end stored decides.
func missionClaimRecheck(t *testing.T, f *missionFixture) {
	later := f.now.Add(time.Hour)
	for name, end := range map[string]persistence.MissionTurnEnd{
		"a question": {Status: persistence.MissionWaitingOperator, Notice: "which one?"},
		"a sleep":    {Status: persistence.MissionActive, NextWakeAt: &later, NotBefore: &later},
	} {
		m := f.mission(t)
		turn := f.claim(t, f.now)
		at := f.now.Add(3 * time.Minute)
		second := f.On(&beforeClaim{DB: f.DB, hook: func() { f.endTurn(t, turn, end) }})
		if got, err := second.ClaimDue(f.ctx, at, at.Add(time.Minute)); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("%s: claimed %+v (%v)", name, got, err)
		}
		got, err := f.Missions.Get(f.ctx, m.ID)
		if err != nil || got.Status != end.Status || got.TurnNo != 1 {
			t.Fatalf("%s: the claim changed the mission: %+v (%v)", name, got, err)
		}
		if _, err := f.Missions.Stop(f.ctx, m.ID, at); err != nil {
			t.Fatal(err)
		}
	}
}

// A failure wakes the mission only after the delay; other ends do at once.
func missionFailureDelay(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	idle := f.now.Add(24 * time.Hour)
	f.endTurn(t, f.claim(t, f.now), persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &idle})
	f.move(t, f.create(t, f.newTask(m.ID, "")).ID, persistence.TaskStatusFailed)
	if got := f.claim(t, time.Now().UTC()); got != nil {
		t.Fatalf("woken by a failure that may still get its continuation: %+v", got)
	}
	got := f.claim(t, time.Now().UTC().Add(persistence.MissionFailedEventDelay+time.Second))
	if got == nil {
		t.Fatal("the failure never woke the mission")
	}
}

func missionWakeOrder(t *testing.T, f *missionFixture) {
	a, b := f.mission(t), f.mission(t)
	old := f.now.Add(-time.Hour)
	for _, m := range []*persistence.Mission{a, b} {
		got := f.claim(t, f.now)
		end := persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &f.now}
		if got.ID == b.ID {
			end.NextWakeAt = &old
		}
		f.endTurn(t, got, end)
		_ = m
		if got.ID == b.ID {
			break
		}
		// keep a asleep while b takes its first turn
		if _, err := f.Missions.Pause(f.ctx, a.ID, f.now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Missions.Resume(f.ctx, a.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if got := f.claim(t, f.now); got == nil || got.ID != b.ID {
		t.Fatalf("claimed %+v, want %s, which waits an hour", got, b.ID)
	}
}

func missionFence(t *testing.T, f *missionFixture) {
	f.mission(t)
	first := f.claim(t, f.now)
	second := f.claim(t, f.now.Add(3*time.Minute))
	msg := []persistence.MissionMessage{{Kind: persistence.MissionMessageAssistant, Content: "late", CreatedAt: f.now}}
	for what, err := range map[string]error{
		"append": f.Missions.Append(f.ctx, first.ID, first.TurnNo, msg, nil),
		"renew":  f.Missions.RenewLease(f.ctx, first.ID, first.TurnNo, f.now.Add(time.Hour)),
		"end":    f.Missions.EndTurn(f.ctx, first.ID, first.TurnNo, persistence.MissionTurnEnd{Status: persistence.MissionPaused, Messages: msg, Notice: "x"}),
	} {
		if !errors.Is(err, persistence.ErrMissionFenced) {
			t.Errorf("%s by a turn that lost the mission: %v", what, err)
		}
	}
	msgs, err := f.Missions.Messages(f.ctx, first.ID)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("a fenced turn wrote %v (%v)", msgs, err)
	}
	got, _ := f.Missions.Get(f.ctx, first.ID)
	if got.Status != persistence.MissionActive || got.Notice != "" || got.TurnNo != second.TurnNo {
		t.Fatalf("a fenced turn changed the mission: %+v", got)
	}
}

func missionPause(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	if ok, err := f.Missions.Pause(f.ctx, m.ID, f.now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if f.claim(t, f.now.Add(time.Hour)) != nil {
		t.Fatal("a paused mission was woken")
	}
	if ok, err := f.Missions.Resume(f.ctx, m.ID, f.now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, nil, nil); !errors.Is(err, persistence.ErrMissionFenced) {
		t.Fatalf("the turn from before the pause writes again after the resume: %v", err)
	}
	if f.claim(t, f.now) == nil {
		t.Fatal("no turn after the resume")
	}
	if ok, err := f.Missions.Stop(f.ctx, m.ID, f.now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for _, change := range []func(context.Context, string, time.Time) (bool, error){f.Missions.Pause, f.Missions.Resume, f.Missions.Stop} {
		if ok, err := change(f.ctx, m.ID, f.now); ok || err != nil {
			t.Fatalf("a stopped mission changed: %v %v", ok, err)
		}
	}
}

func missionAppend(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "hello", f.now); err != nil {
		t.Fatal(err)
	}
	evs := f.events(t, m.ID)
	if len(evs) != 1 || evs[0].Kind != persistence.MissionEventOperator || evs[0].Text != "hello" {
		t.Fatalf("events %+v", evs)
	}
	for i, msg := range []persistence.MissionMessage{
		{Kind: persistence.MissionMessageOperator, Content: "hello", CreatedAt: f.now},
		{Kind: persistence.MissionMessageAssistant, ToolCalls: `[{"id":"c1"}]`, CreatedAt: f.now},
		{Kind: persistence.MissionMessageTool, ToolCallID: "c1", Content: "done", CreatedAt: f.now},
		{Kind: persistence.MissionMessageJudge, Content: "the operator's own words", CreatedAt: f.now},
	} {
		var consumed []int64
		if i == 0 {
			consumed = []int64{evs[0].ID}
		}
		if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, []persistence.MissionMessage{msg}, consumed); err != nil {
			t.Fatal(err)
		}
	}
	if left := f.events(t, m.ID); len(left) != 0 {
		t.Fatalf("event not consumed: %+v", left)
	}
	msgs, err := f.Missions.Messages(f.ctx, m.ID)
	if err != nil || len(msgs) != 4 || msgs[3].Kind != persistence.MissionMessageJudge || msgs[2].Seq != 3 || msgs[2].ToolCallID != "c1" || msgs[1].ToolCalls == "" || !msgs[0].CreatedAt.Equal(f.now) {
		t.Fatalf("messages %+v (%v)", msgs, err)
	}
}

func missionInherit(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	top := f.create(t, f.newTask(m.ID, ""))
	child := f.create(t, f.newTask("", top.ID))
	grandchild := f.create(t, f.newTask("", child.ID))
	got, err := f.tasks.Get(f.ctx, grandchild.ID)
	if err != nil || got.MissionID == nil || *got.MissionID != m.ID {
		t.Fatalf("a grandchild does not carry the mission: %+v %v", got, err)
	}
	fork := f.newTask("", top.ID)
	fork.CreationSource = persistence.TaskCreationSourceFork
	if f.create(t, fork); fork.MissionID != nil {
		t.Fatal("an operator's fork joined the mission")
	}
	if _, err := f.Missions.Stop(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.tasks.Create(f.ctx, f.newTask("", child.ID)); !errors.Is(err, persistence.ErrMissionStopped) {
		t.Fatalf("a child of a stopped mission: %v", err)
	}
	if n := f.taskCount(t, m.ID); n != 3 {
		t.Fatalf("%d tasks, want 3", n)
	}
	other := f.newTask("", "")
	other.MissionID, other.ProjectID = &m.ID, f.project+"-other"
	if err := f.tasks.Create(f.ctx, other); err == nil {
		t.Fatal("a task in another project joined the mission")
	}
}

// missionStopRace: the creation has passed the check and is not committed
// when the stop starts. The stop waits for the row, so the pass over the
// open tasks that follows it finds the task.
func missionStopRace(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	top := f.create(t, f.newTask(m.ID, ""))
	tx, err := f.DB.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	child := f.newTask("", top.ID)
	if err := f.Tasks(tx).Create(f.ctx, child); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() {
		_, err := f.Missions.Stop(f.ctx, m.ID, f.now)
		stopped <- err
	}()
	select {
	case err := <-stopped:
		_ = tx.Rollback()
		t.Fatalf("the stop did not wait for the creation under way (%v)", err)
	case <-time.After(100 * time.Millisecond): // a stop that does not wait fails above
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if n := f.taskCount(t, m.ID); n != 2 {
		t.Fatalf("after the stop %d tasks are visible, want 2: one would stay open", n)
	}
	open, err := f.Missions.StoppedOpenTasks(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{top.ID, child.ID} {
		if !slices.Contains(open, id) {
			t.Fatalf("a stop has to cancel %s, the list says %v", id, open)
		}
	}
	f.move(t, top.ID, persistence.TaskStatusCancelled)
	if open, err = f.Missions.StoppedOpenTasks(f.ctx); err != nil || slices.Contains(open, top.ID) {
		t.Fatalf("an ended task is still listed: %v %v", open, err)
	}
}

func missionTurnCreate(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	task := f.newTask(m.ID, "")
	task.MissionTurn = turn.TurnNo
	f.create(t, task)
	f.claim(t, f.now.Add(3*time.Minute)) // another leader took it
	late := f.newTask(m.ID, "")
	late.MissionTurn = turn.TurnNo
	if err := f.tasks.Create(f.ctx, late); !errors.Is(err, persistence.ErrMissionFenced) {
		t.Fatalf("a turn that lost the mission created a task: %v", err)
	}
	got, _ := f.Missions.Get(f.ctx, m.ID)
	if f.taskCount(t, m.ID) != 1 || got.TasksCreated != 1 {
		t.Fatalf("tasks %d, counted %d, want 1", f.taskCount(t, m.ID), got.TasksCreated)
	}
}

func missionTaskCap(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	var top *persistence.Task
	for i := 0; i < persistence.MissionMaxOpenTasks; i++ {
		top = f.create(t, f.newTask(m.ID, ""))
	}
	if err := f.tasks.Create(f.ctx, f.newTask(m.ID, "")); !errors.Is(err, persistence.ErrMissionTaskCap) {
		t.Fatalf("a sixth open task: %v", err)
	}
	f.create(t, f.newTask("", top.ID)) // the cap is on the mission's own tasks
	f.move(t, top.ID, persistence.TaskStatusCompleted)
	f.create(t, f.newTask(m.ID, ""))
}

func missionDaily(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	top := f.create(t, f.newTask(m.ID, ""))
	child := f.create(t, f.newTask("", top.ID))
	use := func(task, session string, at time.Time, u persistence.TaskLLMUsage) {
		u.ID, u.ProjectID, u.Role, u.Model, u.RecordedAt = persistence.GenerateID("use"), f.project, "r", "m", at
		u.StepID, u.Source = "s", "workflow_step"
		if task != "" {
			u.TaskID = &task
		}
		if session != "" {
			u.SessionID = &session
		}
		if err := f.Usage.Record(f.ctx, &u); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	use(child.ID, "", now, persistence.TaskLLMUsage{PromptTokens: 100, CompletionTokens: 20, CacheReadTokens: 300, CacheCreationTokens: 5})
	use("", m.ID, now, persistence.TaskLLMUsage{PromptTokens: 400})
	use(child.ID, "", now.Add(-25*time.Hour), persistence.TaskLLMUsage{PromptTokens: 5000})
	use("", "someone-else", now, persistence.TaskLLMUsage{PromptTokens: 5000})
	if n, err := f.Missions.TokensToday(f.ctx, m.ID, now); err != nil || n != 825 {
		t.Fatalf("tokens today %d (%v), want 825", n, err)
	}
	f.create(t, f.newTask("", child.ID))
	use(child.ID, "", now, persistence.TaskLLMUsage{PromptTokens: 175})
	if err := f.Missions.CheckDailyLimit(f.ctx, m.ID, now); !errors.Is(err, persistence.ErrMissionDailyLimit) {
		t.Fatalf("1000 of 1000 tokens used: %v", err)
	}
	if err := f.Missions.CheckDailyLimit(f.ctx, m.ID, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("a new day: %v", err)
	}
	for _, task := range []*persistence.Task{f.newTask(m.ID, ""), f.newTask("", child.ID)} {
		if err := f.tasks.Create(f.ctx, task); !errors.Is(err, persistence.ErrMissionDailyLimit) {
			t.Fatalf("a task over the daily limit: %v", err)
		}
	}
}

func missionEvents(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	top := f.create(t, f.newTask(m.ID, ""))
	child := f.create(t, f.newTask("", top.ID))
	f.move(t, child.ID, persistence.TaskStatusFailed)
	f.move(t, top.ID, persistence.TaskStatusRunning)
	if evs := f.events(t, m.ID); len(evs) != 0 {
		t.Fatalf("a task further down, or a start, made events: %+v", evs)
	}
	// A task that asks twice makes two events; a rewrite of the same status none.
	want := []persistence.TaskStatus{persistence.TaskStatusAwaitingInput, persistence.TaskStatusAwaitingInput,
		persistence.TaskStatusAwaitingExternal, persistence.TaskStatusPaused, persistence.TaskStatusAwaitingApproval,
		persistence.TaskStatusFailed, persistence.TaskStatusCompleted, persistence.TaskStatusCancelled, persistence.TaskStatusClosed}
	for _, to := range want {
		f.move(t, top.ID, to)
		f.move(t, top.ID, to)
		f.move(t, top.ID, persistence.TaskStatusQueued)
	}
	// A continuation is the mission's own work under a parent that ended.
	cont := f.newTask("", top.ID)
	cont.CreationSource = persistence.TaskCreationSourceCheckpoint
	f.create(t, cont)
	f.move(t, cont.ID, persistence.TaskStatusCompleted)
	deep := f.newTask("", child.ID)
	deep.CreationSource = persistence.TaskCreationSourceCheckpoint
	f.create(t, deep)
	f.move(t, deep.ID, persistence.TaskStatusCompleted)
	want = append(want, persistence.TaskStatusCompleted)
	evs := f.events(t, m.ID)
	if len(evs) != len(want) {
		t.Fatalf("%d events, want %d: %+v", len(evs), len(want), evs)
	}
	for i, ev := range evs {
		if ev.TaskStatus != want[i] || ev.Kind != persistence.MissionEventTask {
			t.Errorf("event %d: %+v, want %s", i, ev, want[i])
		}
	}
	if evs[len(evs)-1].TaskID != cont.ID {
		t.Errorf("the last event is of %s, want the continuation", evs[len(evs)-1].TaskID)
	}
}

func missionEventAtomic(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	top := f.create(t, f.newTask(m.ID, ""))
	tx, err := f.DB.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Tasks(tx).UpdateStatus(f.ctx, top.ID, persistence.TaskStatusCompleted)
	if rerr := tx.Rollback(); err != nil || rerr != nil {
		t.Fatal(err, rerr)
	}
	if evs := f.events(t, m.ID); len(evs) != 0 {
		t.Fatalf("the status change was rolled back, its event was not: %+v", evs)
	}
}

func missionLeaseCap(t *testing.T, f *missionFixture) {
	a, b := f.mission(t), f.mission(t)
	first := f.create(t, f.newTask(a.ID, ""))
	f.create(t, f.newTask(b.ID, ""))
	third := f.create(t, f.newTask(b.ID, ""))
	plain := f.create(t, f.newTask("", ""))
	lease := func() string {
		got, err := f.tasks.LeaseTask(f.ctx, persistence.LeaseOptions{ProjectID: f.project, LeaseHolder: "h", LeaseDurationSeconds: 60})
		if errors.Is(err, persistence.ErrNoTasksAvailable) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	lease()
	lease()
	if got := lease(); got != plain.ID {
		t.Fatalf("leased %q third, want %s: a third mission task must wait and other work must not", got, plain.ID)
	}
	if got := lease(); got != "" {
		t.Fatalf("leased %q over the cap", got)
	}
	f.move(t, first.ID, persistence.TaskStatusCompleted)
	if got := lease(); got != third.ID {
		t.Fatalf("leased %q after a slot came free, want %s", got, third.ID)
	}
}

func missionNotice(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	f.endTurn(t, turn, persistence.MissionTurnEnd{Status: persistence.MissionWaitingOperator, Notice: "which one?", LimitNoticeDay: "2026-12-23"})
	unsent := func() int {
		rows, err := f.Missions.UnsentNotices(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if unsent() != 1 {
		t.Fatal("a stored question is not listed as unsent")
	}
	if err := f.Missions.MarkNoticeSent(f.ctx, m.ID, "an older question", f.now); err != nil || unsent() != 1 {
		t.Fatal("marking an older notice marked the new one", err)
	}
	if err := f.Missions.MarkNoticeSent(f.ctx, m.ID, "which one?", f.now); err != nil || unsent() != 0 {
		t.Fatal("still unsent", err)
	}
	got, _ := f.Missions.Get(f.ctx, m.ID)
	if got.NoticeSentAt == nil || got.LimitNoticeDay != "2026-12-23" {
		t.Fatalf("%+v", got)
	}
}

func missionOperatorMessage(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	if _, err := f.Missions.Stop(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "x", f.now); !errors.Is(err, persistence.ErrMissionStopped) {
		t.Fatal(err)
	}
	if _, err := f.Missions.Get(f.ctx, fmt.Sprint(m.ID, "-no")); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatal(err)
	}
	rows, err := f.Missions.List(f.ctx, f.project)
	if err != nil || len(rows) != 1 || rows[0].Status != persistence.MissionStopped {
		t.Fatal(rows, err)
	}
}

func missionEdit(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	asleep := f.now.Add(10 * time.Hour)
	turn := f.claim(t, f.now)
	if err := f.Missions.EndTurn(f.ctx, m.ID, turn.TurnNo, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &asleep, NotBefore: &asleep}); err != nil {
		t.Fatal(err)
	}
	entry := func() *persistence.AdminAuditEntry {
		return &persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: m.ID}
	}
	charter, limit := "the new charter", int64(77)
	record := entry()
	if err := f.Missions.Edit(f.ctx, m.ID, persistence.MissionEdit{Charter: &charter, DailyTokenLimit: &limit, Notice: "changed"}, f.now, record); err != nil {
		t.Fatal(err)
	}
	got, err := f.Missions.Get(f.ctx, m.ID)
	if err != nil || got.Charter != charter || got.DailyTokenLimit != limit || got.Model != m.Model || got.NotBefore != nil {
		t.Fatalf("after the edit %+v (%v)", got, err)
	}
	if evs := f.events(t, m.ID); len(evs) != 1 || evs[0].Kind != persistence.MissionEventOperator || evs[0].Text != "changed" {
		t.Fatalf("events %+v", evs)
	}
	var before, after string
	if err := f.DB.QueryRowContext(f.ctx, `SELECT before_state, after_state FROM admin_audit WHERE id = $1`, record.ID).Scan(&before, &after); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, m.Charter) || !strings.Contains(after, charter) || strings.Contains(before+after, "model") {
		t.Fatalf("the record says %s -> %s", before, after)
	}
	// Without its record the change does not happen.
	other := "never"
	if err := f.Missions.Edit(f.ctx, m.ID, persistence.MissionEdit{Charter: &other}, f.now, record); err == nil {
		t.Fatal("an edit without its audit record was accepted")
	}
	if got, err := f.Missions.Get(f.ctx, m.ID); err != nil || got.Charter != charter {
		t.Fatalf("charter %q (%v)", got.Charter, err)
	}
	if f.claim(t, f.now) == nil { // awake at once
		t.Fatal("the edit did not wake the mission")
	}
	if _, err := f.Missions.Stop(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.Missions.Edit(f.ctx, m.ID, persistence.MissionEdit{Charter: &other}, f.now, entry()); !errors.Is(err, persistence.ErrMissionStopped) {
		t.Fatalf("a stopped mission: %v", err)
	}
}

// GitHub #1295: a form filled with old values does not write over a newer edit.
func missionEditGuard(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	edit := func(charter, was string) error {
		return f.Missions.Edit(f.ctx, m.ID, persistence.MissionEdit{Charter: &charter, Was: was, Notice: "changed"}, f.now,
			&persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "ui", Action: "mission.edit", Target: m.ID})
	}
	stored, err := f.Missions.Get(f.ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := stored.Fingerprint()
	if err := edit("first", seen); err != nil {
		t.Fatalf("an edit of what is stored: %v", err)
	}
	if err := edit("second", seen); !errors.Is(err, persistence.ErrMissionChanged) {
		t.Fatalf("an edit of what was there before: %v", err)
	}
	got, err := f.Missions.Get(f.ctx, m.ID)
	if err != nil || got.Charter != "first" {
		t.Fatalf("charter %q (%v)", got.Charter, err)
	}
	if evs := f.events(t, m.ID); len(evs) != 1 {
		t.Fatalf("the refused edit left a message: %+v", evs)
	}
	if err := edit("third", ""); err != nil {
		t.Fatalf("an edit that names no state (REST, the command line): %v", err)
	}
}

func missionListAll(t *testing.T, f *missionFixture) {
	a := f.mission(t)
	f.project = persistence.GenerateID("p1230")
	b := f.mission(t)
	rows, err := f.Missions.ListAll(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range rows {
		seen[m.ID] = true
	}
	if len(rows) != 2 || !seen[a.ID] || !seen[b.ID] {
		t.Fatalf("missions %v, want %s and %s", seen, a.ID, b.ID)
	}
}

// GitHub #1295: what a mission cost, over its whole life, by task; the part a
// self-hosted model would have cost is kept apart, because nobody bills it.
func missionUsage(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	other := f.mission(t)
	task := f.newTask(m.ID, "")
	if err := f.tasks.Create(f.ctx, task); err != nil {
		t.Fatal(err)
	}
	child := f.newTask("", task.ID)
	if err := f.tasks.Create(f.ctx, child); err != nil {
		t.Fatal(err)
	}
	provider := 0.25
	for i, u := range []persistence.TaskLLMUsage{
		{TaskID: &task.ID, CostUSD: 1.5, CostSource: persistence.CostSourceProvider, RecordedAt: f.now},
		{TaskID: &task.ID, CostUSD: 0.5, CostSource: persistence.CostSourceComputed, RecordedAt: f.now.Add(-72 * time.Hour)},
		{TaskID: &child.ID, CostUSD: 4, CostSource: persistence.CostSourceNotional, RecordedAt: f.now},
		{SessionID: &m.ID, CostUSD: 1, CostSource: persistence.CostSourceNotional, ProviderCostUSD: &provider, RecordedAt: f.now},
		{SessionID: &m.ID, CostUSD: 2, RecordedAt: f.now},
		{SessionID: &other.ID, CostUSD: 100, CostSource: persistence.CostSourceProvider, RecordedAt: f.now},
	} {
		u.ID, u.ProjectID, u.Model, u.Role, u.StepID, u.Source = persistence.GenerateID("use"), f.project, "m", "r", fmt.Sprintf("s%d", i), "workflow_step"
		if err := f.Usage.Record(f.ctx, &u); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.Missions.Usage(f.ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]persistence.MissionUsage{}
	for _, r := range rows {
		got[r.TaskID] = r
	}
	want := map[string]persistence.MissionUsage{
		task.ID:  {TaskID: task.ID, BilledUSD: 2},
		child.ID: {TaskID: child.ID, NotionalUSD: 4},
		"":       {BilledUSD: 2.25, NotionalUSD: 0.75},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %+v", rows)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("task %q: %+v, want %+v", id, got[id], w)
		}
	}
}

// What the daemon gives a task from outside is there with the task, once, also
// when the mission has read the same source (GitHub #1260).
func missionOutside(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	src := persistence.MissionSource{Hash: "h1", RequiresReview: true, Sources: []byte(`{"sources":[]}`)}
	if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, []persistence.MissionMessage{{Kind: persistence.MissionMessageEvent,
		Content: "read it", CreatedAt: f.now, Sources: []persistence.MissionSource{src}}}, nil); err != nil {
		t.Fatal(err)
	}
	with := func(srcs ...persistence.MissionSource) *persistence.Task {
		task := f.newTask(m.ID, "")
		task.OutsideSources = srcs
		task.OutsideTexts = []persistence.OutsideText{{Source: "forge_issue o/r#7", Body: "it drips"}}
		return f.create(t, task)
	}
	for _, want := range []struct {
		task *persistence.Task
		n    int
	}{{with(src), 1}, {with(persistence.MissionSource{Hash: "h2", RequiresReview: true, Sources: src.Sources}), 2}} {
		var n int
		if err := f.DB.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM task_inherited_sources WHERE task_id = $1 AND requires_review`, want.task.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want.n {
			t.Fatalf("%d sources stored, want %d", n, want.n)
		}
		texts, err := persistence.NewWriteJudgments(f.DB).Texts(f.ctx, []string{want.task.ID})
		if err != nil || len(texts) != 1 || texts[0].Body != "it drips" {
			t.Fatalf("texts %+v, %v", texts, err)
		}
	}
}

// missionCalledWork: a task of another project joins a mission only below a
// task of the same mission, as a call or as a child of called work (GitHub
// #1308; design 10.20, 2). Limits, stop and usage then cover it.
func missionCalledWork(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	caller := f.create(t, f.newTask(m.ID, ""))
	elsewhere := func(mission, parent, call string) *persistence.Task {
		task := f.newTask(mission, parent)
		task.ProjectID = f.project + "-other"
		if call != "" {
			task.CrossProjectCallID = &call
		}
		return task
	}
	called := f.create(t, elsewhere("", caller.ID, "cpc-1"))
	child := f.create(t, elsewhere("", called.ID, ""))
	for name, task := range map[string]*persistence.Task{"the called task": called, "its child": child} {
		if task.MissionID == nil || *task.MissionID != m.ID {
			t.Fatalf("%s does not carry the mission", name)
		}
	}
	// Until GitHub #1314 no database stored which call a task answers, so no
	// answer ever reached its caller.
	if got, err := f.tasks.Get(f.ctx, called.ID); err != nil || got.CrossProjectCallID == nil || *got.CrossProjectCallID != "cpc-1" {
		t.Fatalf("the called task does not say which call it answers: %+v, %v", got, err)
	}

	other := f.mission(t)
	stranger := f.create(t, f.newTask(other.ID, ""))
	for name, task := range map[string]*persistence.Task{
		"no parent":                      elsewhere(m.ID, "", "cpc-2"),
		"a parent, but no call":          elsewhere("", caller.ID, ""),
		"a parent of another mission":    elsewhere(m.ID, stranger.ID, "cpc-3"),
		"a parent that does not exist":   elsewhere(m.ID, "task-none", "cpc-4"),
		"a call from a third project up": func() *persistence.Task { x := elsewhere("", called.ID, ""); x.ProjectID += "2"; return x }(),
	} {
		if err := f.tasks.Create(f.ctx, task); !errors.Is(err, persistence.ErrMissionStopped) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}

	if _, err := f.Missions.Stop(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	open, err := f.Missions.StoppedOpenTasks(f.ctx)
	if err != nil || !slices.Contains(open, called.ID) || !slices.Contains(open, child.ID) {
		t.Fatalf("a stop does not find the called work: %v %v", open, err)
	}
	if err := f.tasks.Create(f.ctx, elsewhere("", caller.ID, "cpc-5")); !errors.Is(err, persistence.ErrMissionStopped) {
		t.Fatalf("a call after the stop: %v", err)
	}
}

// reportRig is a mission whose turn reports.
type reportRig struct {
	*missionFixture
	m    *persistence.Mission
	turn int64
	noon time.Time
}

func newReportRig(t *testing.T, f *missionFixture) *reportRig {
	m := f.mission(t)
	return &reportRig{missionFixture: f, m: m, turn: f.claim(t, f.now).TurnNo, noon: f.now.Truncate(24 * time.Hour).Add(12 * time.Hour)}
}

func (g *reportRig) add(hash string, seq int64, at time.Time) (*persistence.MissionReport, error) {
	return g.Missions.AddReport(g.ctx, g.turn, persistence.MissionReport{MissionID: g.m.ID, Hash: hash, Body: "text " + hash,
		Outside: hash == "a", MessageSeq: seq, CreatedAt: at}, 2)
}

func (g *reportRig) added(t *testing.T, hash string, seq int64, at time.Time) {
	t.Helper()
	if before, err := g.add(hash, seq, at); before != nil || err != nil {
		t.Fatal(hash, before, err)
	}
}

// waits checks the hashes that wait to be sent.
func (g *reportRig) waits(t *testing.T, since time.Time, want string) []persistence.MissionReport {
	t.Helper()
	rows, err := g.Missions.WaitingReports(g.ctx, since)
	got := ""
	for _, r := range rows {
		got += r.Hash
	}
	if err != nil || got != want {
		t.Fatalf("waiting %q, want %q (%v)", got, want, err)
	}
	return rows
}

func (g *reportRig) mode(t *testing.T, to string) {
	t.Helper()
	if err := g.Missions.Edit(g.ctx, g.m.ID, persistence.MissionEdit{ReportMode: &to}, g.now, &persistence.AdminAuditEntry{
		ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: g.m.ID}); err != nil {
		t.Fatal(err)
	}
}

// GitHub #1348: a report belongs to the turn that holds the mission, is stored
// once for a hash and a few times a day, and waits until it was sent.
func missionReports(t *testing.T, f *missionFixture) {
	g := newReportRig(t, f)
	g.mode(t, persistence.MissionReportsEach)
	noon := g.noon
	g.added(t, "a", 4, noon)
	if before, err := g.add("a", 9, noon.Add(time.Minute)); err != nil || before == nil || before.MessageSeq != 4 || !before.CreatedAt.Equal(noon) {
		t.Fatalf("the same hash again: %+v (%v)", before, err)
	}
	g.added(t, "b", 5, noon.Add(time.Minute))
	if _, err := g.add("c", 6, noon.Add(2*time.Minute)); !errors.Is(err, persistence.ErrMissionReportCap) {
		t.Fatalf("a third report on a day with 2: %v", err)
	}
	if before, err := g.add("a", 9, noon.Add(3*time.Minute)); err != nil || before == nil {
		t.Fatalf("a known hash over the limit: %+v (%v)", before, err)
	}
	g.added(t, "c", 6, noon.Add(24*time.Hour))
	rows, err := f.Missions.Reports(f.ctx, g.m.ID, 2)
	if err != nil || len(rows) != 2 || rows[0].Hash != "c" {
		t.Fatalf("the newest 2: %+v (%v)", rows, err)
	}
	b := rows[1]
	if b.ID == 0 || !b.CreatedAt.Equal(noon.Add(time.Minute)) {
		t.Fatalf("%+v", b)
	}
	b.ID, b.CreatedAt = 0, time.Time{}
	if b != (persistence.MissionReport{MissionID: g.m.ID, Hash: "b", Body: "text b", MessageSeq: 5, Delivery: persistence.MissionReportWaiting}) {
		t.Fatalf("%+v", b)
	}
	g.waits(t, noon.Add(time.Hour), "c")
	rows = g.waits(t, noon.Add(-time.Hour), "abc")
	if !rows[0].Outside {
		t.Fatal("the mark for outside text was lost")
	}
	if err := f.Missions.MarkReportsSent(f.ctx, []int64{rows[0].ID, rows[1].ID}); err != nil {
		t.Fatal(err)
	}
	g.waits(t, noon, "c")
	if _, err := f.Missions.Stop(f.ctx, g.m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	g.waits(t, noon, "")
	if _, err := g.add("f", 9, noon.Add(72*time.Hour)); !errors.Is(err, persistence.ErrMissionFenced) {
		t.Fatalf("a report of a turn that lost the mission: %v", err)
	}
}

// The operator's choice how reports reach them neither wakes the mission nor
// tells it anything.
func missionReportMode(t *testing.T, f *missionFixture) {
	g := newReportRig(t, f)
	if m, err := f.Missions.Get(f.ctx, g.m.ID); err != nil || m.ReportMode != persistence.MissionReportsNone {
		t.Fatalf("a new mission reports %q (%v)", m.ReportMode, err)
	}
	g.mode(t, persistence.MissionReportsEach)
	g.added(t, "a", 1, g.noon)
	g.mode(t, persistence.MissionReportsNone)
	g.waits(t, g.noon, "")
	if evs := f.events(t, g.m.ID); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
	g.added(t, "b", 2, g.noon)
	g.waits(t, g.noon, "")
	g.mode(t, persistence.MissionReportsDaily)
	g.waits(t, g.noon, "") // no old report comes back
	if got, err := f.Missions.Get(f.ctx, g.m.ID); err != nil || got.ReportMode != persistence.MissionReportsDaily || got.Fingerprint() != g.m.Fingerprint() || got.SwitchMark() == g.m.SwitchMark() {
		t.Fatalf("%+v (%v)", got, err)
	}
	g.added(t, "c", 3, g.noon.Add(24*time.Hour))
	g.waits(t, g.noon, "c")
}

func (f *missionFixture) switches(t *testing.T, id string, n persistence.MissionNotify) {
	t.Helper()
	if err := f.Missions.Edit(f.ctx, id, persistence.MissionEdit{Notify: n}, f.now, &persistence.AdminAuditEntry{
		ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: id}); err != nil {
		t.Fatal(err)
	}
}

// GitHub #1377: what a turn's end stores is sent only when the switch of its
// type is on at that moment; what waits is taken back when it is switched off.
func missionNoticeSwitches(t *testing.T, f *missionFixture) {
	on, off := true, false
	unsent := func(want string) {
		t.Helper()
		rows, err := f.Missions.UnsentNotices(f.ctx)
		got := ""
		for _, m := range rows {
			got += m.Notice
		}
		if err != nil || got != want {
			t.Fatalf("unsent %q, want %q (%v)", got, want, err)
		}
	}
	m := f.mission(t)
	end := func(status persistence.MissionStatus, notice string) {
		t.Helper()
		if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "go on", f.now); err != nil {
			t.Fatal(err)
		}
		f.endTurn(t, f.claim(t, f.now), persistence.MissionTurnEnd{Status: status, Notice: notice})
	}
	end(persistence.MissionActive, "sleeps")
	unsent("") // status is off
	f.switches(t, m.ID, persistence.MissionNotify{Status: &on})
	unsent("") // nothing old comes
	end(persistence.MissionActive, "sleeps again")
	unsent("sleeps again")
	f.switches(t, m.ID, persistence.MissionNotify{Status: &off})
	unsent("")

	end(persistence.MissionWaitingOperator, "which one?")
	unsent("which one?")
	f.switches(t, m.ID, persistence.MissionNotify{NeedsYou: &off})
	unsent("")
	end(persistence.MissionWaitingOperator, "and now?")
	unsent("")
	f.switches(t, m.ID, persistence.MissionNotify{NeedsYou: &on})
	unsent("")
	if got, _ := f.Missions.Get(f.ctx, m.ID); got.Notice != "and now?" || got.NoticeType != persistence.MissionNoticeOff {
		t.Fatalf("the page lost the question: %+v", got)
	}

	// GitHub #1596: the question goes when the mission reads the operator's
	// answer, and only then. A failure's reason stays until a turn works.
	read := func(kind string) string {
		t.Helper()
		turn := f.claim(t, f.now)
		if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, []persistence.MissionMessage{{Kind: kind, Content: "x", CreatedAt: f.now}}, nil); err != nil {
			t.Fatal(err)
		}
		got, err := f.Missions.Get(f.ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.endTurn(t, turn, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &f.now})
		return got.Notice
	}
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "this one", f.now); err != nil {
		t.Fatal(err)
	}
	if got := read(persistence.MissionMessageEvent); got != "and now?" {
		t.Fatalf("another event took the question: %q", got)
	}
	if got := read(persistence.MissionMessageOperator); got != "" {
		t.Fatalf("the answered question stayed: %q", got)
	}
}

// GitHub #1377: the end of a job waits to be told where the switch is on, and
// only an end does.
func missionJobResults(t *testing.T, f *missionFixture) {
	on, off := true, false
	m := f.mission(t)
	waits := func(want ...string) []persistence.MissionEvent {
		t.Helper()
		rows, err := f.Missions.WaitingJobResults(f.ctx, f.now.Add(-time.Hour))
		var got []string
		for _, e := range rows {
			got = append(got, e.TaskID)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("waiting %v, want %v (%v)", got, want, err)
		}
		return rows
	}
	done := func() string {
		task := f.create(t, f.newTask(m.ID, ""))
		f.move(t, task.ID, persistence.TaskStatusCompleted)
		return task.ID
	}
	done()
	waits()
	f.switches(t, m.ID, persistence.MissionNotify{JobResults: &on})
	waits()
	f.move(t, f.create(t, f.newTask(m.ID, "")).ID, persistence.TaskStatusRunning)
	a, b := done(), done()
	rows := waits(a, b)
	if err := f.Missions.MarkJobResults(f.ctx, []int64{rows[0].ID}, persistence.MissionReportSent); err != nil {
		t.Fatal(err)
	}
	waits(b)
	f.switches(t, m.ID, persistence.MissionNotify{JobResults: &off})
	waits()
	f.switches(t, m.ID, persistence.MissionNotify{JobResults: &on})
	waits()
	c := done()
	waits(c)
	if _, err := f.Missions.Stop(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	waits()
}

// GitHub #1377: a switch has a change check of its own, and the audit names it.
func missionSwitchGuard(t *testing.T, f *missionFixture) {
	off := false
	m, err := f.Missions.Get(f.ctx, f.mission(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	entry := func() *persistence.AdminAuditEntry {
		return &persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: m.ID}
	}
	first := entry()
	edit := persistence.MissionEdit{Notify: persistence.MissionNotify{NeedsYou: &off}, WasSwitches: m.SwitchMark()}
	if err := f.Missions.Edit(f.ctx, m.ID, edit, f.now, first); err != nil {
		t.Fatal(err)
	}
	if first.Before != `{"notify":{"needsYou":true}}` || first.After != `{"notify":{"needsYou":false}}` {
		t.Fatalf("audit %s -> %s", first.Before, first.After)
	}
	if err := f.Missions.Edit(f.ctx, m.ID, edit, f.now, entry()); !errors.Is(err, persistence.ErrMissionChanged) {
		t.Fatalf("an old page: %v", err)
	}
	charter := "do more"
	if err := f.Missions.Edit(f.ctx, m.ID, persistence.MissionEdit{Charter: &charter, Was: m.Fingerprint()}, f.now, entry()); err != nil {
		t.Fatalf("a switch made the text beside it stale: %v", err)
	}
}
