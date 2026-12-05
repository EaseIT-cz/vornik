package sqlite_test

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #673: the companion OAuth contract on SQLite.
func TestCompanionOAuth_Contract_673(t *testing.T) {
	db := newTestDB(t)
	repotest.RunCompanionOAuthSuite(t, sqlite.NewCompanionOAuthRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB))
}
