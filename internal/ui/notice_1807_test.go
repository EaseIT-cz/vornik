package ui

// Regression tests for GitHub #1807: a long error text in a redirect
// Location must be capped at 200 bytes through textutil.TruncateBytes
// (rune-safe), on every branch that carries an error text. The hub
// branch of cpAwareCandidateRedirect previously put errMsg into the
// signed notice verbatim; the native branch and its siblings cut with
// a raw [:200] slice that could split a multi-byte UTF-8 character.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// straddlingNotice builds a text whose byte 200 lands inside a
// multi-byte rune: 199 ASCII bytes, then a 2-byte 'é'. A raw [:200]
// cut leaves a lone continuation byte; TruncateBytes backs off to 199.
func straddlingNotice() string {
	return strings.Repeat("x", 199) + "éééé"
}

func noticeOf(t *testing.T, rawurl string) string {
	t.Helper()
	u, err := url.Parse(rawurl)
	if err != nil {
		t.Fatalf("parse redirect %q: %v", rawurl, err)
	}
	return u.Query().Get("notice")
}

func assertCappedNotice(t *testing.T, what, rawurl string) string {
	t.Helper()
	notice := noticeOf(t, rawurl)
	if len(notice) > 200 {
		t.Errorf("%s: notice %d bytes, want <= 200: %q", what, len(notice), notice)
	}
	if !utf8.ValidString(notice) {
		t.Errorf("%s: notice is not valid UTF-8: %q", what, notice)
	}
	return notice
}

func TestCpAwareCandidateRedirect_HubBranchCapsLongError(t *testing.T) {
	s := NewServer()
	body := url.Values{"return_to": {"control-plane"}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "/ui/admin/blackbox/candidates/c-1/run-trial", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.cpAwareCandidateRedirect(rec, req, "c-1", "", straddlingNotice())
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code = %d, want %d", rec.Code, http.StatusSeeOther)
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "/ui/admin/control-plane") {
		t.Fatalf("hub branch did not redirect to the hub: %q", loc)
	}
	notice := assertCappedNotice(t, "hub branch", loc)
	if notice != strings.Repeat("x", 199) {
		t.Errorf("hub branch notice = %q, want 199 ASCII bytes (straddling é backed off)", notice)
	}
	// A short error passes through unchanged; an empty one adds no notice.
	if got := s.cpHubProposalsURLSigned("", "trial run failed: boom"); !strings.Contains(got, "notice=") || noticeOf(t, got) != "trial run failed: boom" {
		t.Errorf("short hub notice altered: %q", got)
	}
	if got := s.cpHubProposalsURLSigned("", ""); strings.Contains(got, "notice=") {
		t.Errorf("empty hub error produced a notice: %q", got)
	}
}

func TestCpAwareCandidateRedirect_NativeBranchCapsLongError(t *testing.T) {
	s := NewServer()
	req := httptest.NewRequest(http.MethodPost, "/ui/admin/blackbox/candidates/c-1/promote", nil)
	rec := httptest.NewRecorder()
	s.cpAwareCandidateRedirect(rec, req, "c-1", "", straddlingNotice())
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code = %d, want %d", rec.Code, http.StatusSeeOther)
	}
	notice := assertCappedNotice(t, "native branch", rec.Header().Get("Location"))
	if notice != strings.Repeat("x", 199) {
		t.Errorf("native branch notice = %q, want 199 ASCII bytes", notice)
	}
}

func TestCpHubOverviewURLSigned_CapsLongError(t *testing.T) {
	s := NewServer()
	notice := assertCappedNotice(t, "overview hub", s.cpHubOverviewURLSigned("", straddlingNotice()))
	if notice != strings.Repeat("x", 199) {
		t.Errorf("overview notice = %q, want 199 ASCII bytes", notice)
	}
}

func TestBlackboxTriggerDetailURL_CapsLongErrorRuneSafe(t *testing.T) {
	s := NewServer()
	notice := assertCappedNotice(t, "trigger detail", s.blackboxTriggerDetailURL("ht-1", straddlingNotice()))
	if notice != strings.Repeat("x", 199) {
		t.Errorf("trigger notice = %q, want 199 ASCII bytes", notice)
	}
}

func TestTruncateMsg_RuneSafe(t *testing.T) {
	if got := truncateMsg(straddlingNotice()); got != strings.Repeat("x", 199) {
		t.Errorf("truncateMsg(straddling) = %q, want 199 ASCII bytes", got)
	}
	if got := truncateMsg("short"); got != "short" {
		t.Errorf("truncateMsg(short) = %q, want unchanged", got)
	}
}

func TestRedirectNotice_CapsLongError(t *testing.T) {
	s := NewServer()
	rec := httptest.NewRecorder()
	s.redirectNoticeKind(rec, httptest.NewRequest(http.MethodPost, "/x", nil), "/ui/projects/demo/artifacts", "err", "Delete failed: "+straddlingNotice())
	notice := assertCappedNotice(t, "redirectNoticeKind", rec.Header().Get("Location"))
	if len(notice) <= 200 && !utf8.ValidString(notice) {
		t.Errorf("redirectNoticeKind notice not valid UTF-8: %q", notice)
	}
}
