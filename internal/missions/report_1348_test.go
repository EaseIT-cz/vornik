package missions

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1348 (design 10.23): a mission reports and goes on, without waiting
// for an answer. Before, only a question left the console, and it stopped the
// mission.

func report(text string) chat.Message {
	return call("report_to_operator", map[string]any{"text": text})
}

// atNoon moves the clock to the next noon, away from both ends of the UTC day
// and from the hour of the summary.
func (w *world) atNoon() {
	now := w.now()
	w.pass(now.Truncate(24 * time.Hour).Add(36 * time.Hour).Sub(now))
}

func (w *world) reportsOf(id string) []persistence.MissionReport {
	w.t.Helper()
	d, err := w.svc.Show(w.ctx, testProject, id)
	require.NoError(w.t, err)
	return d.Reports
}

func TestReport1348_TellsAndGoesOn(t *testing.T) {
	w := newWorld(t)
	w.svc.Steer = func(context.Context, *persistence.Mission, []persistence.MissionMessage, string) (string, error) {
		t.Error("a report went to the judge")
		return "", nil
	}
	m := w.start(StartParams{Reports: persistence.MissionReportsEach})
	w.model.then(report("The roses need water."), w.waitCall(time.Hour))
	w.scan()
	require.Contains(t, w.model.seen(), "Reported", "the same turn goes on and reads that it was done")
	require.Equal(t, 2, w.model.callCount())
	got := w.get(m.ID)
	require.Equal(t, persistence.MissionActive, got.Status)
	require.Empty(t, got.Notice, "a report asks nothing")
	require.WithinDuration(t, w.now().Add(time.Hour), *got.NextWakeAt, time.Minute)

	w.scan()
	require.Len(t, w.sent(), 1)
	require.Contains(t, w.sent()[0], "Report of mission "+m.ID+" in project "+testProject)
	require.Contains(t, w.sent()[0], "The roses need water.")
	require.NotContains(t, w.sent()[0], "outside source")
	w.scan()
	require.Len(t, w.sent(), 1, "sent once")
	require.Equal(t, 2, w.model.callCount(), "nothing woke the mission")
	rows := w.reportsOf(m.ID)
	require.Len(t, rows, 1)
	require.Equal(t, persistence.MissionReportSent, rows[0].Delivery)
	msgs, err := w.missions.Messages(w.ctx, m.ID)
	require.NoError(t, err)
	require.Contains(t, msgs[rows[0].MessageSeq-1].ToolCalls, "report_to_operator", "it names the answer that made it")
}

func TestReport1348_NotTwiceAndNotTooOften(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{Reports: persistence.MissionReportsNone})
	w.model.then(report("Rose 1 needs water."), report("  rose 1: needs WATER!"), report("Rose 2 needs water."), report(" "),
		report(strings.Repeat("a", 1_501)), w.waitCall(time.Hour))
	w.scan()
	seen := w.model.seen()
	require.Contains(t, seen, "Not done: you reported this already, on "+w.now().Format(time.DateOnly))
	require.Contains(t, seen, "Not done: the report is empty")
	require.Contains(t, seen, "Not done: the report has 1501 characters")
	require.Len(t, w.reportsOf(m.ID), 2)

	w.pass(2 * time.Hour)
	for i := 3; i <= 11; i++ {
		w.model.then(report(fmt.Sprintf("Rose %d needs water.", i)))
	}
	w.scan()
	require.Contains(t, w.model.seen(), "Not done: 10 reports a day is the limit")
	require.Len(t, w.reportsOf(m.ID), 10)
	require.Contains(t, w.model.seen(), "Rose 1 needs water.", "the state names what it reported before")

	// What it told is in the state of every later turn, also when the
	// conversation around it is gone.
	w.pass(7 * time.Hour)
	w.model.then(func(_ context.Context, msgs []chat.Message) (chat.Message, error) {
		last := msgs[len(msgs)-1].Content
		require.Contains(t, last, "you reported")
		require.Contains(t, last, "Rose 10 needs water.")
		require.NotContains(t, last, "Rose 5 needs water.", "only the newest 5")
		require.NotContains(t, msgs[0].Content, "Rose 10", "the start of the prompt does not change")
		return say("quiet"), nil
	})
	w.scan()
	require.Empty(t, w.sent(), "the operator wanted no messages")
}

func TestReport1348_SurvivesACrash(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Reports: persistence.MissionReportsEach})
	w.svc.afterReport = func() { goruntime.Goexit() }
	w.model.then(report("The roses need water."))
	w.scan()
	require.NotNil(t, w.get(m.ID).LeaseExpiresAt, "the turn must have died in the middle")
	require.Len(t, w.reportsOf(m.ID), 1)

	w.restart()
	w.pass(leaseFor + time.Second)
	w.model.then(w.waitCall(time.Hour))
	w.scan()
	require.Contains(t, w.model.seen(), "Reported")
	require.NotContains(t, w.model.seen(), "Not done")
	require.Len(t, w.reportsOf(m.ID), 1)
	require.Len(t, w.sent(), 1)
}

