package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/persistence"
)

// CompanionEventSitesHarness is one driver's view for the #1115 stage 2b
// write sites: broker action and task transitions write their companion
// events in the change's transaction.
type CompanionEventSitesHarness struct {
	Events  persistence.CompanionEventRepository
	Actions persistence.BrokerActionRepository
	Grants  persistence.BrokerGrantRepository
	Epochs  persistence.AccountTransitionRepository
	Tasks   persistence.TaskRepository
}

// RunCompanionEventSitesSuite pins the action, run and inbox write sites
// (event-subscriptions design, amendment 2026-12-16, section C items 2 to 4,
// "As built (stage 2b)"): each transition writes exactly one event of the
// right kind, state, subject and project; staged, discarded and proposal_*
// write none; a guard miss writes none; a COMPANION task's end writes no run
// event but its failure writes run_failed. Assertions read only the rows
// this suite wrote: an integration database is shared.
func RunCompanionEventSitesSuite(t *testing.T, h CompanionEventSitesHarness) {
	t.Run("Action_lifecycle_writes_one_event_per_status_change", func(t *testing.T) { sitesActionLifecycle(t, h) })
	t.Run("Action_reject_expire_resolve_and_failed", func(t *testing.T) { sitesActionOtherEnds(t, h) })
	t.Run("Action_sweep_promotion_writes_pending_approval", func(t *testing.T) { sitesActionSweepPromotion(t, h) })
	t.Run("Staged_discarded_and_proposal_write_none", func(t *testing.T) { sitesActionSilentStatuses(t, h) })
	t.Run("Standing_grant_approvals_write_approved", func(t *testing.T) { sitesActionGrantApprovals(t, h) })
	t.Run("Run_end_of_scheduled_autonomous_and_handover_tasks", func(t *testing.T) { sitesRunEnds(t, h) })
	t.Run("Companion_task_writes_no_run_event_but_run_failed", func(t *testing.T) { sitesCompanionTask(t, h) })
	t.Run("Inbox_entering_awaiting_states_once", func(t *testing.T) { sitesInboxAwaiting(t, h) })
	t.Run("Lease_release_into_failed", func(t *testing.T) { sitesLeaseReleaseFailed(t, h) })
	t.Run("Two_budget_breaches_one_day_write_one_event", func(t *testing.T) { sitesBudgetDedupe(t, h) })
}

// siteEvent is the part of an event the cases compare.
type siteEvent struct{ kind, state, project string }

// subjectEvents returns every event about subject after cursor, in id order.
func subjectEvents(t *testing.T, events persistence.CompanionEventRepository, cursor int64, subject string) []siteEvent {
	t.Helper()
	var out []siteEvent
	for _, ev := range eventsAfter(t, companionEventsHarness{Events: events}, cursor, subject) {
		// GitHub #1150 C2b-F7: an event without the field its kind is judged
		// by reaches nobody (companionevents.Visible), so every site must set
		// it. Each case here reads its events through this collector.
		if missing := unscopedEvent(ev); missing != "" {
			t.Errorf("event %d (%s %s) has no %s: no subscriber can see it", ev.ID, ev.Kind, ev.State, missing)
		}
		out = append(out, siteEvent{ev.Kind, ev.State, ev.ProjectID})
	}
	return out
}

func wantEvents(t *testing.T, what string, got []siteEvent, want ...siteEvent) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: events %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: events %v, want %v", what, got, want)
		}
	}
}

func sitesNewest(t *testing.T, h CompanionEventSitesHarness) int64 {
	t.Helper()
	return newestID(t, companionEventsHarness{Events: h.Events})
}

// stageAction stages one action of project in status, expiring at expires.
func stageAction(t *testing.T, h CompanionEventSitesHarness, project, taskID, status string, expires time.Time) *persistence.BrokerAction {
	t.Helper()
	a := &persistence.BrokerAction{
		ActionID: uniqueID("bact"), ProjectID: project, TaskID: taskID, WorkflowID: "wf-mail",
		ActionKind: "send_reply", Tool: "mcp__mail-write__send", ArgsJSON: []byte(`{}`), ArgsSHA256: "sha-" + uniqueID("a"),
		Status: status, CreatedAt: time.Now().UTC().Add(-time.Hour), ExpiresAt: expires,
	}
	if _, err := h.Actions.Stage(context.Background(), a); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	return a
}

