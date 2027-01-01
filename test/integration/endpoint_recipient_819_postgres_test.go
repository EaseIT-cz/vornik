//go:build integration
// +build integration

package integration_test

import (
	"testing"

	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #819, B1 on PostgreSQL; the calls are in endpoint_recipient_819_test.go.
func TestEndpointRecipient819_Postgres(t *testing.T) {
	db := connectDB(t)
	defer func() { _ = db.Close() }()
	runEndpointRecipient819(t, db, postgres.NewTaskLLMUsageRepository(db), postgres.NewChatAuditRepository(db))
}
