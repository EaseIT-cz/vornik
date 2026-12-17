package service

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

type countingBudgetNotifier struct{ calls int }

func (c *countingBudgetNotifier) NotifyBudgetBreach(context.Context, string, string, string, budget.Decision) {
	c.calls++
}

// GitHub #1115, design amendment section C.4: every budget breach writes the
// budget_near_cap inbox event, at most one per project per UTC day, and
// still reaches the Telegram alert.
func TestBudgetEventNotifier_OnePerProjectPerDay(t *testing.T) {
	db := sqlitetest.Memory(t)
	events := sqlite.NewCompanionEventRepository(db.DB)
	next := &countingBudgetNotifier{}
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	n := &budgetEventNotifier{events: events, next: next, now: func() time.Time { return at }, log: zerolog.Nop()}
	ctx := context.Background()
	n.NotifyBudgetBreach(ctx, "proj-a", "soft", "daily", budget.Decision{SoftBreached: true})
	at = at.Add(10 * time.Hour)
	n.NotifyBudgetBreach(ctx, "proj-a", "hard", "daily", budget.Decision{Blocked: true})
	at = at.Add(6 * time.Hour) // the next UTC day
	n.NotifyBudgetBreach(ctx, "proj-a", "hard", "daily", budget.Decision{Blocked: true})
	if next.calls != 3 {
		t.Fatalf("Telegram alerts = %d, want 3", next.calls)
	}
	got, err := events.ReadAfter(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("events = %+v, want one per UTC day (2)", got)
	}
	for _, ev := range got {
		if ev.Kind != "inbox" || ev.State != "budget_near_cap" || ev.SubjectID != "proj-a" || ev.ProjectID != "proj-a" {
			t.Fatalf("event %+v", ev)
		}
	}
}

// With neither an event table nor a bot the gates keep their nil notifier.
func TestBudgetNotifier_NilWhenNothingWired(t *testing.T) {
	if n := (&Container{}).budgetNotifier(); n != nil {
		t.Fatalf("budgetNotifier = %#v, want nil", n)
	}
}