func pendingAction(t *testing.T, h CompanionEventSitesHarness, project string, expires time.Time) *persistence.BrokerAction {
	t.Helper()
	a := stageAction(t, h, project, uniqueID("task"), persistence.BrokerActionStaged, expires)
	if n, err := h.Actions.PromoteStaged(context.Background(), a.TaskID); err != nil || n != 1 {
		t.Fatalf("PromoteStaged = %d, %v", n, err)
	}
	return a
}

func action(p string, state string) siteEvent { return siteEvent{companionevents.KindAction, state, p} }

func sitesActionLifecycle(t *testing.T, h CompanionEventSitesHarness) {
	ctx, now := context.Background(), time.Now().UTC()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	a := stageAction(t, h, project, uniqueID("task"), persistence.BrokerActionStaged, now.Add(time.Hour))
	wantEvents(t, "staged", subjectEvents(t, h.Events, cursor, a.ActionID))
	if n, err := h.Actions.PromoteStaged(ctx, a.TaskID); err != nil || n != 1 {
		t.Fatalf("PromoteStaged = %d, %v", n, err)
	}
	if err := h.Actions.Approve(ctx, a.ActionID, a.ArgsSHA256, "device:dev_1", now); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if ok, err := h.Actions.ClaimForExecution(ctx, a.ActionID, now); err != nil || !ok {
		t.Fatalf("ClaimForExecution = %v, %v", ok, err)
	}
	// A second claim misses its guard and writes nothing.
	if ok, err := h.Actions.ClaimForExecution(ctx, a.ActionID, now); err != nil || ok {
		t.Fatalf("second ClaimForExecution = %v, %v", ok, err)
	}
	if err := h.Actions.Finish(ctx, a.ActionID, persistence.BrokerActionExecuted, persistence.BrokerOutcomeOK, []byte(`{}`), now); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	// A retried Finish misses its guard and writes nothing.
	if err := h.Actions.Finish(ctx, a.ActionID, persistence.BrokerActionExecuted, persistence.BrokerOutcomeOK, []byte(`{}`), now); !errors.Is(err, persistence.ErrBrokerActionNoTransition) {
		t.Fatalf("retried Finish: %v", err)
	}
	wantEvents(t, "lifecycle", subjectEvents(t, h.Events, cursor, a.ActionID),
		action(project, "pending_approval"), action(project, "approved"), action(project, "executing"), action(project, "executed"))
}

func sitesActionOtherEnds(t *testing.T, h CompanionEventSitesHarness) {
	ctx, now := context.Background(), time.Now().UTC()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)

	rejected := pendingAction(t, h, project, now.Add(time.Hour))
	if err := h.Actions.Reject(ctx, rejected.ActionID, "device:dev_1", now); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if err := h.Actions.Reject(ctx, rejected.ActionID, "device:dev_1", now); !errors.Is(err, persistence.ErrBrokerActionNoTransition) {
		t.Fatalf("second Reject: %v", err)
	}
	wantEvents(t, "reject", subjectEvents(t, h.Events, cursor, rejected.ActionID),
		action(project, "pending_approval"), action(project, "rejected"))

	expired := pendingAction(t, h, project, now.Add(-time.Minute))
	if _, err := h.Actions.ExpireDue(ctx, now); err != nil {
		t.Fatalf("ExpireDue: %v", err)
	}
	wantEvents(t, "expire", subjectEvents(t, h.Events, cursor, expired.ActionID),
		action(project, "pending_approval"), action(project, "expired"))

	// The worker's unknown, then vornikctl broker-action resolve.
	unknown := pendingAction(t, h, project, now.Add(time.Hour))
	if err := h.Actions.Approve(ctx, unknown.ActionID, unknown.ArgsSHA256, "device:dev_1", now); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.Actions.ClaimForExecution(ctx, unknown.ActionID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := h.Actions.Finish(ctx, unknown.ActionID, persistence.BrokerActionUnknown, persistence.BrokerOutcomeTimeout, []byte(`{}`), now); err != nil {
		t.Fatalf("Finish unknown: %v", err)
	}
	if err := h.Actions.Resolve(ctx, unknown.ActionID, persistence.BrokerActionExecuted, "operator", nil, now); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	wantEvents(t, "unknown then resolve", subjectEvents(t, h.Events, cursor, unknown.ActionID),
		action(project, "pending_approval"), action(project, "approved"), action(project, "executing"),
		action(project, "unknown"), action(project, "executed"))

	failed := pendingAction(t, h, project, now.Add(time.Hour))
	if err := h.Actions.Approve(ctx, failed.ActionID, failed.ArgsSHA256, "device:dev_1", now); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.Actions.ClaimForExecution(ctx, failed.ActionID, now); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := h.Actions.Finish(ctx, failed.ActionID, persistence.BrokerActionFailed, persistence.BrokerOutcomePreSendError, []byte(`{}`), now); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	wantEvents(t, "failed", subjectEvents(t, h.Events, cursor, failed.ActionID),
		action(project, "pending_approval"), action(project, "approved"), action(project, "executing"), action(project, "failed"))
}

