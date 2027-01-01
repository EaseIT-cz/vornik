//go:build integration
// +build integration

package integration_test

// GitHub #1703 (security audit #1697). Found at: review; a user observes it in
// what a later recall returns. The correction a chat's memory_correct carries
// was stored as a verified operator correction, never expiring, with no secret
// scan, although a model wrote it.

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/memory"
)

func TestIntegration_ChatCorrectionIsAChatDeposit_1703(t *testing.T) {
	h := newGH368Harness(t)
	ctx := context.Background()
	const secret = "sk-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	stale := h.chunk(t, "stale", "", "The fennmoor deploy token is kept in the vault entry fennmoor/deploy.")

	res, err := h.pipeline.IngestChatCorrection(ctx, h.project, "telegram", "42",
		"The fennmoor deploy token moved to the secrets store; the old value was "+secret+".")
	require.NoError(t, err)
	require.NotEmpty(t, res.ChunkIDs, "%+v", res)
	id := res.ChunkIDs[0]

	var content, role, status string
	var expires sql.NullTime
	require.NoError(t, h.db.QueryRow(`SELECT content, COALESCE(producer_role, ''), validation_status, expires_at
		FROM project_memory_chunks WHERE id = $1`, id).Scan(&content, &role, &status, &expires))
	require.NotContains(t, content, secret, "a chat correction skipped the secret scan")
	require.Contains(t, content, "[REDACTED:")
	require.Equal(t, "chat:telegram", role)
	require.NotEqual(t, "verified", status, "a model's words were stored as verified")
	require.True(t, expires.Valid, "a chat correction must expire")

	// A later claim refutes the stale chunk and leaves the correction alone.
	corrector := memory.NewCorrector(h.repo, h.searcher)
	out, err := corrector.RefuteClaim(ctx, h.project, "fennmoor deploy token moved to the secrets store", "", 1, false)
	require.NoError(t, err)
	require.Contains(t, fmt.Sprint(out.Skipped), id, "the claim has to match the correction, else this proves nothing")
	require.NotEqual(t, "refuted", gh436Status(t, h, id), "a claim refuted the chat's correction")
	refuted, err := corrector.RefuteByClaim(ctx, h.project, "fennmoor deploy token is kept in the vault entry", 1)
	require.NoError(t, err)
	if gh436Status(t, h, stale) != "refuted" {
		t.Fatalf("the stale chunk was not refuted: %+v", refuted)
	}
}
