package mcp

// GitHub #1010 (MCP failed-connect recovery design, amendment 2026-12-04): a
// connected server whose calls keep failing for a transport reason. On
// 2026-12-04 the scraper accepted connections while 35 calls in a row timed
// out over three hours, and every surface called it healthy. The manager now
// keeps, per project and server, the count of consecutive transport failures
// and the time of the last success; the doctor's mcp_call_failures reads it.

import (
	"context"
	"errors"
	"io"
	"net"
	"sort"
	"sync"
	"syscall"
	"time"
)

// errServerDown marks a stdio server that could not be restarted inside a
// call (healAndMaybeReplay); it counts as a connection failure.
var errServerDown = errors.New("mcp server is not running and could not be restarted")

// CallHealth is one project server's recent call record.
type CallHealth struct {
	ProjectID           string
	Server              string
	ConsecutiveFailures int
	LastCause           string // "timeout" or "connection"
	LastFailure         time.Time
	LastSuccess         time.Time // zero: none since the daemon started
}

// callFailureClass says whether a call's final error counts against the
// server: "timeout" or "connection", or "" when it does not count. It counts
// only while the caller's context is live, since a caller that left or ran
// out of time says nothing about the server; it does not use ctxerr.Classify,
// which reports the caller's deadline as a timeout and every other error as
// upstream, Vornik's own refusals included.
func callFailureClass(ctx context.Context, err error) string {
	if err == nil || (ctx != nil && ctx.Err() != nil) {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var ne net.Error
	if errors.Is(err, errServerDown) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne) {
		return "connection"
	}
	return ""
}

type callHealthKey struct{ project, server string }

// callHealth is the manager's record. Its mutex is taken only after the
// manager's own lock is released, and the doctor's read takes only this
// mutex, so it adds no lock ordering.
type callHealth struct {
	mu   sync.Mutex
	rows map[callHealthKey]*CallHealth
	now  func() time.Time
}

func newCallHealth(now func() time.Time) *callHealth {
	if now == nil {
		now = time.Now
	}
	return &callHealth{rows: map[callHealthKey]*CallHealth{}, now: now}
}

// record notes one call's final outcome: ok for any completed call (a
// server's is_error answer included), else its failure class; an empty
// class changes nothing.
func (h *callHealth) record(project, server, class string, ok bool) {
	if h == nil || (!ok && class == "") {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	k := callHealthKey{project, server}
	row := h.rows[k]
	if row == nil {
		row = &CallHealth{ProjectID: project, Server: server}
		h.rows[k] = row
	}
	now := h.now()
	if ok {
		row.ConsecutiveFailures, row.LastSuccess = 0, now
		return
	}
	row.ConsecutiveFailures++
	row.LastCause, row.LastFailure = class, now
}

func (h *callHealth) snapshot() []CallHealth {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]CallHealth, 0, len(h.rows))
	for _, r := range h.rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].Server < out[j].Server
	})
	return out
}

// CallHealth returns the per-server call record for the doctor.
func (m *Manager) CallHealth() []CallHealth { return m.callHealth.snapshot() }