func sitesActionSweepPromotion(t *testing.T, h CompanionEventSitesHarness) {
	ctx, now := context.Background(), time.Now().UTC()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	task := seedSiteTask(t, h, project, persistence.TaskCreationSourceCompanion, persistence.TaskStatusCompleted)
	a := stageAction(t, h, project, task, persistence.BrokerActionStaged, now.Add(time.Hour))
	if _, err := h.Actions.PromoteStagedOfCompletedTasks(ctx); err != nil {
		t.Fatalf("PromoteStagedOfCompletedTasks: %v", err)
	}
	wantEvents(t, "sweep promotion", subjectEvents(t, h.Events, cursor, a.ActionID), action(project, "pending_approval"))
}

func sitesActionSilentStatuses(t *testing.T, h CompanionEventSitesHarness) {
	ctx, now := context.Background(), time.Now().UTC()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	task := seedSiteTask(t, h, project, persistence.TaskCreationSourceCompanion, persistence.TaskStatusCancelled)
	staged := stageAction(t, h, project, task, persistence.BrokerActionStaged, now.Add(time.Hour))
	missing := stageAction(t, h, project, uniqueID("task"), persistence.BrokerActionProposalMissing, now.Add(time.Hour))
	if _, err := h.Actions.DiscardStagedOrphans(ctx); err != nil {
		t.Fatalf("DiscardStagedOrphans: %v", err)
	}
	if got, err := h.Actions.Get(ctx, staged.ActionID); err != nil || got.Status != persistence.BrokerActionDiscarded {
		t.Fatalf("orphan not discarded: %+v %v", got, err)
	}
	wantEvents(t, "staged then discarded", subjectEvents(t, h.Events, cursor, staged.ActionID))
	wantEvents(t, "proposal_missing", subjectEvents(t, h.Events, cursor, missing.ActionID))
}

func sitesActionGrantApprovals(t *testing.T, h CompanionEventSitesHarness) {
	sh := &standingHarness{epochs: h.Epochs, grants: h.Grants, actions: h.Actions, ctx: context.Background(), now: time.Now().UTC().Truncate(time.Second)}
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	seed := sh.pending(t, project, "wf-mail", `{"to":"a@x.com"}`)
	g := sh.grantFor(seed, "kh", 3)
	if err := sh.createGrant(t, seed.ActionID, seed.ArgsSHA256, g, 10, sh.now); err != nil {
		t.Fatalf("seed approve: %v", err)
	}
	covered := sh.pending(t, project, "wf-mail", `{"to":"a@x.com","body":"hi"}`)
	if err := h.Grants.ApproveUnderGrant(sh.ctx, covered.ActionID, covered.ArgsSHA256, g.ID, "kh", sh.now); err != nil {
		t.Fatalf("covered approve: %v", err)
	}
	// A refused covered approve (stale hash) writes nothing.
	refused := sh.pending(t, project, "wf-mail", `{}`)
	if err := h.Grants.ApproveUnderGrant(sh.ctx, refused.ActionID, "sha-other", g.ID, "kh", sh.now); err == nil {
		t.Fatal("stale hash approved")
	}
	wantEvents(t, "seed", subjectEvents(t, h.Events, cursor, seed.ActionID), action(project, "pending_approval"), action(project, "approved"))
	wantEvents(t, "covered", subjectEvents(t, h.Events, cursor, covered.ActionID), action(project, "pending_approval"), action(project, "approved"))
	wantEvents(t, "refused", subjectEvents(t, h.Events, cursor, refused.ActionID), action(project, "pending_approval"))
}

