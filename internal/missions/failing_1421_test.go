package missions

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1421, production, 2026-12-26: a mission's model was off the network.
// The mission stood on the first page as working, the operator's "carry on"
// changed nothing for half an hour, and nobody was told that its job waited
// for dependencies.

func modelGone() error {
	return &chat.GatewayError{Status: 503, Message: "http://model.internal:8080 connection refused"}
}

func TestFailing1421_AMessageMakesItTryAtOnce(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Notify: persistence.MissionNotify{Status: ptr(true)}})
	w.model.then(modelGone())
	w.scan()
	got := w.get(m.ID)
	state := got.State(w.now())
	require.Equal(t, persistence.MissionStateFailing, state.Kind)
	require.Equal(t, "Its model does not answer. It tries again at "+persistence.MissionClock(*got.NotBefore)+".", state.Failing)
	require.Contains(t, got.Notice, "connection refused", "the page has the cause")
	require.NotContains(t, WithoutError(got.Notice), "model.internal")
	w.scan()
	require.Empty(t, w.sent(), "a failed turn is not told, whatever the switches")
	require.Equal(t, 1, w.model.callCount())

	out, err := w.svc.Act(w.ctx, testProject, m.ID, Action{Kind: ActionSay, Text: "dependencies installed - carry on"})
	require.NoError(t, err)
	require.Equal(t, "The mission tries again now. If that fails too, your message is kept, and it reads it at its next try.", out.Note)
	w.model.then(modelGone())
	w.scan()
	require.Equal(t, 2, w.model.callCount(), "at once, not at the next try")
	require.Equal(t, 2, w.get(m.ID).FailedTurns)
	w.scan()
	w.scan()
	require.Equal(t, 2, w.model.callCount(), "one message, one try")

	// The text the failed turn took is still there for the next one.
	w.pass(31 * time.Minute)
	w.scan()
	require.Contains(t, w.model.seen(), "carry on")
	require.Equal(t, 1, strings.Count(w.transcript(m.ID), "carry on"))
	require.Zero(t, w.get(m.ID).FailedTurns)
	require.Empty(t, w.get(m.ID).Notice, "the cause goes with the failure")
}

func TestFailing1421_TheThirdFailureStillParks(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.model.then(modelGone(), modelGone(), modelGone())
	w.scan()
	for _, text := range []string{"one", "two"} {
		require.NoError(t, w.svc.Say(w.ctx, m.ID, text))
		w.scan()
	}
	require.Equal(t, 3, w.model.callCount())
	require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
	w.scan()
	require.Len(t, w.sent(), 1)
	require.NotContains(t, w.sent()[0], "model.internal")
	require.Contains(t, w.transcript(m.ID), "two", "no message is lost")
}

// A failure of the daemon's own is not said to be the model's.
func TestFailing1421_AnotherFailureIsNoSilentModel(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.model.then(errors.New("no such thing"))
	w.scan()
	require.Contains(t, w.get(m.ID).State(w.now()).Failing, "Its last step failed. It tries again at ")
	end := w.svc.failedEnd(&persistence.Mission{}, errors.New("database: connection refused"))
	require.True(t, strings.HasPrefix(end.Notice, persistence.MissionStepFailed), end.Notice)
}

func TestFailing1421_AMessageDoesNotEndASleepAtALimit(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{DailyTokens: 1000})
	w.model.then(create("plain"), modelGone())
	w.scan()
	require.Equal(t, 1, w.get(m.ID).FailedTurns)
	task := w.only(m.ID)
	w.waitStatus(task.ID, persistence.TaskStatusCompleted)
	w.spend(task, 2000)
	calls := w.model.callCount()
	w.pass(6 * time.Minute)
	w.scan()
	got := w.get(m.ID)
	require.Equal(t, persistence.MissionStateLimit, got.State(w.now()).Kind, "asleep at a limit is no failure")
	out, err := w.svc.Act(w.ctx, testProject, m.ID, Action{Kind: ActionSay, Text: "carry on"})
	require.NoError(t, err)
	require.Contains(t, out.Note, "sleeps at a limit")
	require.Equal(t, got.NotBefore, out.Mission.NotBefore)
	w.scan()
	require.Equal(t, calls, w.model.callCount())
}

func TestFailing1421_AJobWithoutItsDependenciesNeedsAPerson(t *testing.T) {
	w := needing(t)
	w.pages([]forge.Issue{openIssue(7, "Dripping tap")})
	m := w.start(StartParams{})
	fail := func() *persistence.Task {
		t.Helper()
		w.model.then(onIssueWith("guarded", 7))
		w.scan()
		tasks, err := w.tasks.List(w.ctx, persistence.TaskFilter{MissionID: &m.ID})
		require.NoError(t, err)
		id := tasks[0].ID
		for n := 1; n <= 6; n++ {
			w.refused(id, n)
			w.pass(6 * time.Minute)
		}
		w.waitStatus(id, persistence.TaskStatusFailed)
		w.pass(time.Minute) // a failed task waits for a continuation
		task, err := w.tasks.Get(w.ctx, id)
		require.NoError(t, err)
		return task
	}
	first := fail()
	w.model.then(modelGone())
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1, "it does not hang on the model")
	require.Contains(t, w.sent()[0], "A job could not run. The project's dependencies are not installed. Run this on Vornik's host: vornikctl deps install p1. "+
		"The mission then starts the work again by itself, or at once when you write to it.")
	require.Contains(t, w.transcript(m.ID), "Vornik has told the operator.")

	job := w.svc.FailedJobs(w.ctx, []*persistence.Task{first})[first.ID]
	require.False(t, job.Again)
	require.Contains(t, job.Words, "vornikctl deps install p1. The mission then starts the work again by itself, or at once when you write to it. The mission itself is held up now. Its model does not answer.")

	require.NoError(t, w.svc.Say(w.ctx, m.ID, "carry on"))
	second := fail()
	require.NotEqual(t, first.ID, second.ID)
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1, "told once, not at every try")
	jobs := w.svc.FailedJobs(w.ctx, []*persistence.Task{first, second})
	require.True(t, jobs[first.ID].Again, "the same issue was started again")
	require.False(t, jobs[second.ID].Again)

	_, err := w.svc.Stop(w.ctx, m.ID)
	require.NoError(t, err)
	require.Empty(t, w.svc.FailedJobs(w.ctx, []*persistence.Task{first}), "nobody deals with it any more")
}

