package service

// Wires the scheduled-reminders subsystem into the daemon. The
// Runner itself lives in internal/reminders; this file is the
// container glue (channel-resolver adapter + lifecycle).
//
// See https://docs.vornik.io

import (
	"context"
	"io"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/reminders"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/taskcreate"
	"vornik.io/vornik/internal/telegram"
)

// containerChannelResolver implements reminders.ChannelResolver
// against the container's wired channels. Phase B adds email +
// Slack alongside Telegram; webchat stays unmapped because the
// channel is request-scoped (constructed per page load in
// internal/ui/chat.go) and can't receive a daemon-initiated
// outbound today.
type containerChannelResolver struct {
	c *Container
}

type reminderTelegramFileSender struct {
	bot    *telegram.Bot
	chatID int64
}

func (s reminderTelegramFileSender) SendArtifactFile(ctx context.Context, fileName string, content io.Reader, caption string) error {
	return s.bot.SendDocumentReader(ctx, s.chatID, content, fileName, caption)
}

// containerReminderFileSenderResolver mirrors containerChannelResolver for
// attachment-capable destinations. Slack is selected by the team prefix in its
// durable session ref so multi-workspace deployments do not upload through the
// first unrelated bot token.
type containerReminderFileSenderResolver struct{ c *Container }

func (r *containerReminderFileSenderResolver) ResolveReminderFileSender(channel, channelRef, person string) reminders.ReminderFileSender {
	if r == nil || r.c == nil {
		return nil
	}
	switch channel {
	case "slack":
		if ch := r.c.slackChannelForSession(channelRef); ch != nil {
			return slackFileSender{channel: ch, sessionID: channelRef, disclosure: r.c.AIDisclosure}
		}
	case "email":
		if ch := r.c.emailChannelForSession(channelRef); ch != nil {
			return emailFileSender{ch: ch, sessionID: channelRef, to: reminders.EmailOf(channel, person), disclosure: r.c.AIDisclosure}
		}
	case "telegram":
		if r.c.TelegramBot == nil {
			return nil
		}
		chatID, err := strconv.ParseInt(channelRef, 10, 64)
		if err == nil {
			return reminderTelegramFileSender{bot: r.c.TelegramBot, chatID: chatID}
		}
	}
	return nil
}

// ResolveChannel returns the conversation.Channel for the given
// name. Empty / unknown names return nil so the runner records
// the row as errored rather than crashing.
//
// Multi-channel deployments (multiple Email/Slack channels, one
// per project) return the FIRST enabled instance. v1 deployments
// usually have ≤1 of each; per-project routing is a v1.3
// follow-on tied to the project_id column on
// dispatcher_reminders.
func (cr *containerChannelResolver) ResolveChannel(name string) conversation.Channel {
	if cr == nil || cr.c == nil {
		return nil
	}
	switch name {
	case "telegram":
		if cr.c.TelegramBot == nil {
			return nil
		}
		// *telegram.Bot itself does NOT implement conversation.Channel
		// — the adapter is *telegram.Channel, constructed via
		// NewChannel(bot). Before this fix, a direct type assertion
		// on the *Bot returned ok=false silently and every reminder
		// landed in status=firing with last_error="channel telegram
		// not configured" (rem_20260523220608 was the canary).
		return telegram.NewChannel(cr.c.TelegramBot)
	case "email":
		for _, ch := range cr.c.EmailChannels {
			if ch != nil {
				return ch
			}
		}
	case "slack":
		for _, ch := range cr.c.SlackChannels {
			if ch != nil {
				return ch
			}
		}
	}
	return nil
}

// ResolveChannelForSession implements conversation.SessionChannelResolver: for
// Slack it returns the app that owns the session (GitHub #1119), and nil when
// none does; for e-mail the mailbox of the project the thread belongs to
// (GitHub #1354); every other channel resolves by name.
// The daemon's one resolver picks the channel owning a session (GitHub
// #1119). conversation.ResolveForSession falls back to the by-name lookup
// for a resolver without this method; this assertion keeps the daemon's own
// resolver from silently losing it (GitHub #1150 B1-F7).
var _ conversation.SessionChannelResolver = (*containerChannelResolver)(nil)