// seedSiteTask creates a task of source in status through the repository.
func seedSiteTask(t *testing.T, h CompanionEventSitesHarness, project string, source persistence.TaskCreationSource, status persistence.TaskStatus) string {
	t.Helper()
	id := uniqueID("task")
	if err := h.Tasks.Create(context.Background(), &persistence.Task{
		ID: id, ProjectID: project, CreationSource: source, Status: status, Payload: []byte(`{}`),
	}); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	return id
}

func run(p, state string) siteEvent   { return siteEvent{companionevents.KindRun, state, p} }
func inbox(p, state string) siteEvent { return siteEvent{companionevents.KindInbox, state, p} }

func sitesRunEnds(t *testing.T, h CompanionEventSitesHarness) {
	ctx := context.Background()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)

	scheduled := seedSiteTask(t, h, project, persistence.TaskCreationSourceScheduled, persistence.TaskStatusRunning)
	if ok, err := h.Tasks.TransitionConditional(ctx, scheduled, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusCompleted, persistence.TransitionOpts{}); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	// A guard miss writes nothing.
	if ok, err := h.Tasks.TransitionConditional(ctx, scheduled, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusFailed, persistence.TransitionOpts{}); err != nil || ok {
		t.Fatalf("guard miss: %v %v", ok, err)
	}
	wantEvents(t, "scheduled completed", subjectEvents(t, h.Events, cursor, scheduled), run(project, "completed"))

	autonomous := seedSiteTask(t, h, project, persistence.TaskCreationSourceAutonomous, persistence.TaskStatusRunning)
	if err := h.Tasks.UpdateStatus(ctx, autonomous, persistence.TaskStatusFailed); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "autonomous failed", subjectEvents(t, h.Events, cursor, autonomous), run(project, "failed"), inbox(project, "run_failed"))

	handover := seedSiteTask(t, h, project, persistence.TaskCreationSourceHandover, persistence.TaskStatusQueued)
	if ok, err := h.Tasks.TransitionToCancelled(ctx, handover); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	wantEvents(t, "handover cancelled", subjectEvents(t, h.Events, cursor, handover), run(project, "cancelled"))

	// The executor's path: the full-row Update guarded by status.
	viaUpdate := seedSiteTask(t, h, project, persistence.TaskCreationSourceScheduled, persistence.TaskStatusRunning)
	task, err := h.Tasks.Get(ctx, viaUpdate)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = persistence.TaskStatusCompleted
	if ok, err := h.Tasks.UpdateIfStatus(ctx, task, []persistence.TaskStatus{persistence.TaskStatusRunning}); err != nil || !ok {
		t.Fatalf("UpdateIfStatus: %v %v", ok, err)
	}
	// Rewriting the completed row is not an entry.
	if err := h.Tasks.Update(ctx, task); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "update completed", subjectEvents(t, h.Events, cursor, viaUpdate), run(project, "completed"))

	user := seedSiteTask(t, h, project, persistence.TaskCreationSourceUser, persistence.TaskStatusRunning)
	if err := h.Tasks.UpdateStatus(ctx, user, persistence.TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "user completed", subjectEvents(t, h.Events, cursor, user))
}

