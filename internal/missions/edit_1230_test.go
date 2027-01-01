package missions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// A raised daily limit wakes a mission that sleeps at it, and the next turn
// runs under the new charter (GitHub #1230, design 10.17).
func TestEdit1230_EndsTheSleepAtTheLimit(t *testing.T) {
	w := newWorld(t)
	// Noon: the two hours below must not reach the next UTC day, where the limit
	// starts anew. Between 22:00 and 24:00 UTC this test failed (2026-12-24).
	now := w.now()
	w.pass(now.Truncate(24 * time.Hour).Add(12 * time.Hour).Sub(now))
	w.model.tokens = 100
	w.model.then(w.waitCall(time.Hour))
	m := w.start(StartParams{Charter: "The old charter.", DailyTokens: 50})
	w.scan()
	w.pass(2 * time.Hour)
	w.scan()
	require.NotNil(t, w.get(m.ID).NotBefore, "it sleeps at its limit")
	calls := w.model.callCount()

	charter, limit := "The new charter.", int64(100_000)
	entry := &persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: "user:u1", Source: "api", Action: "mission.edit", Target: m.ID}
	require.NoError(t, w.svc.Edit(w.ctx, m.ID, persistence.MissionEdit{Charter: &charter, DailyTokenLimit: &limit}, entry))
	w.scan()
	require.Greater(t, w.model.callCount(), calls)
	require.Contains(t, w.model.seen(), "The new charter.")
	require.NotContains(t, w.model.seen(), "The old charter.")
	require.Contains(t, w.model.seen(), "The operator changed the charter; it is the one above. The daily token limit is now 100000.")
}
