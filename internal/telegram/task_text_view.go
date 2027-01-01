package telegram

import (
	"context"
	"errors"
	"strconv"

	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/chatview"
	"vornik.io/vornik/internal/report"
)

// SetTaskTextScrubber gives the bot's non-tool readers (/status, the
// follow-up block, the watcher push, the forum notice) the line scrubber for
// a task's stored error and status text (process-spawn-law design,
// "Amendment 2026-10-24 (#497)", L3); the service passes
// Container.logScrubber(). Unset, every line a non-operator chat would read
// is withheld.
func (b *Bot) SetTaskTextScrubber(s report.LineScrubber) { b.taskTextScrub = s }

// OperatorAudience implements chatview.AudienceViewer (#497 L2): the chat is
// a private chat (a private chat's id is its user's id, positive; a group's
// and a forum's are negative) and that user resolves, through the identity
// shim, to an admin principal. No shim, a legacy-only grant, an unknown user
// and a resolver failure are all false.
func (b *Bot) OperatorAudience(ctx context.Context, sessionID string) bool {
	return b.privateChat(ctx, sessionID).AdminLinked()
}

// privateChat is what the identity shim says of the person of a private chat;
// the zero Decision for any other chat.
func (b *Bot) privateChat(ctx context.Context, sessionID string) chatauth.Decision {
	if b == nil || b.identityShim == nil {
		return chatauth.Decision{}
	}
	chatID, err := strconv.ParseInt(sessionID, 10, 64)
	if err != nil || chatID <= 0 {
		return chatauth.Decision{}
	}
	authCtx, cancel := context.WithTimeout(ctx, authorizeBudget)
	defer cancel()
	return b.authorizeCtx(authCtx, chatID)
}

// AdministratorsAmong returns those of the chats that OperatorAudience admits.
// The error says that it found none and that the identity store did not answer
// for each, so "none" is not known (GitHub #1406).
func (b *Bot) AdministratorsAmong(ctx context.Context, sessions []string) (admins []string, err error) {
	unread := false
	for _, session := range sessions {
		d := b.privateChat(ctx, session)
		if d.AdminLinked() {
			admins = append(admins, session)
		}
		unread = unread || d.ResolverUnavailable
	}
	if len(admins) == 0 && unread {
		return nil, errors.New("telegram: the identity store did not answer")
	}
	return admins, nil
}

// OperatorAudience delegates to the bot, so the reminder and completion
// notifiers, which hold the channel adapter, read the same audience.
func (c *Channel) OperatorAudience(ctx context.Context, sessionID string) bool {
	if c == nil {
		return false
	}
	return c.bot.OperatorAudience(ctx, sessionID)
}

// taskTextView is the view a chat reads a task's stored text through.
func (b *Bot) taskTextView(ctx context.Context, chatID int64) func(string) string {
	return chatview.View(b.OperatorAudience(ctx, strconv.FormatInt(chatID, 10)), b.taskTextScrub)
}
