package service

import (
	"context"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/slack"
	"vornik.io/vornik/internal/taskreply"
)

// taskNotices is the record of messages about tasks (GitHub #1382;
// task-lifecycle-conversational-design.md section 20), nil without a database.
func (c *Container) taskNotices() *taskreply.Notices {
	if c.repos == nil || c.repos.TaskChatMessages == nil {
		return nil
	}
	return &taskreply.Notices{Store: c.repos.TaskChatMessages, Log: c.Logger.With().Str("component", "taskreply").Logger()}
}

// slackTaskReplies makes the channel record its messages about tasks, redact
// what it quotes, and
// returns what deals with the replies; nil, and no typed nil, when the daemon
// has no store for them. Call it before the channel starts.
func (c *Container) slackTaskReplies(ch *slack.Channel) conversation.TaskReplies {
	if c.secretsDetector != nil {
		ch.SetSecretsDetector(c.secretsDetector)
	}
	notices := c.taskNotices()
	if notices == nil || c.repos.Messages == nil || c.repos.Tasks == nil || c.repos.ChatAudit == nil {
		return nil
	}
	ch.SetSent(func(ctx context.Context, msg conversation.ChannelMessage, ts string) {
		notices.Sent(ctx, ch.Name(), msg, ts)
	})
	t := &taskreply.Threads{Notices: notices, Tasks: c.repos.Tasks, Messages: persistence.NewRestrictedCheckpoints(c.repos.Messages, c.DB), Audit: c.repos.ChatAudit, Disclosure: c.AIDisclosure}
	if c.Scheduler != nil {
		t.Waker = c.Scheduler
	}
	if c.Executor != nil {
		t.Teardown = c.Executor
	}
	return t
}
