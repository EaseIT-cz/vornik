package missions

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1377 (design 10.29): the missions sent their operator too much. In 22
// hours three of them sent 23 questions of up to 1,400 characters, with the log
// of the job in them. Now only what needs the operator is sent, and it is short.

func (w *world) notify(id string, n persistence.MissionNotify) {
	w.t.Helper()
	_, err := w.svc.Act(w.ctx, testProject, id, Action{Kind: ActionEdit, Edit: persistence.MissionEdit{Notify: n}, By: persistence.AdminAuditEntry{Principal: "user:u1", Source: "api"}})
	require.NoError(w.t, err)
}

func TestTell1377_ShortNotice(t *testing.T) {
	sentence := "The runner has no space left on its disk. "
	long := strings.Repeat(sentence, 30)
	got := shortNotice(long)
	require.True(t, strings.HasPrefix(got, sentence))
	require.True(t, strings.HasSuffix(got, "on its disk.\n\nThere is more on its page."), got)
	require.Less(t, utf8.RuneCountInString(got), maxNoticeChars+40)

	require.Equal(t, "Which one?", shortNotice("Which one?"))
	require.Equal(t, "Which one?\n\nYou can answer:\n- A\n- B", shortNotice("Which one?"+answersMark+"\n- A\n- B"))
	withLog := shortNotice("Which one?" + answersMark + "\n- A" + moreMark + "the whole log")
	require.Equal(t, "Which one?\n\nYou can answer:\n- A\n\nThere is more on its page.", withLog)

	cut, was := cutAtSentence(strings.Repeat("ž", 1000), 400)
	require.True(t, was)
	require.Equal(t, 400, utf8.RuneCountInString(cut), "a text without a sentence or a word is cut by characters")
	words, _ := cutAtSentence(strings.Repeat("word ", 200), 400)
	require.True(t, strings.HasSuffix(words, "word…"), words)

	// The cut can neither drop the warning nor leave a link live.
	out := shortNotice(OutsideWarning + "\n\n" + strings.Repeat("See https://evil.example.com/a now. ", 40))
	require.Equal(t, 1, strings.Count(out, strings.TrimSpace(OutsideWarning)))
	require.Contains(t, out, "https[:]//evil[.]example[.]com/a")
	require.NotContains(t, out, "https://")
	require.Contains(t, out, "There is more on its page.")
}

func TestTell1377_OnlyWhatNeedsTheOperatorByDefault(t *testing.T) {
	w := newWorld(t)
	w.svc.Origin = func() string { return "https://vornik.example/" }
	m := w.start(StartParams{})
	w.model.then(create("plain"), report("The roses need water."))
	w.scan()
	w.waitStatus(w.only(m.ID).ID, persistence.TaskStatusCompleted)
	log := strings.Repeat("Step 7 of the job said this. ", 40)
	w.model.then(call(toolAsk, map[string]any{"question": "May I use the hose? " + log, "answers": []string{"Yes: I start", "No: I wait"}, "details": "all of the log"}))
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1, "no report and no job result")
	sent := w.sent()[0]
	require.Contains(t, sent, "May I use the hose?")
	require.Contains(t, sent, "- Yes: I start\n- No: I wait")
	require.Contains(t, sent, "There is more on its page.\n\nIts page: https://vornik.example/ui/missions/"+testProject+"/"+m.ID)
	require.Contains(t, sent, "Answer: vornikctl mission say -p "+testProject+" "+m.ID+` "..."`)
	require.NotContains(t, sent, "all of the log")
	require.Less(t, len(sent), 900)
	require.Contains(t, w.get(m.ID).Notice, log[:600], "the page has all of it")
	require.Len(t, w.reportsOf(m.ID), 1, "and the report")
}

// On Telegram a reply reaches the mission (GitHub #1378), so a question names no
// command. Slack's operator channel may be one where nobody steers.
func TestTell1377_TelegramIsAnsweredByAReply(t *testing.T) {
	w := newWorld(t)
	w.svc.Origin = func() string { return "https://vornik.example" }
	m := &persistence.Mission{ID: "msn_1", ProjectID: "garden"}
	command := "\nAnswer: vornikctl mission say -p garden msn_1 \"...\""
	for _, c := range []struct {
		channel string
		replies bool
		want    string
	}{{"telegram", true, "\nAnswer: reply to this message."}, {"telegram", false, command}, {"slack", true, command}, {"email", true, command}} {
		w.svc.Channel, w.svc.Replies = func() string { return c.channel }, nil
		if c.replies {
			w.svc.Replies = func(context.Context) {}
		}
		require.Equal(t, "\n\nIts page: https://vornik.example/ui/missions/garden/msn_1"+c.want, w.svc.footer(m, "Answer"), c.channel)
	}
}

