//go:build integration

package postgres

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1227: the call-ticket contract on Postgres, where concurrent
// consumers meet real row locking.
func TestCompanionCallTicket_PostgresContract_1227(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCompanionCallTicketSuite(t, NewCompanionOAuthRepository(db.DB), NewAPIKeyRepository(db.DB))
}
