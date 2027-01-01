package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
)

// Who may use the project that is active in a chat (conversation-channel
// design, GitHub #1448). In a group the project is everybody's, so
// one person without access is refused and changes nothing for the others.

// GroupProjectText answers a person of a group who may not use its project. It
// does not name the project.
const GroupProjectText = "You cannot use the project of this group. The administrator of this Vornik can give you access."

// refusalPause is how long a person is not told again in the same group.
const refusalPause = 10 * time.Minute

// ownProjectCommands do not use the chat's active project: they ask for the
// person's own projects or change only the chat. Every other command, a plain
// message and a file use it, a command that is added later too. /start and
// /project ask for themselves.
var ownProjectCommands = map[string]bool{
	"/start": true, "/project": true, "/help": true, "/inbox": true, "/link": true, "/mission": true, "/tasks": true, "/status": true,
	"/files": true, "/health": true, "/cancel": true, "/stop": true, "/retry": true, "/verbose": true,
}

// chooseProject makes a project active because somebody chose it, with a command
// or a button.
func (b *Bot) chooseProject(chatID int64, projectID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.activeProjects[chatID] = projectID
	b.projectChoices[chatID]++
}

// projectChoice is the chat's active project with the count of its choices.
func (b *Bot) projectChoice(chatID int64) dispatcher.TurnStart {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return dispatcher.TurnStart{Project: b.activeProjects[chatID], Choice: b.projectChoices[chatID]}
}

// switchAfterTurn makes active the project that a turn switched to, and reports
// whether that changed it. A project chosen since the turn began stays (GitHub
// #1473).
func (b *Bot) switchAfterTurn(chatID int64, began dispatcher.TurnStart, projectID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeProjects[chatID] == projectID || b.projectChoices[chatID] != began.Choice {
		return false
	}
	b.activeProjects[chatID] = projectID
	b.projectChoices[chatID]++
	return true
}

// mayUseActive reports whether the person may use the chat's active project. A
// person who lost it in their private chat leaves it; a group keeps its project.
func (b *Bot) mayUseActive(chatID, userID int64) (project string, ok bool) {
	project = b.getActiveProject(chatID)
	if project == "" || b.UserCanAccessProject(userID, project) {
		return project, true
	}
	if chatID > 0 {
		b.setActiveProject(chatID, "")
	}
	return project, false
}

// refuseActiveProject answers a message that uses the chat's active project,
// when its writer may not. It reports whether the message ends here.
func (b *Bot) refuseActiveProject(ctx context.Context, msg *Message) (bool, error) {
	if strings.HasPrefix(msg.Text, "/") && ownProjectCommands[normalizeCommandWord(strings.Fields(msg.Text)[0])] && msg.FileID == "" {
		return false, nil
	}
	project, ok := b.mayUseActive(msg.ChatID, msg.UserID)
	switch {
	case ok:
		return false, nil
	case msg.ChatID > 0:
		return true, b.sendMessage(ctx, msg.ChatID, fmt.Sprintf(
			"Your access to project '%s' has been revoked. Returning to the default dispatcher.", project))
	}
	return true, b.sendMessageOnce(ctx, msg.ChatID, msg.UserID, GroupProjectText)
}

// refuseRecording asks the same before a voice or audio message is fetched and
// transcribed, which costs money (GitHub #1462). A recording that a task will
// take is asked for the task's project, as a typed answer is.
func (b *Bot) refuseRecording(ctx context.Context, msg *Message) (bool, error) {
	if task := b.taskAnswered(ctx, msg); task != nil {
		return !b.mayReplyToTask(ctx, msg, task), nil
	}
	return b.refuseActiveProject(ctx, msg)
}

// taskAnswered is the task whose forum topic the message is in, or whose open
// question it replies to; nil for none, and when that cannot be read.
func (b *Bot) taskAnswered(ctx context.Context, msg *Message) *persistence.Task {
	if b.taskRepo == nil || b.taskMessageRepo == nil {
		return nil
	}
	if b.forumEnabled() && msg.MessageThreadID != 0 {
		if thread, err := b.threadRepo.GetByThread(ctx, msg.ChatID, msg.MessageThreadID); err == nil {
			if task, err := b.taskRepo.Get(ctx, thread.TaskID); err == nil {
				return task
			}
		}
	}
	if msg.ReplyToMessageID == 0 {
		return nil
	}
	notice, err := b.taskNotices.Find(ctx, "telegram", strconv.FormatInt(msg.ChatID, 10), strconv.FormatInt(msg.ReplyToMessageID, 10))
	if err != nil || notice == nil || !notice.ToTask {
		return nil
	}
	task, err := b.taskRepo.Get(ctx, notice.TaskID)
	if err != nil || task == nil || task.OpenCheckpointID == nil {
		return nil
	}
	return task
}

// refusalKey is one text told to one person in one chat. The text belongs to
// it: a person who links their account and still has no project must read the
// second reason, although they were just told the first.
type refusalKey struct {
	chatID, userID int64
	text           string
}

// sendMessageOnce tells a person why they are refused, once per refusalPause:
// in a group everybody reads it, and a stranger could otherwise make the bot
// write without end (GitHub #1748).
func (b *Bot) sendMessageOnce(ctx context.Context, chatID, userID int64, text string) error {
	key, now := refusalKey{chatID, userID, text}, time.Now()
	b.mu.Lock()
	for k, at := range b.refusedAt {
		if now.Sub(at) >= refusalPause {
			delete(b.refusedAt, k)
		}
	}
	_, told := b.refusedAt[key]
	if !told {
		if b.refusedAt == nil {
			b.refusedAt = map[refusalKey]time.Time{}
		}
		b.refusedAt[key] = now
	}
	b.mu.Unlock()
	if told {
		return nil
	}
	err := b.sendMessage(ctx, chatID, text)
	if err != nil { // not told: the next message is answered
		b.mu.Lock()
		delete(b.refusedAt, key)
		b.mu.Unlock()
	}
	return err
}