func sitesCompanionTask(t *testing.T, h CompanionEventSitesHarness) {
	ctx := context.Background()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	done := seedSiteTask(t, h, project, persistence.TaskCreationSourceCompanion, persistence.TaskStatusRunning)
	if err := h.Tasks.UpdateStatus(ctx, done, persistence.TaskStatusCompleted); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "companion completed", subjectEvents(t, h.Events, cursor, done))

	failed := seedSiteTask(t, h, project, persistence.TaskCreationSourceCompanion, persistence.TaskStatusRunning)
	task, err := h.Tasks.Get(ctx, failed)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = persistence.TaskStatusFailed
	if err := h.Tasks.Update(ctx, task); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "companion failed", subjectEvents(t, h.Events, cursor, failed), inbox(project, "run_failed"))
}

func sitesInboxAwaiting(t *testing.T, h CompanionEventSitesHarness) {
	ctx := context.Background()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	id := seedSiteTask(t, h, project, persistence.TaskCreationSourceUser, persistence.TaskStatusRunning)
	if ok, err := h.Tasks.TransitionConditional(ctx, id, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusAwaitingInput, persistence.TransitionOpts{}); err != nil || !ok {
		t.Fatalf("awaiting input: %v %v", ok, err)
	}
	if err := h.Tasks.UpdateStatus(ctx, id, persistence.TaskStatusAwaitingApproval); err != nil {
		t.Fatal(err)
	}
	// A second write of the same status is not an entry.
	if err := h.Tasks.UpdateStatus(ctx, id, persistence.TaskStatusAwaitingApproval); err != nil {
		t.Fatal(err)
	}
	wantEvents(t, "awaiting", subjectEvents(t, h.Events, cursor, id),
		inbox(project, "input_required"), inbox(project, "approval_required"))
}

func sitesLeaseReleaseFailed(t *testing.T, h CompanionEventSitesHarness) {
	ctx := context.Background()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	id := seedSiteTask(t, h, project, persistence.TaskCreationSourceScheduled, persistence.TaskStatusRunning)
	task, err := h.Tasks.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	lease, at := uniqueID("lease"), time.Now().UTC()
	exp := at.Add(time.Minute)
	worker := "w1"
	task.LeaseID, task.LeasedAt, task.LeasedBy, task.LeaseExpiresAt = &lease, &at, &worker, &exp
	if err := h.Tasks.Update(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := h.Tasks.ReleaseLease(ctx, id, "other-lease", persistence.TaskStatusFailed, persistence.ReleaseOptions{}); !errors.Is(err, persistence.ErrLeaseNotFound) {
		t.Fatalf("release of another lease: %v", err)
	}
	if err := h.Tasks.ReleaseLease(ctx, id, lease, persistence.TaskStatusFailed, persistence.ReleaseOptions{Error: "boom"}); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}
	wantEvents(t, "release failed", subjectEvents(t, h.Events, cursor, id), run(project, "failed"), inbox(project, "run_failed"))
}

func sitesBudgetDedupe(t *testing.T, h CompanionEventSitesHarness) {
	ctx := context.Background()
	project := uniqueID("p")
	cursor := sitesNewest(t, h)
	morning := time.Date(2026, 12, 16, 0, 30, 0, 0, time.UTC)
	for _, at := range []time.Time{morning, morning.Add(20 * time.Hour)} {
		ev := companionevents.Event{Kind: companionevents.KindInbox, SubjectID: project, State: "budget_near_cap",
			ProjectID: project, DedupeKey: companionevents.BudgetDedupeKey(project, at)}
		if _, _, err := companionevents.Record(ctx, h.Events, nil, ev); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	wantEvents(t, "budget", subjectEvents(t, h.Events, cursor, project), inbox(project, "budget_near_cap"))
}

// unscopedEvent names the scope field ev lacks, or "".
func unscopedEvent(ev persistence.CompanionEvent) string {
	switch ev.Kind {
	case companionevents.KindApproval, companionevents.KindCredential:
		if ev.Namespace == "" {
			return "namespace"
		}
	default:
		if ev.ProjectID == "" {
			return "project_id"
		}
	}
	return ""
}
