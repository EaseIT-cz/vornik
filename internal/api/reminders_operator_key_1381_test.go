package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1381, found by the journey TestKilledWhileAReminderGoesOut: a
// Community daemon has no admin surface, so the reminder API took the
// operator's admin key for an ordinary one and listed nothing. Another key
// still sees only its own, and cannot cancel another operator's.
func TestReminders_OperatorKeyInCommunity_1381(t *testing.T) {
	for key, sees := range map[string]bool{"sk-operator": true, "sk-other": false} {
		repo := &reminderRepoSpy{rows: map[string]*persistence.Reminder{"r-1": testReminder("r-1", "", "telegram:42")}}
		s := NewServer(WithReminderRepository(repo),
			WithAdminClassKeys(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}))
		req := httptest.NewRequest(http.MethodGet, "/api/v1/reminders", nil)
		ctx := ContextWithAPIKeyForTesting(context.WithValue(req.Context(), authEnabledKey, true), key)
		rec := httptest.NewRecorder()
		s.ListReminders(rec, req.WithContext(ctx))
		require.Equal(t, http.StatusOK, rec.Code)
		cancel := httptest.NewRecorder()
		s.CancelReminder(cancel, httptest.NewRequest(http.MethodPost, "/api/v1/reminders/r-1/cancel", nil).WithContext(ctx), "r-1")
		if sees {
			require.Less(t, cancel.Code, 300, cancel.Body.String())
			require.Empty(t, repo.lastListArg.OperatorID, "the operator sees every owner's reminders")
			require.Contains(t, rec.Body.String(), "r-1")
		} else {
			require.Equal(t, http.StatusNotFound, cancel.Code, "as for a missing id (GitHub #1400)")
			require.NotEmpty(t, repo.lastListArg.OperatorID, "another key is limited to its own")
			require.NotContains(t, rec.Body.String(), "r-1")
		}
	}
}
