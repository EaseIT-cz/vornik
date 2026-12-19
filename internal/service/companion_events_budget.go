package service

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/persistence"
)

// budgetEventNotifier is the budget.Notifier every budget gate receives
// (task creation through the API, webhooks, autonomy, the dispatcher and
// the shared creator; the executor's per-task cost gate; the UI). Each
// breach writes the budget_near_cap inbox event (GitHub #1115, design
// amendment section C.4), at most one per project per UTC day through its
// dedupe_key, then reaches the Telegram alert when a bot is wired. The
// event is written outside any transaction: no stored change goes with it.
type budgetEventNotifier struct {
	events persistence.CompanionEventRepository
	next   budget.Notifier // nil when no Telegram bot is wired
	now    func() time.Time
	log    zerolog.Logger

	// written holds the dedupe keys of today's events this process wrote,
	// checked before any transaction opens (GitHub #1150 C2b-F1): a refused
	// client repeating its call must not hold the event writer each time.
	// It keeps one UTC day; a restart writes each event at most once more,
	// and the dedupe index keeps the row unique.
	mu      sync.Mutex
	day     string
	written map[string]bool
}

// firstToday reports whether key was not yet written today, and marks it.
func (n *budgetEventNotifier) firstToday(key string, at time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if day := at.UTC().Format("2006-01-02"); day != n.day {
		n.day, n.written = day, map[string]bool{}
	}
	if n.written[key] {
		return false
	}
	n.written[key] = true
	return true
}

// forget unmarks key after a failed write, so the next breach retries it.
func (n *budgetEventNotifier) forget(key string) {
	n.mu.Lock()
	delete(n.written, key)
	n.mu.Unlock()
}

// NotifyBudgetBreach implements budget.Notifier.
func (n *budgetEventNotifier) NotifyBudgetBreach(ctx context.Context, projectID, level, period string, d budget.Decision) {
	if n.events != nil && projectID != "" {
		at := n.now()
		key := companionevents.BudgetDedupeKey(projectID, at)
		if n.firstToday(key, at) {
			ev := companionevents.Event{
				Kind: companionevents.KindInbox, SubjectID: projectID, State: "budget_near_cap",
				ProjectID: projectID, DedupeKey: key,
			}
			if _, _, err := companionevents.Record(ctx, n.events, nil, ev); err != nil {
				n.forget(key)
				n.log.Warn().Err(err).Str("project_id", projectID).Msg("companion event: budget_near_cap not recorded")
			}
		}
	}
	if n.next != nil {
		n.next.NotifyBudgetBreach(ctx, projectID, level, period, d)
	}
}

// budgetNotifier is the notifier the budget gates are wired with, or nil
// when there is neither an event table nor a Telegram bot.
func (c *Container) budgetNotifier() budget.Notifier {
	var events persistence.CompanionEventRepository
	if c.repos != nil {
		events = c.repos.CompanionEvents
	}
	var next budget.Notifier
	if c.TelegramBot != nil {
		next = c.TelegramBot
	}
	if events == nil && next == nil {
		return nil
	}
	return &budgetEventNotifier{events: events, next: next, now: time.Now, log: c.Logger}
}
