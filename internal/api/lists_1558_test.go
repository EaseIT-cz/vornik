package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1558: a typing mistake in a filter was ignored or gave an empty list.
func TestListReminders1558_RefusesAFilterItDoesNotKnow(t *testing.T) {
	for query, want := range map[string]int{
		"": 200, "status=pending": 200, "status=awaiting_task&limit=500": 200,
		"limit=501":      200, // read as 500, as in the other lists
		"status=waiting": 400, "limit=0": 400, "limit=ten": 400,
	} {
		s := NewServer(WithLogger(zerolog.Nop()), WithReminderRepository(&reminderRepoSpy{}))
		rec := httptest.NewRecorder()
		s.ListReminders(rec, httptest.NewRequest(http.MethodGet, "/api/v1/reminders?"+query, nil))
		if rec.Code != want {
			t.Errorf("%q: %d %s, want %d", query, rec.Code, rec.Body.String(), want)
		}
	}
}

// GitHub #1558: "vornikctl key list" of a project that does not exist said
// that it had no keys. What a removed project left behind stays visible.
func TestListAPIKeys1558_AnUnknownProjectIsNotAnEmptyOne(t *testing.T) {
	list := func(repo persistence.APIKeyRepository) *httptest.ResponseRecorder {
		s := newAPIKeyServer(repo)
		s.projectRegistry = registry.New()
		rec := httptest.NewRecorder()
		s.ListAPIKeys(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/gone/keys", nil))
		return rec
	}
	if rec := list(&memAPIKeyRepo{}); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Project not found: gone") {
		t.Errorf("no such project: %d %s", rec.Code, rec.Body.String())
	}
	left := &memAPIKeyRepo{rows: []*persistence.APIKey{{ID: "k1", ProjectID: "gone", Name: "old"}}}
	if rec := list(left); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "k1") {
		t.Errorf("a removed project's key: %d %s", rec.Code, rec.Body.String())
	}
}
