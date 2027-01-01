//go:build integration

package cli

import (
	"testing"

	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1451 on Postgres, the driver the command runs on: its cancelled query
// and its rewrite after a stop are the driver's behaviour.
func TestScanHistory1451_StoppedApplyKeepsItsRecord_Postgres(t *testing.T) {
	db := dbcovSetup(t)
	project := dbcovUniqueProject("scan1451")
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tool_audit_log WHERE project_id = $1`, project)
		_, _ = db.Exec(`DELETE FROM secret_redaction_audit WHERE project_id = $1`, project)
		_, _ = db.Exec(`DELETE FROM admin_audit WHERE target = $1`, project)
	})
	runStoppedApplySuite1451(t, postgresScanEnv(db), postgres.NewAdminAuditRepository(db), project)
}

func TestScanHistory1451_StepPromptIsRedacted_Postgres(t *testing.T) {
	db := dbcovSetup(t)
	runStepPromptSuite1451(t, postgresScanEnv(db), dbcovUniqueProject("prompt1451"))
	runStepTextColumnsSuite1451(t, postgresScanEnv(db), dbcovUniqueProject("columns1451"))
}
