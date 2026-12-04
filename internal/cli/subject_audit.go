package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"vornik.io/vornik/internal/persistence"
)

// auditSubjectVerb writes the one admin_audit row a subject verb owes (GitHub
// #961, GDPR design §4.29): who ran it (the OS user), the verb, the request,
// subject or artifact id it acted on, and counts and ids only in after, never
// an identifier's value or any item content. A disclosing verb calls it
// before it prints or writes anything and refuses on an error: a disclosure
// with no record is the gap this closes.
func auditSubjectVerb(ctx context.Context, audit persistence.AdminAuditRepository, verb, target string, after map[string]any) error {
	if audit == nil {
		return fmt.Errorf("subject %s: no admin_audit store, so the action cannot be recorded; refusing", verb)
	}
	body := "{}"
	if len(after) > 0 {
		b, err := json.Marshal(after)
		if err != nil {
			return fmt.Errorf("subject %s: audit record: %w", verb, err)
		}
		body = string(b)
	}
	return audit.Insert(ctx, &persistence.AdminAuditEntry{
		Principal: cliPrincipal(),
		Source:    "cli",
		Action:    "subject." + verb,
		Target:    target,
		After:     body,
	})
}

// auditSubjectChange is auditSubjectVerb for a verb whose change has already
// happened: a failed write returns an error naming what to record by hand,
// because the change stands either way (the `erase artifact` rule, §4.13).
func auditSubjectChange(ctx context.Context, audit persistence.AdminAuditRepository, verb, target string, after map[string]any) error {
	if err := auditSubjectVerb(ctx, audit, verb, target, after); err != nil {
		b, _ := json.Marshal(after)
		return fmt.Errorf("subject %s on %s COMPLETED but its admin_audit row failed to write (%w) — "+
			"record this manually: subject.%s on %s by %s, %s", verb, target, err, verb, target, cliPrincipal(), b)
	}
	return nil
}