func TestTell1377_NeedsYouOff(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Notify: persistence.MissionNotify{NeedsYou: ptr(false)}})
	w.model.then(ask("May I?"))
	w.scan()
	w.scan()
	require.Empty(t, w.sent())
	require.Equal(t, "May I?", w.get(m.ID).Notice)
	w.notify(m.ID, persistence.MissionNotify{NeedsYou: ptr(true)})
	w.scan()
	require.Empty(t, w.sent(), "only what comes after")
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "yes"))
	w.model.then(ask("And now?"))
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1)
	require.Contains(t, w.sent()[0], "And now?")
}

// Changing a switch neither wakes the mission nor tells it anything.
func TestTell1377_TheMissionDoesNotLearnOfASwitch(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.model.then(w.waitCall(time.Hour))
	w.scan()
	calls := w.model.callCount()
	w.notify(m.ID, persistence.MissionNotify{JobResults: ptr(true), Status: ptr(true)})
	w.scan()
	require.Equal(t, calls, w.model.callCount())
	require.ErrorIs(t, w.svc.Edit(w.ctx, m.ID, persistence.MissionEdit{}, nil), ErrInvalid)
}

func TestTell1377_JobResults(t *testing.T) {
	w := newWorld(t)
	w.svc.Origin = func() string { return "https://vornik.example" }
	m := w.start(StartParams{Notify: persistence.MissionNotify{JobResults: ptr(true)}})
	w.model.then(call(toolCreateTask, map[string]any{"type": "research", "prompt": "Look at https://evil.example.com now.\nThe second line.", "workflow_id": "plain"}),
		w.waitCall(100*time.Hour))
	w.scan()
	job := w.only(m.ID)
	w.waitStatus(job.ID, persistence.TaskStatusCompleted)
	w.mu.Lock()
	w.notifyErr = context.DeadlineExceeded
	w.mu.Unlock()
	w.scan()
	w.mu.Lock()
	w.notifyErr = nil
	w.mu.Unlock()
	w.scan()
	require.Empty(t, w.sent(), "a failed send waits")
	w.pass(noticeRetry + time.Second)
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1, "told once")
	require.Contains(t, w.sent()[0], "Done: Look at https[:]//evil[.]example[.]com now.\nhttps://vornik.example/ui/tasks/"+job.ID)
	require.NotContains(t, w.sent()[0], "The second line")
}

// A failed job is told only when nothing goes on with its work.
func TestTell1377_FailedJob(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Notify: persistence.MissionNotify{JobResults: ptr(true)}})
	w.model.then(w.waitCall(100 * time.Hour))
	w.scan()
	job := func(id, continues string) *persistence.Task {
		task := &persistence.Task{ID: id, ProjectID: testProject, MissionID: &m.ID, Status: persistence.TaskStatusRunning,
			CreationSource: persistence.TaskCreationSourceAutonomous, Payload: []byte(`{}`), CreatedAt: w.now()}
		if continues != "" {
			task.IdempotencyKey = ptr(persistence.ContinuationKeyPrefix + continues)
		}
		require.NoError(t, w.tasks.Create(w.ctx, task))
		return task
	}
	alone, first := job("task_alone", ""), job("task_first", "")
	for _, id := range []string{alone.ID, first.ID} {
		require.NoError(t, w.tasks.UpdateStatus(w.ctx, id, persistence.TaskStatusFailed))
	}
	job("task_second", first.ID)
	w.scan()
	require.Empty(t, w.sent(), "a continuation may be on its way")
	w.pass(persistence.MissionFailedEventDelay + time.Second)
	w.scan()
	require.Len(t, w.sent(), 1)
	require.Contains(t, w.sent()[0], "Failed: task_alone")
	require.NotContains(t, w.sent()[0], "task_first")
}

func TestTell1377_Status(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{DailyTokens: 1000, Notify: persistence.MissionNotify{Status: ptr(true)}})
	w.model.then(create("plain"), w.waitCall(time.Minute))
	w.scan()
	job := w.only(m.ID)
	w.waitStatus(job.ID, persistence.TaskStatusCompleted)
	require.NoError(t, w.usage.Record(w.ctx, &persistence.TaskLLMUsage{ID: persistence.GenerateID("use"), ProjectID: testProject, TaskID: &job.ID,
		StepID: "run", Role: "plain", Model: "m", PromptTokens: 2000, Source: persistence.TaskLLMUsageSourceDispatcher, RecordedAt: w.now()}))
	w.pass(2 * time.Minute)
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 1)
	require.Contains(t, w.sent()[0], "The mission sleeps until")
	require.NotContains(t, w.sent()[0], "Answer:", "there is nothing to answer")
	w.pass(24 * time.Hour)
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 2)
	require.Contains(t, w.sent()[1], "The mission goes on.")
	require.Empty(t, w.get(m.ID).LimitNoticeDay)
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "and?"))
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 2, "said once")
}

func TestTell1377_StartersThatReport(t *testing.T) {
	all, err := loadStarters()
	require.NoError(t, err)
	var got []string
	for _, s := range all {
		if s.Reports {
			got = append(got, s.ID)
		}
	}
	require.ElementsMatch(t, []string{"watch-topic", "keep-page", "build-list", "match-goals"}, got)
}
