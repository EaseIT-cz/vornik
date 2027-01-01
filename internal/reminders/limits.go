package reminders

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"vornik.io/vornik/internal/persistence"
)

// Limits on a new reminder, the same for chat, vornikctl and the REST API
// (scheduled-reminders design §7, GitHub #1354). Fixed: no setting changes
// them. Reminders that already exist are not checked.
const (
	// MaxPendingPerOperator keeps a looping model from scheduling thousands.
	MaxPendingPerOperator = 50
	// MaxFutureWindow bounds a one-shot reminder; a cron schedule is exempt.
	MaxFutureWindow = 365 * 24 * time.Hour
	// MaxContentLength is in characters.
	MaxContentLength = 2000
)

// CheckLimits returns why rem may not be created, "" when it may. An error
// means that the limits could not be checked.
func CheckLimits(ctx context.Context, repo persistence.ReminderRepository, rem *persistence.Reminder, now time.Time) (string, error) {
	if utf8.RuneCountInString(rem.Content) > MaxContentLength {
		return fmt.Sprintf("the reminder text must be at most %d characters.", MaxContentLength), nil
	}
	if !rem.IsRecurring() && rem.FireAt.After(now.Add(MaxFutureWindow)) {
		return "the fire time is more than 365 days in the future (cap).", nil
	}
	n, err := repo.CountPendingByOperator(ctx, rem.OperatorID)
	if err != nil {
		return "", fmt.Errorf("failed to check pending cap: %w", err)
	}
	if n >= MaxPendingPerOperator {
		return fmt.Sprintf("you already have %d pending reminders (cap=%d). Cancel one with `vornikctl reminders cancel <id>` or wait for some to fire.", n, MaxPendingPerOperator), nil
	}
	return "", nil
}
