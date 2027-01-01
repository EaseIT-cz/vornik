package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/persistence"
)

// The OAuth surface answers anyone, so its refusals let a caller with no
// credential write to the admin audit table, which nothing sweeps (GitHub
// #1725; LLD 25, amendment 2026-12-31). Every refusal comes through here: it
// is written as a row, or counted, and the count is written.
const (
	oauthRefusalWindow     = time.Hour
	oauthRefusalsPerAddr   = 20  // rows of one action and address in a window
	oauthRefusalsPerAction = 200 // rows of one action in a window, as for registrations
	oauthRefusalCountAfter = 10 * time.Minute
)

// oauthRefusals is the current window.
type oauthRefusals struct {
	mu      sync.Mutex
	started time.Time
	seen    map[string]bool // refusals that have their row
	rows    map[string]int  // rows by action, and by action and address
	counted map[string]int  // refusals without a row, by action
}

// admit reports whether a refusal gets its own row; the same refusal again in
// a window does not. proven means the caller held a code or token this server
// issued: the limits do not apply to it, so a flood by strangers cannot push it
// out. first is true for the first refusal of an action to be counted since
// the last count was taken.
func (l *oauthRefusals) admit(action, refusal, addr string, proven bool, now time.Time) (row, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil || now.Sub(l.started) >= oauthRefusalWindow {
		l.started, l.seen, l.rows = now, map[string]bool{}, map[string]int{}
	}
	same, from := action+"\x00"+refusal+"\x00"+addr, action+"\x00"+addr
	fits := l.rows[action] < oauthRefusalsPerAction && l.rows[from] < oauthRefusalsPerAddr
	if !l.seen[same] && (proven || fits) {
		l.seen[same] = true
		if !proven {
			l.rows[action]++
			l.rows[from]++
		}
		return true, false
	}
	if l.counted == nil {
		l.counted = map[string]int{}
	}
	l.counted[action]++
	return false, l.counted[action] == 1
}

func (l *oauthRefusals) takeCounted(action string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.counted[action]
	delete(l.counted, action)
	return n
}

// oauthAuditProven audits a refusal, or a repeatable act, of a caller who held
// a code or token this server issued, or is signed in.
func (s *Server) oauthAuditProven(r *http.Request, action, target, detail string) {
	s.oauthAuditBounded(r, action, target, detail, true)
}

// oauthAuditStranger audits what a caller who proved nothing can cause.
// target may be the caller's own text.
func (s *Server) oauthAuditStranger(r *http.Request, action, target, detail string) {
	s.oauthAuditBounded(r, action, auditredact.BoundIdentity(target), detail, false)
}

func (s *Server) oauthAuditBounded(r *http.Request, action, target, detail string, proven bool) {
	if s.adminAuditRepo == nil {
		return
	}
	row, first := s.oauthRefused.admit(action, target+"\x00"+detail, clientIPFromRequest(r), proven, time.Now())
	if row {
		s.oauthAudit(r, action, target, detail)
	}
	if first {
		time.AfterFunc(oauthRefusalCountAfter, func() { s.writeCountedOAuthRefusals(action) })
	}
}

// writeCountedOAuthRefusals writes how many refusals of an action got no row of
// their own since the last count.
func (s *Server) writeCountedOAuthRefusals(action string) {
	n := s.oauthRefused.takeCounted(action)
	if n == 0 {
		return
	}
	s.writeOAuthAudit(&persistence.AdminAuditEntry{Principal: "vornik", Source: "api", Action: "companion.oauth.repeats_counted", Target: action,
		After: persistence.AuditDetail(fmt.Sprintf("%d more in the last %d minutes: repeats, or over the limit of rows an hour", n, int(oauthRefusalCountAfter.Minutes())))})
}

// writeOAuthAudit stores one row; a failed write is logged, never the detail
// (GitHub #1029, F5.1).
func (s *Server) writeOAuthAudit(e *persistence.AdminAuditEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.adminAuditRepo.Insert(ctx, e); err != nil {
		s.logger.Warn().Err(err).Str("action", e.Action).Msg("companion OAuth: audit row not written")
	}
}
