package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/reminders"
	"vornik.io/vornik/internal/telegram"
)

// GitHub #1447, found at: review, observed at production. A reminder that an
// administrator set under a plain name was sent without asking.

type channel1447 struct{ ch conversation.Channel }

func (c channel1447) ResolveChannel(string) conversation.Channel { return c.ch }

// due1447 is one due reminder.
type due1447 struct {
	persistence.ReminderRepository
	rem    *persistence.Reminder
	failed string
}

func (r *due1447) LeaseDue(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	if r.rem == nil {
		return nil, nil
	}
	due := []*persistence.Reminder{r.rem}
	r.rem = nil
	return due, nil
}

func (r *due1447) ReclaimStuckFiring(context.Context, time.Time, int) ([]*persistence.Reminder, error) {
	return nil, nil
}
func (r *due1447) MarkFired(context.Context, string) error       { return nil }
func (r *due1447) MarkSendStarted(context.Context, string) error { return nil }
func (r *due1447) MarkAttemptFailed(_ context.Context, _, msg string, _ persistence.ReminderAttemptOutcome) error {
	r.failed = msg
	return nil
}

func TestTelegramReminder1447_APlainName(t *testing.T) {
	for name, tc := range map[string]struct {
		operator, chat string
		sent           bool
	}{
		"a plain name, the person lost the project":  {"ops", "1412", false},
		"their own name, they lost the project":      {"telegram:1412", "1412", false},
		"a plain name, the person has the project":   {"ops", "7", true},
		"a plain name in a group, nobody to ask for": {"ops", "-1412", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld1446(t)
			repo := &due1447{rem: &persistence.Reminder{ID: "r1", OperatorID: tc.operator, Channel: "telegram", ChannelRef: tc.chat, ProjectID: "alpha",
				FireAt: time.Now().Add(-time.Second), Content: secret1446, Kind: persistence.ReminderKindText, CreatedVia: "api"}}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			reminders.New(reminders.Config{Repo: repo, Resolver: channel1447{telegram.NewChannel(w.bot)}, Logger: zerolog.Nop(), TickInterval: 20 * time.Millisecond, BatchSize: 5}).Run(ctx)
			require.Equal(t, tc.sent, strings.Contains(w.out.all(), secret1446))
			require.Equal(t, tc.sent, repo.failed == "", repo.failed)
		})
	}
}
