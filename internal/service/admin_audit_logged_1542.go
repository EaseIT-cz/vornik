package service

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// loggedAdminAudit logs an audit row that could not be stored. Most callers
// drop the error, because the change they record is made already; the trail
// then had a gap that nothing told of (GitHub #1542).
type loggedAdminAudit struct {
	persistence.AdminAuditRepository
	log zerolog.Logger
}

func (a loggedAdminAudit) Insert(ctx context.Context, e *persistence.AdminAuditEntry) error {
	// The change is made: a caller that hangs up now must not leave it
	// without a record.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := a.AdminAuditRepository.Insert(ctx, e)
	if err != nil && e != nil {
		// Not Target, Before or After: they can hold a person's data.
		a.log.Error().Err(err).Str("action", e.Action).Str("principal", e.Principal).Str("source", e.Source).
			Msg("the audit trail has a gap: this action was done and its row was not stored")
	}
	return err
}

// logAuditFailures wraps the admin audit repository. It runs wherever c.repos
// is built, before the log forwarder's own wrapper.
func (c *Container) logAuditFailures() {
	if c.repos != nil && c.repos.AdminAudit != nil {
		c.repos.AdminAudit = loggedAdminAudit{c.repos.AdminAudit, c.Logger}
	}
}
