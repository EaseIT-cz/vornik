package service

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/leaderelection"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskcancel"
)

// The end of a task is told to Slack, e-mail, the web chat and webhooks by the
// executor that ran it. A daemon that stopped, and the scheduler, the watchdog
// and the check for a changed workflow, which fail a task by themselves, told
// nobody (GitHub #1520; 05-scheduler.md). Telegram has its own list
// (internal/telegram/missed_ends.go), reminders their heartbeat.

const (
	endNoticeLook = 3 * time.Minute
	// endNoticeQuiet is how old an end must be before it counts as not told:
	// a younger one can have its notice on the way.
	endNoticeQuiet = 5 * time.Minute
	// endNoticeMaxAge is how old an end may be to be told late.
	endNoticeMaxAge = 24 * time.Hour
)

const lateEndText = "It ended earlier, but Vornik could not tell you then."

// endNotices tells the chat and the webhook that a task ended and records it.
type endNotices struct {
	tellers []executor.CompletionNotifier
	store   persistence.TaskEndNoticeRepository // nil: nothing is recorded or told late
	tasks   interface {
		Get(ctx context.Context, id string) (*persistence.Task, error)
	}
	log zerolog.Logger

	// The loop's own: told holds what it told and could not record, so that
	// nothing is told every three minutes.
	told    map[string]bool
	elector *leaderelection.Elector
	cancel  context.CancelFunc
	done    chan struct{}
}

// NotifyTaskCompleted implements executor.CompletionNotifier.
func (n *endNotices) NotifyTaskCompleted(ctx context.Context, task *persistence.Task, success bool, message string) {
	if task == nil || task.ID == "" {
		return
	}
	n.tell(ctx, task, success, message)
	n.markTold(ctx, task.ID)
}

func (n *endNotices) tell(ctx context.Context, task *persistence.Task, success bool, message string) {
	for _, t := range n.tellers {
		t.NotifyTaskCompleted(ctx, task, success, message)
	}
}

// markTold reports whether the record is written.
func (n *endNotices) markTold(ctx context.Context, taskID string) bool {
	if n.store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := n.store.MarkTold(ctx, taskID); err != nil {
		n.log.Warn().Err(err).Str("task_id", taskID).Msg("end notices: that a task's end was told could not be recorded; it may be told again")
		return false
	}
	return true
}

// tellMissed tells the ends that nobody told. An end older than endNoticeMaxAge
// is no news and is only recorded.
func (n *endNotices) tellMissed(ctx context.Context, now time.Time) {
	ids, err := n.store.Untold(ctx)
	if err != nil {
		if ctx.Err() == nil {
			n.log.Warn().Err(err).Msg("end notices: the ends that nobody told could not be read; they are looked for again")
		}
		return
	}
	told, tooOld := 0, 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		task, err := n.tasks.Get(ctx, id)
		if err != nil || task == nil {
			n.log.Warn().Err(err).Str("task_id", id).Msg("end notices: a task that ended could not be read; it is looked for again")
			continue
		}
		age := now.Sub(task.UpdatedAt)
		if age < endNoticeQuiet {
			continue
		}
		if n.told[id] || age > endNoticeMaxAge {
			if n.markTold(ctx, id) {
				delete(n.told, id) // a retry has an end of its own
			}
			tooOld++
			continue
		}
		success, text := task.Status == persistence.TaskStatusCompleted, lateEndText
		if task.Status == persistence.TaskStatusClosed {
			text = taskcancel.ClosedNotice // the row does not say more
		}
		n.tell(ctx, task, success, text)
		if !n.markTold(ctx, id) { // a chat that cannot be reached is recorded, and not tried again
			n.told[id] = true
		}
		told++
	}
	if told+tooOld > 0 {
		n.log.Info().Int("told", told).Int("only_recorded", tooOld).Msg("end notices: ends that nobody had told")
	}
}

func (n *endNotices) run(ctx context.Context) {
	defer close(n.done)
	tick := time.NewTicker(endNoticeLook)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if n.elector == nil || n.elector.IsLeader() {
			n.tellMissed(ctx, time.Now())
		}
	}
}

// endNoticeSink is the notifier for chats and webhooks, one for the whole
// daemon; nil when there is nobody to tell.
func (c *Container) endNoticeSink() executor.CompletionNotifier {
	c.endNoticesOnce.Do(func() {
		var tellers []executor.CompletionNotifier
		if p := c.a2aPushNotifier(); p != nil {
			tellers = append(tellers, p)
		}
		if n := c.chatCompletionSink(); n != nil {
			tellers = append(tellers, n)
		}
		if len(tellers) == 0 {
			return
		}
		c.endNotices = &endNotices{tellers: tellers, store: c.repos.TaskEndNotices, tasks: c.repos.Tasks,
			told: map[string]bool{}, log: c.Logger.With().Str("component", "end-notices").Logger()}
	})
	if c.endNotices == nil {
		return nil // not a nil *endNotices in an interface
	}
	return c.endNotices
}

// startEndNotices starts the look for ends that nobody told; startWork is its
// only caller.
func (c *Container) startEndNotices() {
	c.endNoticeSink()
	n := c.endNotices
	if n == nil || n.store == nil || n.cancel != nil || !c.capabilities().RunWorkers {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel, n.done = cancel, make(chan struct{})
	if n.elector = c.initWorkerElector("end_notices"); n.elector != nil {
		c.RegisterExtraElector(n.elector)
		go n.elector.Run(ctx)
	}
	go n.run(ctx)
}

func (c *Container) stopEndNotices(ctx context.Context) {
	n := c.endNotices
	if n == nil || n.cancel == nil {
		return
	}
	n.cancel()
	select {
	case <-n.done:
	case <-ctx.Done():
		c.Logger.Warn().Msg("end notices did not stop within the shutdown deadline")
	}
}
