package telegram

import (
	"context"
	"time"

	"vornik.io/vornik/internal/leaderelection"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcancel"
)

// missedEndMaxAge is how old an end may be to be told late. An older
// one is no news: its chat is taken off the list without a message.
const missedEndMaxAge = 24 * time.Hour

// missedEndText stands in for the result's own message, which is not read
// again; a chat in full mode gets it with the links to the files.
const missedEndText = "Vornik restarted before it could tell you. The result is on the task's page."

const (
	// missedEndLook is how often the leader looks for ends that nobody told: in
	// a cluster the node that ran the task can die while this one, long since
	// started, polls Telegram (GitHub #1546).
	missedEndLook = 3 * time.Minute
	// missedEndQuiet is how old an end must be by then. A younger one has its
	// notice on the way, perhaps on another node.
	missedEndQuiet = 5 * time.Minute
)

// watchMissedEnds looks once for what was missed before started, and then
// again and again for as long as this node leads.
func (b *Bot) watchMissedEnds(ctx context.Context, started time.Time, every time.Duration) {
	defer b.wg.Done()
	told := map[string]bool{}
	b.tellMissedEnds(ctx, started, told)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.stopChan:
			return
		case <-tick.C:
		}
		if b.leaderGate != nil && !b.leaderGate.IsLeader() {
			continue
		}
		if ok, _ := leaderelection.DangerousWriteAllowed(ctx, b.leaderGate); !ok {
			continue
		}
		b.tellMissedEnds(ctx, time.Now().Add(-missedEndQuiet), told)
	}
}

// tellMissedEnds tells the chats that wait for a task which ended before
// that time: its daemon stopped between the end and the message (GitHub #1514,
// 05-scheduler.md). A task that ended later has its own notice on the way.
// told holds the tasks this process has told: one is never told again, also
// when its row could not be removed.
func (b *Bot) tellMissedEnds(ctx context.Context, before time.Time, told map[string]bool) {
	if b.watcherRepo == nil || b.taskRepo == nil {
		return
	}
	ids, err := b.watcherRepo.WatchedTasks(ctx)
	if err != nil {
		b.logger.Warn().Err(err).Msg("notify: the chats that wait for a task could not be read; an end that was missed is not told now")
		return
	}
	sent, dropped := 0, 0
	for _, id := range ids {
		select {
		case <-ctx.Done():
			return
		case <-b.stopChan:
			return
		default:
		}
		task, err := b.taskRepo.Get(ctx, id)
		if err != nil || task == nil || !task.Status.IsTerminal() || !task.UpdatedAt.Before(before) {
			continue
		}
		if told[id] || before.Sub(task.UpdatedAt) > missedEndMaxAge {
			if err := b.watcherRepo.RemoveWatchers(ctx, id); err != nil {
				b.logger.Warn().Err(err).Str("task_id", id).Msg("notify: an old watcher could not be removed")
				continue
			}
			dropped++
			continue
		}
		success, text := task.Status == persistence.TaskStatusCompleted, missedEndText
		switch {
		case task.LastError != nil && *task.LastError != "" && !success:
			text = *task.LastError
		case task.Status == persistence.TaskStatusClosed:
			text = taskcancel.ClosedNotice // as when it is closed: the row does not say more
		}
		told[id] = true // a chat that cannot be reached is not tried again either
		b.NotifyTaskCompleted(ctx, task, success, text)
		sent++
	}
	if sent+dropped > 0 {
		b.logger.Info().Int("watched", len(ids)).Int("told", sent).Int("too_old", dropped).
			Msg("notify: ends that were missed when a daemon stopped")
	}
}