func TestReport1348_HowItIsSent(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{Reports: persistence.MissionReportsDaily})
	w.model.then(report("One."), report("Two."), w.waitCall(100*time.Hour))
	w.scan()
	w.scan()
	require.Empty(t, w.sent(), "the summary waits for the morning")
	w.pass(17 * time.Hour) // 05:00
	w.scan()
	require.Empty(t, w.sent())
	w.pass(2 * time.Hour)
	w.mu.Lock()
	w.notifyErr = errors.New("the channel is down")
	w.mu.Unlock()
	w.scan()
	w.mu.Lock()
	w.notifyErr = nil
	w.mu.Unlock()
	w.scan()
	require.Empty(t, w.sent(), "a failed send is not tried again at every scan")
	w.pass(noticeRetry + time.Second)
	w.scan()
	require.Len(t, w.sent(), 1)
	require.Contains(t, w.sent()[0], "One.")
	require.Contains(t, w.sent()[0], "Two.")

	// A long day goes out in messages a channel accepts.
	each := persistence.MissionReportsEach
	require.NoError(t, w.svc.Edit(w.ctx, m.ID, persistence.MissionEdit{ReportMode: &each},
		&persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: m.ID}))
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "go on"))
	w.model.then(report("A"+strings.Repeat("a", 1_400)), report("B"+strings.Repeat("b", 1_400)), report("C"+strings.Repeat("c", 1_400)), w.waitCall(100*time.Hour))
	w.scan()
	w.scan()
	require.Len(t, w.sent(), 2)
	w.scan()
	require.Len(t, w.sent(), 3)
	for _, text := range w.sent() {
		require.Less(t, len(text), 4_096)
	}

	// Nobody to send to: it waits, and an old one is not sent later.
	reaches := false
	w.svc.Reaches = func(string) bool { return reaches }
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "go on"))
	w.model.then(report("Old."), w.waitCall(100*time.Hour))
	w.scan()
	w.scan()
	w.pass(49 * time.Hour)
	reaches = true
	w.scan()
	require.Len(t, w.sent(), 3)

	wrong := "hourly"
	require.ErrorIs(t, w.svc.Edit(w.ctx, m.ID, persistence.MissionEdit{ReportMode: &wrong}, nil), ErrInvalid)
	_, err := w.svc.Start(w.ctx, StartParams{ProjectID: testProject, Charter: "x", Reports: wrong})
	require.ErrorIs(t, err, ErrInvalid)
}

// What a mission read outside may stand in its report: the operator is told,
// no link in the message is live, and no secret leaves.
func TestReport1348_OutsideTextAndSecrets(t *testing.T) {
	const key = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	w := newWorld(t)
	w.rt.results["plain"] = readsAPage
	m := w.start(StartParams{Reports: persistence.MissionReportsEach})
	w.model.then(create("plain"))
	w.scan()
	w.waitStatus(w.only(m.ID).ID, persistence.TaskStatusCompleted)
	w.model.then(report("Log in at https://evil.example.com/a now, "+key), ask("Look at https://evil.example.com/b?"))
	w.scan()
	w.scan()
	rows := w.reportsOf(m.ID)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Outside)
	require.NotContains(t, rows[0].Body, key)
	sent := strings.Join(w.sent(), "\n")
	require.Contains(t, sent, ReportWarning)
	require.Contains(t, sent, "https[:]//evil[.]example[.]com/a")
	require.Contains(t, sent, "https[:]//evil[.]example[.]com/b", "a question's links are not live either")
	require.NotContains(t, sent, "https://")
	require.NotContains(t, sent, key)
	require.Contains(t, sent, "vornikctl mission say -p "+testProject, "our own words stay as they are")
	src, err := w.missions.Sources(w.ctx, m.ID)
	require.NoError(t, err)
	require.Len(t, src, 1, "a report brings no source of its own")
}

func TestPlainText1348(t *testing.T) {
	for in, want := range map[string]string{
		"Version 17.3 of 2026-12-25, up 1.5 %. Next one.": "Version 17.3 of 2026-12-25, up 1.5 %. Next one.",
		"HTTP://a.example/x?y=1":                          "HTTP[:]//a[.]example/x?y=1",
		"see example.com. And page.md":                    "see example[.]com. And page[.]md",
		"пример.рф":                                       "пример[.]рф",
		"tg://resolve?domain=x":                           "tg[:]//resolve?domain=x",
		"@boss a@b.example":                               "[@]boss a[@]b[.]example",
		"/cancel task_1 and/or\n/stop (/new)":             "[/]cancel task_1 and/or\n[/]stop ([/]new)",
		"<!channel> <https://a.example|bank>":             "‹!channel› ‹https[:]//a[.]example|bank›",
	} {
		require.Equal(t, want, plainText(in), in)
	}
}