func (cr *containerChannelResolver) ResolveChannelForSession(name, sessionID string) conversation.Channel {
	if cr == nil || cr.c == nil {
		return nil
	}
	if name == "email" {
		if ch := cr.c.emailChannelForSession(sessionID); ch != nil {
			return ch
		}
		return nil // not a typed nil: callers compare the interface with nil
	}
	if name != "slack" {
		return cr.ResolveChannel(name)
	}
	if ch := cr.c.slackChannelForSession(sessionID); ch != nil {
		return ch
	}
	return nil // not a typed nil: callers compare the interface with nil
}

// slackChannelForSession returns the Slack channel whose app owns sessionID
// (slack-channel-continuity.md, Amendment 2026-12-15): the only app on the
// session's team; else the app whose channel_allowlist lists a shared
// channel, or whose bot is in a DM. No owner, or more than one, is nil with
// a warning, never the first channel: before #1119 the first channel built
// (project ids sorted) took every push, and a second app's sessions failed.
func (c *Container) slackChannelForSession(sessionID string) *slack.Channel {
	teamID, channelID, ok := slack.SessionTeamChannel(sessionID)
	if !ok {
		return nil
	}
	var candidates []*slack.Channel
	for _, ch := range c.SlackChannels {
		if ch != nil && ch.ServesTeam(teamID) {
			candidates = append(candidates, ch)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// An app that is off still counts: the session may be its (GitHub #1605).
	if len(candidates) == 1 && !c.channelIsOff("slack", func(p *registry.Project) bool { return strings.TrimSpace(p.Slack.TeamID) == teamID }) {
		return candidates[0]
	}
	var owners []*slack.Channel
	for _, ch := range candidates {
		if strings.HasPrefix(channelID, "D") {
			if ch.OwnsDirectMessage(context.Background(), teamID, channelID) {
				owners = append(owners, ch)
			}
		} else if ch.AllowsSharedChannel(teamID, channelID) {
			owners = append(owners, ch)
		}
	}
	switch len(owners) {
	case 1:
		return owners[0]
	case 0:
		c.Logger.Warn().Str("session_id", sessionID).
			Msg("slack: no app on this team owns the session; push not sent")
	default:
		// validateSlackTeams keeps allowlists on a shared team disjoint, so
		// this is a configuration fault, not a routing choice.
		c.Logger.Warn().Str("session_id", sessionID).Int("owners", len(owners)).
			Msg("slack: more than one app owns the session; push not sent")
	}
	return nil
}

// reminderLister reads the reminders for the doctor. Nil when there are none to
// read: SQLite's repository only refuses (GitHub #1497).
func (c *Container) reminderLister() func(context.Context, persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	repo := c.reminderRepo()
	if repo == nil {
		return nil
	}
	return repo.List
}

// initReminders constructs the Runner, or returns nil to disable the
// heartbeat. Reminders are a leader-elected background worker AND a
// Postgres-only feature, so the runner only starts on a worker node backed by
// Postgres:
//
//   - Non-worker (ui/webhook): the leader elector is nil, so the runner would
//     poll lease_due ungated. On a webhook node that meant an error every 30s.
//   - SQLite: the reminder repository is an explicit "unsupported" stub whose
//     every method returns ErrSQLiteRemindersUnsupported, so polling it just
//     spams the log. (Incident 2026-06-12.)
func (c *Container) initReminders() *reminders.Runner {
	if c.skipNonWorker("reminders") {
		return nil
	}
	if c.Config.Database.Driver == "sqlite" {
		c.Logger.Info().Msg("reminders: disabled on sqlite backend (Postgres required)")
		return nil
	}
	if c.repos == nil || c.repos.Reminders == nil {
		c.Logger.Debug().Msg("reminders: repo not wired; heartbeat disabled")
		return nil
	}
	return reminders.New(reminders.Config{
		Repo:       c.repos.Reminders,
		Resolver:   &containerChannelResolver{c: c},
		AuditRepo:  c.repos.AdminAudit,
		Disclosure: c.AIDisclosure, // Art 50 notice on reminder pushes (GitHub #342)
		Logger:     c.Logger.With().Str("component", "reminders").Logger(),
		// Creator is deliberately left nil here — c.taskCreator doesn't
		// exist yet at this point in the boot sequence (initReminders
		// runs before initHTTPServer constructs it). Task-kind
		// reminders are enabled later, once the creator exists, by
		// RemindersSubsystem.Start calling Runner.SetCreator. See the
		// taskCreator field comment on Container.
	})
}

// containerTaskCreator adapts *taskcreate.Creator to reminders.TaskCreator
// so the reminders package stays decoupled from taskcreate.Params. Mirrors
// a2aTaskCreatorAdapter (container_a2a.go), the existing precedent for
// wrapping the shared task-creation core for a narrow consumer interface.
type containerTaskCreator struct {
	creator interface {
		Create(context.Context, taskcreate.Params) (*persistence.Task, error)
	}
}

// CreateScheduledTask implements reminders.TaskCreator. Maps the runner's
// narrow ScheduledTaskParams onto taskcreate.Params, tagging the task with
// CreationSource=SCHEDULED and threading the reminder id through
// ExtraContext so downstream consumers (audit, UI) can trace which
// reminder fired it.
func (a *containerTaskCreator) CreateScheduledTask(ctx context.Context, p reminders.ScheduledTaskParams) (string, error) {
	task, err := a.creator.Create(ctx, taskcreate.Params{
		ProjectID:      p.ProjectID,
		TaskType:       p.TaskType,
		Prompt:         p.Prompt,
		CreationSource: persistence.TaskCreationSourceScheduled,
		GoalOrigin:     persistence.TaskGoalOriginReminder,
		IdempotencyKey: p.IdempotencyKey,
		ExtraContext:   map[string]any{"scheduled_reminder_id": p.ReminderID},
	})
	if err != nil {
		return "", err
	}
	return task.ID, nil
}

// reminderCompletionNotifier builds the reminders completion notifier when
// its dependencies are wired: Postgres-backed repo + admin audit repo.
// Registered into the executor's completion-notifier fan-out from two
// call sites (container.go's Telegram-fallback block and
// EmailChannelsSubsystem.Start) — see subsystem_email_channels.go for
// why both exist. Returns nil (not registered) when reminders aren't
// available on this deployment.
func (c *Container) reminderCompletionNotifier() *reminders.CompletionNotifier {
	if c == nil || c.repos == nil || c.repos.Reminders == nil {
		return nil
	}
	if c.Config == nil || c.Config.Database.Driver != "postgres" {
		return nil
	}
	var opts []reminders.CompletionOption
	if c.repos.Artifacts != nil && c.artifactStore != nil {
		opts = append(opts, reminders.WithArtifactDelivery(
			c.repos.Artifacts,
			c.artifactStore,
			&containerReminderFileSenderResolver{c: c},
			c.repos.Tasks,
		))
	}
	opts = append(opts, reminders.WithDisclosure(c.AIDisclosure))                    // Art 50, GitHub #342
	opts = append(opts, reminders.WithTaskTextScrubber(c.taskTextScrubber()))        // #497
	opts = append(opts, reminders.WithRunReaders(c.repos.Tasks, c.repos.Executions)) // GitHub #1258
	return reminders.NewCompletionNotifier(
		c.repos.Reminders,
		&containerChannelResolver{c: c},
		c.repos.AdminAudit,
		c.Logger.With().Str("component", "reminders-notify").Logger(),
		nil,
		opts...,
	)
}

// reminderRepo is the reminder store, or nil where there is none: SQLite has a
// stand-in that fails every call, and the page said "no reminders" and the API
// 500 for it (GitHub #1541).
func (c *Container) reminderRepo() persistence.ReminderRepository {
	if c.repos == nil || c.repos.Reminders == nil || c.onSQLite() {
		return nil
	}
	return c.repos.Reminders
}

// onSQLite reports whether the stores that exist on PostgreSQL only are
// stand-ins that fail every call. The handlers say so when they get nil.
func (c *Container) onSQLite() bool {
	return c.Config != nil && c.Config.Database.Driver == "sqlite"
}
