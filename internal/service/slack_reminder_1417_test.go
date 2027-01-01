package service

// GitHub #1417: a reminder reaches the person of a Slack direct message through
// the app's sender_allowlist. The list is worth the app's own project, so it
// does not open the result of another one.

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/reminders"
)

// oneReminder1417 holds the reminder of one ended task.
type oneReminder1417 struct {
	persistence.ReminderRepository
	rem     persistence.Reminder
	errored string
}

func (r *oneReminder1417) ClaimDelivery(context.Context, string) (*persistence.Reminder, bool, error) {
	return &r.rem, true, nil
}

func (r *oneReminder1417) MarkErrored(_ context.Context, _, msg string) error {
	r.errored = msg
	return nil
}

func (r *oneReminder1417) FinalizeDelivery(context.Context, string, string, bool, *time.Time) error {
	return nil
}

func TestSlackReminder1417_AnAllowlistIsWorthTheAppsProject(t *testing.T) {
	for project, posts := range map[string]int{"b-owner": 1, "a-first": 0} {
		c, fake, _ := twoApps1119(t) // U1 is on both lists; the message belongs to b-owner's app
		repo := &oneReminder1417{rem: persistence.Reminder{ID: "r", OperatorID: "slack:U1", Channel: "slack",
			ChannelRef: "T1119/D_OWNED_B#main", ProjectID: project, Kind: persistence.ReminderKindTask, Content: "the numbers"}}
		n := reminders.NewCompletionNotifier(repo, &containerChannelResolver{c: c}, nil, zerolog.Nop(), time.Now)
		n.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t1", ProjectID: project}, true, "42")

		require.Len(t, fake.posts, posts, "project %s", project)
		require.Equal(t, posts == 0, repo.errored != "", "project %s: %q", project, repo.errored)
	}
}
