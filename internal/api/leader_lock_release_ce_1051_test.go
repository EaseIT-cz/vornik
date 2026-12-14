package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1051 (found 2026-12-07 in production: CE 2026.12.2): the doctor's
// daemon_leader_locks_health tells a Community operator to run
// `vornikctl leader-lock release`, and the endpoint answered 501
// EDITION_UNSUPPORTED because it sat behind the Enterprise admin suite gate.
// The control is DeleteExpired's expiry predicate, not the admin suite: an
// admin-class key releases in both editions, as for POST /api/v1/doctor.

const orphan1051 = "control_plane_canary_guard"

// ceLeaderLockServer is a Community server: no admin suite (no
// WithAdminConfig, adminSurfacePresent false), admin-class keys wired.
func ceLeaderLockServer() (*Server, *fakeLeaderLocks) {
	locks := &fakeLeaderLocks{rows: map[string]*persistence.DaemonLeaderLock{
		orphan1051: llRow(orphan1051, 28*24*time.Hour, -27*24*time.Hour),
	}}
	s := llServer(locks, nil, &stubAdminAuditRepo{}, prometheus.NewRegistry())
	WithAdminClassKeys(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-admin"}})(s)
	return s, locks
}

func ceLeaderLockPost(s *Server, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/leader-locks/release",
		bytes.NewBufferString(`{"worker_ids":["`+orphan1051+`"],"reason":"orphaned, no elector on CE"}`))
	ctx := ContextWithAPIKeyForTesting(ContextWithAuthEnabled(req.Context(), true), key)
	w := httptest.NewRecorder()
	s.LeaderLockRelease(w, req.WithContext(ctx))
	return w
}

func TestLeaderLockRelease_CommunityAdminClassKeyReleases_1051(t *testing.T) {
	s, locks := ceLeaderLockServer()
	w := ceLeaderLockPost(s, "sk-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("an admin-class key on Community: HTTP %d %s, want 200", w.Code, w.Body.String())
	}
	var resp leaderLockReleaseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Results) != 1 || resp.Results[0].Outcome != "released" {
		t.Fatalf("want the orphan released, got %s (%v)", w.Body.String(), err)
	}
	if _, still := locks.rows[orphan1051]; still {
		t.Fatal("the expired orphan row must be gone")
	}
}

func TestLeaderLockRelease_CommunityRefusesANonAdminKey_1051(t *testing.T) {
	s, locks := ceLeaderLockServer()
	w := ceLeaderLockPost(s, "sk-project-or-static")
	if w.Code != http.StatusForbidden {
		t.Fatalf("a non-admin key: HTTP %d %s, want 403", w.Code, w.Body.String())
	}
	if _, still := locks.rows[orphan1051]; !still {
		t.Fatal("a refused call must release nothing")
	}
}

// Review f9fb: every caller class on this route, on Community, with one
// expired orphan row. Only an admin-class caller releases it.
func TestLeaderLockRelease_CallerClassMatrix_1051(t *testing.T) {
	body := `{"worker_ids":["` + orphan1051 + `"],"reason":"orphaned"}`
	cases := []struct {
		name string
		ctx  func(*http.Request) *http.Request
		want int
	}{
		{"admin-class key", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAPIKeyForTesting(ContextWithAuthEnabled(r.Context(), true), "sk-admin"))
		}, http.StatusOK},
		{"admin session", func(r *http.Request) *http.Request { return r.WithContext(stampSessionIdentity("admin")) }, http.StatusOK},
		{"auth off (the local operator)", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAuthEnabled(r.Context(), false))
		}, http.StatusOK},
		{"static or project key", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAPIKeyForTesting(ContextWithAuthEnabled(r.Context(), true), "sk-static"))
		}, http.StatusForbidden},
		{"agent per-task key", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAPIKeyForTesting(ContextWithAuthEnabled(r.Context(), true), "agent:task_1"))
		}, http.StatusForbidden},
		{"companion key", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAPIKeyForTesting(ContextWithAuthEnabled(r.Context(), true), "sk-vornik-companion"))
		}, http.StatusForbidden},
		{"tenant_admin session", func(r *http.Request) *http.Request { return r.WithContext(stampSessionIdentity("tenant_admin")) }, http.StatusForbidden},
		{"user session", func(r *http.Request) *http.Request { return r.WithContext(stampSessionIdentity("user")) }, http.StatusForbidden},
		{"no key, auth on", func(r *http.Request) *http.Request {
			return r.WithContext(ContextWithAuthEnabled(r.Context(), true))
		}, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, locks := ceLeaderLockServer()
			req := c.ctx(httptest.NewRequest(http.MethodPost, "/api/v1/admin/leader-locks/release", bytes.NewBufferString(body)))
			w := httptest.NewRecorder()
			s.LeaderLockRelease(w, req)
			if w.Code != c.want {
				t.Fatalf("HTTP %d %s, want %d", w.Code, w.Body.String(), c.want)
			}
			if _, still := locks.rows[orphan1051]; still == (c.want == http.StatusOK) {
				t.Fatalf("row present=%v after HTTP %d", still, w.Code)
			}
		})
	}
}

// Review f9fb: the expiry predicate is still the control on Community: a
// live lock survives an admin-class release.
func TestLeaderLockRelease_CommunityLiveLockSurvives_1051(t *testing.T) {
	s, locks := ceLeaderLockServer()
	locks.rows[orphan1051] = llRow(orphan1051, time.Second, time.Minute)
	w := ceLeaderLockPost(s, "sk-admin")
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
	}
	if _, still := locks.rows[orphan1051]; !still {
		t.Fatal("a live lock must survive the release")
	}
	var resp leaderLockReleaseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Results) != 1 || resp.Results[0].Outcome == "released" {
		t.Fatalf("want a refusal outcome, got %s", w.Body.String())
	}
}

// Review f9fb: Enterprise with admin.enabled false answered 404; an
// admin-class key now releases there too, and a non-admin key is refused.
func TestLeaderLockRelease_EnterpriseAdminDisabled_1051(t *testing.T) {
	for key, want := range map[string]int{"sk-admin": http.StatusOK, "sk-static": http.StatusForbidden} {
		s, _ := ceLeaderLockServer()
		s.adminSurfacePresent = true
		s.adminConfig = config.AdminConfig{Enabled: false, AllowedKeys: []string{"sk-admin"}}
		if w := ceLeaderLockPost(s, key); w.Code != want {
			t.Errorf("%s: HTTP %d %s, want %d", key, w.Code, w.Body.String(), want)
		}
	}
}
