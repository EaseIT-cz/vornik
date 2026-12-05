//go:build integration

package postgres

import (
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #673: the companion OAuth contract on Postgres, where the
// concurrent-claim case meets real row locking.
func TestCompanionOAuth_PostgresContract_673(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunCompanionOAuthSuite(t, NewCompanionOAuthRepository(db.DB), NewAPIKeyRepository(db.DB))
}
