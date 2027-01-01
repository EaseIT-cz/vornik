package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
)

// auditMemoryChange writes who changed a project's memory in bulk. In tx, so no
// such change is made without its record (GitHub #1515, #1529).
func auditMemoryChange(ctx context.Context, tx postgres.DBTX, action, projectID string, after map[string]any) error {
	raw, err := json.Marshal(after)
	if err != nil {
		return fmt.Errorf("record the change: %w", err)
	}
	if err := postgres.NewAdminAuditRepository(tx).Insert(ctx, &persistence.AdminAuditEntry{
		Principal: cliPrincipal(), Source: "cli", Action: action, Target: "project:" + projectID, After: string(raw),
	}); err != nil {
		return fmt.Errorf("nothing was changed: the audit row could not be written: %w", err)
	}
	return nil
}
