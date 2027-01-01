package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1670: AdminUserRevokeAccess had no handler test.
func TestAdminUserRevokeAccess1670(t *testing.T) {
	// Non-admin through adminRouter: default context has auth
	// enabled (no authEnabledKey) and no admin stamp, so the
	// router's re-check refuses before dispatch.
	t.Run("non-admin refused via adminRouter", func(t *testing.T) {
		repo := &stubUsersIdentityRepo{users: twoUserFixture()}
		audit := &stubAdminAuditRepo{}
		s := usersServer(repo, audit)
		rec := httptest.NewRecorder()
		s.adminRouter(rec, httptest.NewRequest(http.MethodPost, "/admin/users/user_await/revoke-access", nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status: want 403, got %d", rec.Code)
		}
		if len(repo.removed) != 0 || len(audit.rows) != 0 {
			t.Errorf("non-admin must not remove or audit: removed=%v audit=%d", repo.removed, len(audit.rows))
		}
	})
	t.Run("unknown user refused", func(t *testing.T) {
		repo := &stubUsersIdentityRepo{users: twoUserFixture()}
		audit := &stubAdminAuditRepo{}
		s := usersServer(repo, audit)
		rec := httptest.NewRecorder()
		s.AdminUserRevokeAccess(rec, httptest.NewRequest(http.MethodPost, "/admin/users/nope/revoke-access", nil), "nope")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status: want 404, got %d", rec.Code)
		}
		if len(repo.removed) != 0 || len(audit.rows) != 0 {
			t.Errorf("unknown user must not remove or audit: removed=%v audit=%d", repo.removed, len(audit.rows))
		}
	})
	t.Run("last admin refused", func(t *testing.T) {
		repo := &stubUsersIdentityRepo{users: []persistence.UserAdminView{
			{UserID: "only_admin", Role: "admin"},
			{UserID: "user_await", Role: ""},
		}}
		audit := &stubAdminAuditRepo{}
		s := usersServer(repo, audit)
		rec := httptest.NewRecorder()
		s.AdminUserRevokeAccess(rec, httptest.NewRequest(http.MethodPost, "/admin/users/only_admin/revoke-access", nil), "only_admin")
		if len(repo.removed) != 0 || len(audit.rows) != 0 {
			t.Errorf("last admin must not be removed or audited: removed=%v audit=%d", repo.removed, len(audit.rows))
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "cannot+revoke+the+last+admin") && !strings.Contains(loc, "cannot%20revoke%20the%20last%20admin") && !strings.Contains(loc, "cannot revoke the last admin") {
			t.Errorf("expected last-admin notice in redirect Location, got %q", loc)
		}
	})
	t.Run("success removes once and audits once", func(t *testing.T) {
		repo := &stubUsersIdentityRepo{users: twoUserFixture()}
		audit := &stubAdminAuditRepo{}
		s := usersServer(repo, audit)
		rec := httptest.NewRecorder()
		s.AdminUserRevokeAccess(rec, httptest.NewRequest(http.MethodPost, "/admin/users/user_await/revoke-access", nil), "user_await")
		if len(repo.removed) != 1 || repo.removed[0] != "user_await" {
			t.Errorf("removed: want [user_await], got %v", repo.removed)
		}
		if len(audit.rows) != 1 {
			t.Fatalf("audit rows: want 1, got %d", len(audit.rows))
		}
		if audit.rows[0].Action != "user.revoke_access" || audit.rows[0].Target != "user_await" {
			t.Errorf("audit row: want user.revoke_access/user_await, got %s/%s", audit.rows[0].Action, audit.rows[0].Target)
		}
	})
}
