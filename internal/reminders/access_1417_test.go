package reminders

// GitHub #1417: access was checked when a reminder was set and never again. A
// person who lost the project went on getting its scheduled results and files,
// a recurring one without end, each paid from the project's budget.

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// asked1417 is a channel that answers whether a person still has access.
type asked1417 struct {
	stubChannel
	may      bool
	question [3]string
	to       string
}

func (c *asked1417) MayStillRead(session, person, project string) bool {
	c.question = [3]string{session, person, project}
	return c.may
}

func (c *asked1417) Send(ctx context.Context, msg conversation.ChannelMessage) (string, error) {
	c.to = msg.ChannelSpecific["to"]
	return c.stubChannel.Send(ctx, msg)
}

func reminder1417(kind persistence.ReminderKind, cron string) *persistence.Reminder {
	return &persistence.Reminder{ID: "r", OperatorID: "email:ann@example.com", Channel: "email", ChannelRef: "<root>",
		ProjectID: "p1", Kind: kind, CronExpr: cron, Content: "the numbers"}
}

func resolver1417(ch conversation.Channel) *stubResolver {
	return &stubResolver{channels: map[string]conversation.Channel{"email": ch}}
}

func TestReminder1417_TheHeartbeatAsksBeforeItSends(t *testing.T) {
	const daily = "0 7 * * *"
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	tomorrow := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		kind     persistence.ReminderKind
		cron     string
		operator string
		may      bool
		happens  bool
		outcome  persistence.ReminderAttemptOutcome
	}{
		"a text":                 {kind: persistence.ReminderKindText, outcome: persistence.ReminderAttemptOutcome{Kind: persistence.ReminderAttemptExpire}},
		"a recurring text":       {kind: persistence.ReminderKindText, cron: daily, outcome: persistence.ReminderAttemptOutcome{Kind: persistence.ReminderAttemptRearm, At: tomorrow}},
		"a task":                 {kind: persistence.ReminderKindTask, outcome: persistence.ReminderAttemptOutcome{Kind: persistence.ReminderAttemptExpire}},
		"a recurring task":       {kind: persistence.ReminderKindTask, cron: daily, outcome: persistence.ReminderAttemptOutcome{Kind: persistence.ReminderAttemptRearm, At: tomorrow}},
		"a text, with access":    {kind: persistence.ReminderKindText, may: true, happens: true},
		"a task, with access":    {kind: persistence.ReminderKindTask, may: true, happens: true},
		"set by nobody we know":  {kind: persistence.ReminderKindText, operator: "admin", happens: true},
		"a task set by an admin": {kind: persistence.ReminderKindTask, operator: "admin", happens: true},
	} {
		t.Run(name, func(t *testing.T) {
			repo, ch, creator := newStubRepo(), &asked1417{may: tc.may}, &stubCreator{}
			rem := reminder1417(tc.kind, tc.cron)
			if tc.operator != "" {
				rem.OperatorID = tc.operator
			}
			repo.queue = []*persistence.Reminder{rem}
			New(Config{Repo: repo, Resolver: resolver1417(ch), Creator: creator, Logger: zerolog.Nop(),
				Clock: func() time.Time { return now }}).tickOnce(context.Background())

			if happened := len(ch.sent)+creator.calls == 1; happened != tc.happens {
				t.Errorf("sent %d messages and made %d tasks; want something to happen: %v", len(ch.sent), creator.calls, tc.happens)
			}
			if got := repo.attempts["r"]; got != tc.outcome {
				t.Errorf("recorded %+v, want %+v", got, tc.outcome)
			}
			if !tc.happens && repo.errored["r"] != noAccess {
				t.Errorf("the reminder says %q", repo.errored["r"])
			}
			if want := [3]string{"<root>", "email:ann@example.com", "p1"}; tc.operator == "" && ch.question != want {
				t.Errorf("the channel was asked about %v, want %v", ch.question, want)
			}
			if tc.kind == persistence.ReminderKindText && tc.happens && tc.operator == "" && ch.to != "ann@example.com" {
				t.Errorf("the reminder went to %q, not to the person who set it", ch.to)
			}
		})
	}
}

// files1417 records for whom a file sender was asked.
type files1417 struct {
	sender captureReminderFileSender
	person string
}

func (f *files1417) ResolveReminderFileSender(_, _, person string) ReminderFileSender {
	f.person = person
	return f
}

func (f *files1417) SendArtifactFile(ctx context.Context, name string, content io.Reader, caption string) error {
	return f.sender.SendArtifactFile(ctx, name, content, caption)
}

// The person can lose access while the task runs.
func TestReminder1417_AFinishedResultIsNotSentWithoutAccess(t *testing.T) {
	for _, may := range []bool{false, true} {
		repo, ch, files := newStubRepo(), &asked1417{may: may}, &files1417{}
		repo.claim = reminder1417(persistence.ReminderKindTask, "0 7 * * *")
		artifacts := &mocks.MockArtifactRepository{ListFunc: func(context.Context, persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
			return []*persistence.Artifact{{ID: "a1", Name: "numbers.csv", ArtifactClass: persistence.ArtifactClassOutput}}, nil
		}}
		n := NewCompletionNotifier(repo, resolver1417(ch), nil, zerolog.Nop(), time.Now,
			WithArtifactDelivery(artifacts, stubReminderArtifactReader{"a1": []byte("secret")}, files, stubChildLister(nil)))
		n.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t1", ProjectID: "p1"}, true, "the numbers are 42")

		if (len(ch.sent) == 1) != may || (len(files.sender.names) == 1) != may {
			t.Errorf("access %v: %d messages and %d files were sent", may, len(ch.sent), len(files.sender.names))
		}
		if repo.finalized != may || (!may && repo.errored["r"] != noAccess) {
			t.Errorf("access %v: finalized %v, error %q", may, repo.finalized, repo.errored["r"])
		}
		if may && (ch.to != "ann@example.com" || files.person != "email:ann@example.com" || !bytes.Equal(files.sender.data[0], []byte("secret"))) {
			t.Errorf("the result went to %q and the file to %q", ch.to, files.person)
		}
	}
}
