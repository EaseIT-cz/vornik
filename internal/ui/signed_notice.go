package ui

import (
	"crypto/hmac"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// A page that shows the sentence of a query parameter shows what any link
// says: one sent to an administrator could put "Your session ended, sign
// in at …" on the accounts page (GitHub #1558). So the redirect signs the
// sentence, together with its page, its kind and the time, like the receipt
// of an erasure (memory_evict_receipt.go, which says why the key is per
// process). A page whose notices are a fixed set maps a code to a sentence
// instead (taskNotices).

// redirectNotice answers an action with a redirect to page, a path below
// /ui, which shows notice there.
func (s *Server) redirectNotice(w http.ResponseWriter, r *http.Request, page, notice string) {
	http.Redirect(w, r, s.signedNoticeURL(page, "notice", notice), http.StatusSeeOther)
}

// redirectNoticeKind is redirectNotice for a page with more than one
// banner (ok/err, action_error): the kind travels in the URL so a notice
// signed for one banner cannot be replayed on another.
func (s *Server) redirectNoticeKind(w http.ResponseWriter, r *http.Request, page, kind, notice string) {
	http.Redirect(w, r, s.signedNoticeURL(page, kind, notice), http.StatusSeeOther)
}

// signedNoticeURL returns page carrying notice signed for kind, or page
// unchanged when there is no notice. The signature binds the notice to
// the path (not the query) and the kind, so the same sentence cannot be
// moved to another page or another banner.
func (s *Server) signedNoticeURL(page, kind, notice string) string {
	if notice == "" {
		return page
	}
	at := strconv.FormatInt(time.Now().Unix(), 10)
	path := page
	if i := strings.IndexByte(page, '?'); i >= 0 {
		path = page[:i]
	}
	sep := "?"
	if strings.Contains(page, "?") {
		sep = "&"
	}
	return page + sep + url.Values{
		"notice": {notice}, "kind": {kind}, "at": {at},
		"sig": {s.sign(noticePayload(path, kind, notice, at))},
	}.Encode()
}

// signedNotice is the notice that redirectNotice sent to this page, or ""
// for any other text, and once receiptTTL is over.
func (s *Server) signedNotice(r *http.Request) string {
	return s.signedNoticeKind(r, "notice")
}

// signedNoticeKind is signedNotice for a named banner: it returns the
// notice only when the query carries a signature made by this process
// for this page, this kind and this notice, and it is still fresh.
func (s *Server) signedNoticeKind(r *http.Request, kind string) string {
	q := r.URL.Query()
	if q.Get("kind") != kind {
		return ""
	}
	unix, err := strconv.ParseInt(q.Get("at"), 10, 64)
	if err != nil || time.Since(time.Unix(unix, 0)) > receiptTTL {
		return ""
	}
	want := s.sign(noticePayload(r.URL.EscapedPath(), kind, q.Get("notice"), q.Get("at")))
	if want == "" || !hmac.Equal([]byte(want), []byte(q.Get("sig"))) {
		return ""
	}
	return q.Get("notice")
}

func noticePayload(page, kind, notice, at string) string {
	return "notice|" + strings.Trim(strings.TrimPrefix(page, "/ui"), "/") + "|" + kind + "|" + at + "|" + notice
}
