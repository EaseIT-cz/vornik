package persistence

import (
	"context"
	"time"
)

// AuditContext is the context for the audit row of a change that is made
// already: the caller's end or deadline does not stop it, 10 s do.
func AuditContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}
