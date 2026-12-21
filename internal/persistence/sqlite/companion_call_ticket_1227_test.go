package sqlite_test

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #1227: the call-ticket contract on SQLite.
func TestCompanionCallTicket_Contract_1227(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionCallTicketSuite(t, sqlite.NewCompanionOAuthRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB))
}
