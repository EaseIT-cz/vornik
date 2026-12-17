package api

// GitHub #1115 stage 3: the companion_subscriptions doctor check names
// failing, disabled and stuck subscriptions, with the examined count.
// Found at: design (section G); tested at integration on SQLite rows.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

func TestDoctorCompanionSubscriptions1115(t *testing.T) {
	h := &DoctorHandlers{}
	assert.Equal(t, "SKIPPED", h.checkCompanionSubscriptions(context.Background()).Status)

	db := sqlitetest.Memory(t)
	subs := sqlite.NewCompanionSubscriptionRepository(db.DB)
	requests := sqlite.NewApproverDeviceRepository(db.DB)
	h.SetCompanionSubscriptions(subs, requests)
	ctx := context.Background()
	now := time.Now().UTC()
	put := func(s persistence.CompanionSubscription) {
		t.Helper()
		require.NoError(t, subs.Upsert(ctx, s))
	}
	check := h.checkCompanionSubscriptions(ctx)
	assert.Equal(t, "OK", check.Status)
	assert.Contains(t, check.Message, "0 subscriptions examined")

	recent, old := now.Add(-time.Hour), now.Add(-30*time.Hour)
	put(persistence.CompanionSubscription{APIKeyID: "k-ok", URL: "https://a.example/", Kinds: []string{"run"}, State: "active", FailingSince: &recent})
	put(persistence.CompanionSubscription{APIKeyID: "k-failing", URL: "https://b.example/", Kinds: []string{"run"}, State: "active", FailingSince: &old})
	put(persistence.CompanionSubscription{APIKeyID: "k-disabled", URL: "https://c.example/", Kinds: []string{"run"}, State: "disabled"})
	require.NoError(t, requests.CreateRequest(ctx, persistence.AgentApprovalRequestRow{ID: "apr-live", Namespace: "ns", Kind: persistence.ApprovalKindWideningChange,
		Sentence: "s", Rendered: []byte(`{}`), RenderedSHA256: "x", Status: persistence.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}))
	require.NoError(t, requests.CreateRequest(ctx, persistence.AgentApprovalRequestRow{ID: "apr-gone", Namespace: "ns", Kind: persistence.ApprovalKindWideningChange,
		Sentence: "s", Rendered: []byte(`{}`), RenderedSHA256: "y", Status: persistence.ApprovalPending, CreatedAt: now.Add(-8 * 24 * time.Hour), ExpiresAt: now.Add(-time.Hour)}))
	put(persistence.CompanionSubscription{APIKeyID: "k-waiting", URL: "https://d.example/", Kinds: []string{"run"}, State: "pending_approval", ApprovalRequestID: "apr-live"})
	put(persistence.CompanionSubscription{APIKeyID: "k-stuck", URL: "https://e.example/", Kinds: []string{"run"}, State: "pending_approval", ApprovalRequestID: "apr-gone"})

	check = h.checkCompanionSubscriptions(ctx)
	assert.Equal(t, "WARNING", check.Status)
	assert.Contains(t, check.Message, "5 subscriptions examined")
	joined := strings.Join(check.Items, "\n")
	assert.Len(t, check.Items, 3, joined)
	assert.Contains(t, joined, "k-failing")
	assert.Contains(t, joined, "k-disabled")
	assert.Contains(t, joined, "k-stuck")
	assert.NotContains(t, joined, "k-ok")
	assert.NotContains(t, joined, "k-waiting")
}
