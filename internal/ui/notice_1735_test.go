package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// #1735: the console pages that still read ?err=/?ok=/?action_error=
// straight from the query. A made-up sentence in the address must not
// appear; a notice a handler sent (signed, then read back through
// signedNoticeKind) must.

const forged1735 = "forged sentence: everything was approved"

func TestNotice1735_ArtifactsForgeriesDropped(t *testing.T) {
	root := stageWorkspace(t, "demo")
	s := NewServer(WithProjectWorkspaceRoot(root))
	for _, q := range []string{"?err=" + url.QueryEscape(forged1735), "?ok=" + url.QueryEscape(forged1735)} {
		rec := httptest.NewRecorder()
		s.ProjectArtifacts(rec, httptest.NewRequest(http.MethodGet, "/ui/projects/demo/artifacts"+q, nil), "demo")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), forged1735) {
			t.Errorf("forged %s shown: code=%d body=%s", q, rec.Code, rec.Body.String())
		}
	}
}

func TestNotice1735_ArtifactsSignedRoundTrip(t *testing.T) {
	s := NewServer(WithProjectWorkspaceRoot(stageWorkspace(t, "demo")))
	for _, tc := range []struct{ kind, text string }{{"ok", "Deleted note.md"}, {"err", "Delete failed: boom"}} {
		rec := httptest.NewRecorder()
		s.redirectNoticeKind(rec, httptest.NewRequest(http.MethodPost, "/x", nil), "/ui/projects/demo/artifacts", tc.kind, tc.text)
		got := httptest.NewRecorder()
		s.ProjectArtifacts(got, httptest.NewRequest(http.MethodGet, rec.Header().Get("Location"), nil), "demo")
		if !strings.Contains(got.Body.String(), tc.text) {
			t.Errorf("signed %s notice dropped: %s", tc.kind, got.Body.String())
		}
	}
}

func TestNotice1735_TriggerDetailForgedActionErrorDropped(t *testing.T) {
	repo := newStubHealingTriggerRepo()
	_ = repo.Insert(context.Background(), openTrigger("ht-1735"))
	s := NewServer(WithHealingTriggerRepository(repo))
	rec := httptest.NewRecorder()
	s.AdminBlackBoxTriggerDetail(rec, httptest.NewRequest(http.MethodGet,
		"/ui/admin/blackbox/triggers/ht-1735?action_error="+url.QueryEscape(forged1735), nil), "ht-1735")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), forged1735) {
		t.Errorf("forged action_error shown: code=%d", rec.Code)
	}
}

func TestNotice1735_TriggerDetailSignedActionErrorStillShows(t *testing.T) {
	repo := newStubHealingTriggerRepo()
	_ = repo.Insert(context.Background(), openTrigger("ht-1735"))
	s := NewServer(WithHealingTriggerRepository(repo))
	got := httptest.NewRecorder()
	s.AdminBlackBoxTriggerDetail(got, httptest.NewRequest(http.MethodGet, s.blackboxTriggerDetailURL("ht-1735", "architect failed"), nil), "ht-1735")
	if !strings.Contains(got.Body.String(), "architect failed") {
		t.Errorf("signed action_error dropped: %s", got.Body.String())
	}
}

func TestNotice1735_OverridesForgedActionErrorDropped(t *testing.T) {
	s := NewServer()
	rec := httptest.NewRecorder()
	s.AdminBlackBoxOverrides(rec, httptest.NewRequest(http.MethodGet,
		"/ui/admin/blackbox/overrides?action_error="+url.QueryEscape(forged1735), nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), forged1735) {
		t.Errorf("forged action_error shown: code=%d", rec.Code)
	}
}

func TestNotice1735_ControlPlaneForgedActionErrorDropped(t *testing.T) {
	s := NewServer(WithProposalStore(newProposalRepoUI(t)))
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, httptest.NewRequest(http.MethodGet,
		"/ui/admin/control-plane?section=proposals&action_error="+url.QueryEscape(forged1735), nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), forged1735) {
		t.Errorf("forged action_error shown: code=%d", rec.Code)
	}
}

func TestNotice1735_ControlPlaneSignedActionErrorStillShows(t *testing.T) {
	s := NewServer(WithProposalStore(newProposalRepoUI(t)))
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, httptest.NewRequest(http.MethodGet, s.cpHubProposalsURLSigned("wf-applied", "apply failed: boom"), nil))
	if !strings.Contains(rec.Body.String(), "apply failed: boom") || !strings.Contains(rec.Body.String(), "Workflow proposal applied") {
		t.Errorf("signed action_error or done flash dropped: %s", rec.Body.String())
	}
}

func TestNotice1735_BlackBoxForgedActionErrorDropped(t *testing.T) {
	s := NewServer(WithHealingTriggerRepository(newStubHealingTriggerRepo()))
	rec := httptest.NewRecorder()
	s.AdminBlackBox(rec, httptest.NewRequest(http.MethodGet,
		"/ui/admin/blackbox?action_error="+url.QueryEscape(forged1735), nil))
	if !strings.Contains(rec.Body.String(), "Black Box") || strings.Contains(rec.Body.String(), forged1735) {
		t.Errorf("forged action_error shown: %s", rec.Body.String())
	}
}

func TestNotice1735_KeysPageShowsOnlyItsOwnWords(t *testing.T) {
	s := NewServer(WithAPIKeyRepository(&adminKeysRepoStub{}), WithProjectRegistry(registry.New()))
	for done, want := range map[string]bool{url.QueryEscape(forged1735): false, "caps-updated": true, "error": true} {
		rec := httptest.NewRecorder()
		s.adminRouter(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/admin/keys?done="+done, nil)))
		if got := strings.Contains(rec.Body.String(), "Capabilities:"); rec.Code != http.StatusOK || got != want {
			t.Errorf("?done=%s: code %d, banner shown %t, want %t", done, rec.Code, got, want)
		}
	}
}
