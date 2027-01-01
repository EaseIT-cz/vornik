package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1670: MemoryOperatorAction set path + unknown action.
func TestMemoryOperatorActionSet1670(t *testing.T) {
	mk := func() (*stubOperatorProfiles, *stubAdminAuditRepo, *Server) {
		profiles := &stubOperatorProfiles{rows: []*persistence.OperatorProfile{
			{OperatorID: "tg:42", Structured: []byte(`{}`)},
		}}
		audit := &stubAdminAuditRepo{}
		return profiles, audit, NewServer(WithOperatorProfileSource(profiles), WithAdminAuditRepository(audit))
	}
	do := func(s *Server, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/ui/memory/operators/tg:42", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		s.MemoryOperatorAction(rec, withAdminUI(req), "tg:42")
		return rec
	}
	t.Run("set with no key refused", func(t *testing.T) {
		profiles, audit, s := mk()
		rec := do(s, url.Values{"action": {"set"}, "value": {"v"}})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "key is required") {
			t.Fatalf("want 200 with refusal notice, got %d body=%q", rec.Code, rec.Body.String())
		}
		if len(profiles.setKeys) != 0 || len(audit.rows) != 0 {
			t.Errorf("no SetKey/audit on missing key: setKeys=%v audit=%d", profiles.setKeys, len(audit.rows))
		}
	})
	t.Run("set with unknown key refused", func(t *testing.T) {
		profiles, audit, s := mk()
		rec := do(s, url.Values{"action": {"set"}, "key": {"bogus"}, "value": {"v"}})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "unknown key") {
			t.Fatalf("want 200 with refusal notice, got %d body=%q", rec.Code, rec.Body.String())
		}
		if len(profiles.setKeys) != 0 || len(audit.rows) != 0 {
			t.Errorf("no SetKey/audit on unknown key: setKeys=%v audit=%d", profiles.setKeys, len(audit.rows))
		}
	})
	t.Run("set success calls SetKey and audits", func(t *testing.T) {
		profiles, audit, s := mk()
		rec := do(s, url.Values{"action": {"set"}, "key": {"time_zone"}, "value": {"Europe/Prague"}})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Updated time_zone.") {
			t.Fatalf("want 200 with Updated notice, got %d body=%q", rec.Code, rec.Body.String())
		}
		if len(profiles.setKeys) != 1 || profiles.setKeys[0] != "tg:42|time_zone|Europe/Prague" {
			t.Errorf("setKeys: want [tg:42|time_zone|Europe/Prague], got %v", profiles.setKeys)
		}
		if len(audit.rows) != 1 || audit.rows[0].Action != "operator_profile.updated" || audit.rows[0].Target != "tg:42" {
			t.Fatalf("want 1 operator_profile.updated audit for tg:42, got %+v", audit.rows)
		}
	})
	t.Run("set with empty value removes key and audits", func(t *testing.T) {
		profiles, audit, s := mk()
		rec := do(s, url.Values{"action": {"set"}, "key": {"time_zone"}, "value": {""}})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Removed time_zone.") {
			t.Fatalf("want 200 with Removed notice, got %d body=%q", rec.Code, rec.Body.String())
		}
		if len(profiles.setKeys) != 1 || profiles.setKeys[0] != "tg:42|time_zone|" {
			t.Errorf("setKeys: want [tg:42|time_zone|], got %v", profiles.setKeys)
		}
		if len(audit.rows) != 1 {
			t.Errorf("audit rows: want 1, got %d", len(audit.rows))
		}
	})
	t.Run("unknown action refused", func(t *testing.T) {
		profiles, audit, s := mk()
		rec := do(s, url.Values{"action": {"bogus"}})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status: want 400, got %d", rec.Code)
		}
		if len(profiles.setKeys) != 0 || len(audit.rows) != 0 {
			t.Errorf("no SetKey/audit on unknown action: setKeys=%v audit=%d", profiles.setKeys, len(audit.rows))
		}
	})
}