// What production showed: the job lacked its dependencies, two turns failed on
// the model, two messages waited, and the new job named no issue either. The
// card of the old one stayed.
func TestFailing1421_TheNewJobTakesTheOldOnesPlace(t *testing.T) {
	w := needing(t)
	git(t, w.clone, "pull", "-q")
	m := w.start(StartParams{})
	w.model.then(create("guarded"))
	w.scan()
	old := w.only(m.ID)
	for n := 1; n <= 6; n++ {
		w.refused(old.ID, n)
		w.pass(6 * time.Minute)
	}
	w.waitStatus(old.ID, persistence.TaskStatusFailed)
	w.pass(time.Minute)
	w.model.then(modelGone(), modelGone())
	w.scan()
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "dependencies installed"))
	w.scan()
	require.Equal(t, 2, w.get(m.ID).FailedTurns)
	old, err := w.tasks.Get(w.ctx, old.ID)
	require.NoError(t, err)
	require.False(t, w.svc.FailedJobs(w.ctx, []*persistence.Task{old})[old.ID].Again)

	require.NoError(t, w.svc.Say(w.ctx, m.ID, "carry on"))
	w.model.then(create("guarded"))
	w.scan()
	require.Contains(t, w.model.seen(), "dependencies installed")
	require.Contains(t, w.model.seen(), "carry on")
	require.True(t, w.svc.FailedJobs(w.ctx, []*persistence.Task{old})[old.ID].Again)
}

// A mission that does nothing by itself does not promise to.
func TestFailing1421_WhatThePausedMissionPromises(t *testing.T) {
	class := persistence.TaskFailureClassDependenciesMissing
	job := &persistence.Task{ID: "a", Status: persistence.TaskStatusFailed, LastErrorClass: &class}
	for status, want := range map[persistence.MissionStatus]string{
		persistence.MissionPaused:          "deps install p1. This is a job of a mission, and the mission is paused: it deals with this when you resume it.",
		persistence.MissionWaitingOperator: "deps install p1. This is a job of a mission, and the mission waits for your answer: it deals with this after that.",
	} {
		got := failedJobWords(&persistence.Mission{ProjectID: "p1", Status: status}, job, time.Now())
		require.Contains(t, got, want)
		require.NotContains(t, got, "by itself")
	}
	now := time.Now()
	limit := failedJobWords(&persistence.Mission{ProjectID: "p1", Status: persistence.MissionActive, NotBefore: ptr(now.Add(time.Hour))}, job, now)
	require.Contains(t, limit, "starts the work again by itself. The mission sleeps at a limit until ")
	require.NotContains(t, limit, "at once", "a message does not wake it at a limit")
}

func TestFailing1421_AContinuationTakesOver(t *testing.T) {
	at := time.Now()
	key := persistence.ContinuationKeyPrefix + "a"
	failed := &persistence.Task{ID: "a", CreatedAt: at}
	require.True(t, goesOnIn(failed, &persistence.Task{ID: "b", IdempotencyKey: &key, CreatedAt: at.Add(time.Second)}))
	require.False(t, goesOnIn(failed, &persistence.Task{ID: "b", IdempotencyKey: &key, CreatedAt: at.Add(time.Second), Status: persistence.TaskStatusCancelled}),
		"nobody goes on with it")
	class, flow, other, end := persistence.TaskFailureClassDependenciesMissing, "fix", "read", at.Add(time.Minute)
	later := &persistence.Task{ID: "c", WorkflowID: &flow, CreatedAt: end.Add(time.Second)}
	failed.WorkflowID, failed.Status, failed.UpdatedAt = &flow, persistence.TaskStatusFailed, end
	require.False(t, goesOnIn(failed, later), "it ran, and nothing says that the other job is the same work")
	failed.LastErrorClass = &class
	require.True(t, goesOnIn(failed, later), "it never ran, and the mission started its workflow again")
	require.False(t, goesOnIn(failed, &persistence.Task{ID: "d", WorkflowID: &other, CreatedAt: later.CreatedAt}), "another workflow")
	require.False(t, goesOnIn(failed, &persistence.Task{ID: "e", WorkflowID: &flow, CreatedAt: at.Add(time.Second)}), "started before the failure")
	onIssue := &persistence.Task{ID: "f", WorkflowID: &flow, CreatedAt: later.CreatedAt, Payload: []byte(`{"forge_job":{"repo":"o/r","number":7}}`)}
	require.NotEmpty(t, issuesOf(onIssue))
	require.False(t, goesOnIn(failed, onIssue), "an issue of its own")
}
