package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// #1400 (2026-12-26): a held memory entry or a reminder that could not be
// read was reported as not found, so an outage looked like a missing id.
func TestStoreFailure_1400_IsNotAMissingID(t *testing.T) {
	srv := NewServer(WithReminderRepository(&uiReminderRepo{getErr: errors.New("connection lost at db.internal")}))
	srv.memoryQuarantine = &uiStubQuarantineRepo{getFn: func(context.Context, string) (*persistence.MemoryQuarantineItem, error) {
		return nil, errors.New("connection lost at db.internal")
	}}
	for name, call := range map[string]func(http.ResponseWriter, *http.Request){
		"cancel":     func(w http.ResponseWriter, r *http.Request) { srv.ReminderCancel(w, r, "a") },
		"pause":      func(w http.ResponseWriter, r *http.Request) { srv.ReminderPause(w, r, "a") },
		"resume":     func(w http.ResponseWriter, r *http.Request) { srv.ReminderResume(w, r, "a") },
		"delete":     func(w http.ResponseWriter, r *http.Request) { srv.ReminderDelete(w, r, "a") },
		"quarantine": func(w http.ResponseWriter, r *http.Request) { srv.MemoryQuarantineAction(w, r, "p1") },
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("id=q1&action=drop"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		call(rec, req)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "db.internal") {
			t.Errorf("%s: HTTP %d %q, want 500 without the store's text", name, rec.Code, rec.Body.String())
		}
	}
}
