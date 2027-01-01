//go:build integration

package cli

import (
	"testing"

	"vornik.io/vornik/internal/persistence/postgres"
)

func TestScanHistory1773_ReportsSkills_Postgres(t *testing.T) {
	db := dbcovSetup(t)
	runSkillScanSuite1773(t, postgresScanEnv(db), postgres.NewSkillRepository(db), postgres.NewAdminAuditRepository(db), dbcovUniqueProject("scan1773"))
}
