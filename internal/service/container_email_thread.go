package service

import (
	"context"
	"strings"
	"time"

	"vornik.io/vornik/internal/chatorigin"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The e-mail channel knows its threads only from the messages it received
// since the start. What is sent into a thread later (a task's outcome, a
// question, a reminder) must also work after a restart, and from the mailbox
// the person wrote to. Both are read from the chat audit, which has one row for
// each turn (conversation-channel-design.md, "E-mail outcomes", GitHub #1354).

// emailThreadTurn is the newest turn in the thread that a person wrote, nil
// when none is stored. Turns the daemon writes itself have no speaker.
func (c *Container) emailThreadTurn(ctx context.Context, sessionID string) *persistence.ChatAuditEntry {
	if c.repos == nil || c.repos.ChatAudit == nil || sessionID == "" {
		return nil
	}
	turns, err := c.repos.ChatAudit.List(ctx, persistence.ChatAuditFilter{ChatID: "email:" + sessionID, PageSize: 20})
	if err != nil {
		c.Logger.Warn().Err(err).Str("session_id", sessionID).Msg("email: the thread could not be looked up")
		return nil
	}
	for _, turn := range turns {
		if strings.Contains(turn.UserID, "@") {
			return turn
		}
	}
	return nil
}

// emailThread is email.Channel's thread lookup: who to write to, and the
// thread's subject.
func (c *Container) emailThread(ctx context.Context, sessionID string) (to, subject string) {
	turn := c.emailThreadTurn(ctx, sessionID)
	if turn == nil {
		return "", ""
	}
	return chatorigin.EmailAddrFromUserID(turn.UserID), dispatcher.SubjectOfTurn(turn.UserMessage)
}

// emailThreadMembers is email.Channel's record of who wrote in a thread before
// the restart (GitHub #1750), from the chat audit and from the stored
// conversation, whichever is still kept. A read that fails counts as a
// conversation of others: the person gets one of their own.
func (c *Container) emailThreadMembers(projectID string) func(ctx context.Context, sessionID, addr string) (known, member bool) {
	return func(ctx context.Context, sessionID, addr string) (known, member bool) {
		if c.repos == nil {
			return false, false
		}
		if c.repos.ChatAudit != nil {
			turns, err := c.repos.ChatAudit.List(ctx, persistence.ChatAuditFilter{ChatID: "email:" + sessionID, ProjectID: projectID, PageSize: 100})
			known = err != nil || len(turns) > 0
			for _, turn := range turns {
				if strings.EqualFold(chatorigin.EmailAddrFromUserID(turn.UserID), addr) {
					return true, true
				}
			}
		}
		if p := c.channelSessionPersister("email"); p != nil {
			history, found, err := p.LoadFor(ctx, sessionID, projectID)
			known = known || found || err != nil
			for _, m := range history {
				if from, _, _ := strings.Cut(m.Content, "\n"); m.Role == "user" && strings.EqualFold(from, "From: "+addr) {
					return true, true
				}
			}
		}
		return known, false
	}
}

// emailChannelForSession returns the mailbox of the project the thread belongs
// to, and the first one when that is not known. While a project's mailbox is
// off, a thread that no running mailbox owns gets none: it may be that
// project's (GitHub #1605).
func (c *Container) emailChannelForSession(sessionID string) *email.Channel {
	off := c.channelIsOff("email", func(*registry.Project) bool { return true })
	if (len(c.EmailChannels) > 1 || off) && len(c.EmailProjects) == len(c.EmailChannels) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if turn := c.emailThreadTurn(ctx, sessionID); turn != nil {
			for i, p := range c.EmailProjects {
				if p != nil && p.ID == turn.ProjectID && c.EmailChannels[i] != nil {
					return c.EmailChannels[i]
				}
			}
			if !off {
				c.Logger.Warn().Str("project_id", turn.ProjectID).Str("session_id", sessionID).
					Msg("email: the thread's project has no mailbox now; the first mailbox is used")
			}
		}
	}
	if off {
		c.Logger.Warn().Str("session_id", sessionID).Msg("email: a project's mailbox is off and no other one owns the thread; not sent")
		return nil
	}
	for _, ch := range c.EmailChannels {
		if ch != nil {
			return ch
		}
	}
	return nil
}
