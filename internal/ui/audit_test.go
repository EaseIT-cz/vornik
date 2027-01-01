package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"vornik.io/vornik/internal/persistence"
)

// fakeToolAuditRepo stubs ToolAuditRepository. Audit only reads via
// List + the optional CountByTool; Log writes are observed via the
// inserts slice for follow-on tests.
type fakeToolAuditRepo struct {
	rows    []*persistence.ToolAuditEntry
	listErr error
}

func (f *fakeToolAuditRepo) Log(context.Context, *persistence.ToolAuditEntry) error { return nil }
func (f *fakeToolAuditRepo) List(_ context.Context, filter persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if filter.Offset >= len(f.rows) {
		return nil, nil
	}
	end := len(f.rows)
	if filter.PageSize > 0 && filter.Offset+filter.PageSize < end {
		end = filter.Offset + filter.PageSize
	}
	return f.rows[filter.Offset:end], nil
}
func (f *fakeToolAuditRepo) ToolLatencyP95ByProjectTool(context.Context, time.Time) ([]persistence.ToolLatencyStat, error) {
	return nil, nil
}
func (f *fakeToolAuditRepo) CountByTool(context.Context, string) (map[string]int64, error) {
	return nil, nil
}

// fakeWebhookEventRepo stubs WebhookEventRepository for the Audit
// page's lower section.
type fakeWebhookEventRepo struct {
	rows    []*persistence.WebhookEvent
	listErr error
}

func (f *fakeWebhookEventRepo) Record(context.Context, *persistence.WebhookEvent) error { return nil }
func (f *fakeWebhookEventRepo) List(_ context.Context, filter persistence.WebhookEventFilter) ([]*persistence.WebhookEvent, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if filter.Offset >= len(f.rows) {
		return nil, nil
	}
	end := len(f.rows)
	if filter.PageSize > 0 && filter.Offset+filter.PageSize < end {
		end = filter.Offset + filter.PageSize
	}
	return f.rows[filter.Offset:end], nil
}

func TestAudit_NoReposRendersEmpty(t *testing.T) {
	srv := NewServer()
	req := httptest.NewRequest(http.MethodGet, "/audit", nil)
	rec := httptest.NewRecorder()
	srv.Audit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Audit")
}

func TestAudit_WithToolEntries(t *testing.T) {
	repo := &fakeToolAuditRepo{
		rows: []*persistence.ToolAuditEntry{
			{ID: "tool-1", ToolName: "file_read", ExecutionID: "exec-a", CreatedAt: time.Now()},
			{ID: "tool-2", ToolName: "grep", ExecutionID: "exec-b", CreatedAt: time.Now()},
		},
	}
	srv := NewServer(WithToolAuditRepository(repo))
	req := httptest.NewRequest(http.MethodGet, "/audit", nil)
	rec := httptest.NewRecorder()
	srv.Audit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "file_read")
	assert.Contains(t, body, "grep")
}

func TestAudit_WithWebhookEvents(t *testing.T) {
	repo := &fakeWebhookEventRepo{
		rows: []*persistence.WebhookEvent{
			{ID: "wh-1", Source: "github", Status: "accepted", CreatedAt: time.Now()},
		},
	}
	srv := NewServer(WithWebhookEventRepository(repo))
	req := httptest.NewRequest(http.MethodGet, "/audit", nil)
	rec := httptest.NewRecorder()
	srv.Audit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "github")
}

func TestAudit_RespectsLimitParam(t *testing.T) {
	rows := make([]*persistence.ToolAuditEntry, 50)
	for i := range rows {
		rows[i] = &persistence.ToolAuditEntry{ID: "tool-x", ToolName: "file_read", ExecutionID: "exec-1", CreatedAt: time.Now()}
	}
	repo := &fakeToolAuditRepo{rows: rows}
	srv := NewServer(WithToolAuditRepository(repo))
	req := httptest.NewRequest(http.MethodGet, "/audit?limit=10", nil)
	rec := httptest.NewRecorder()
	srv.Audit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	// limit=10 → selector shows 10 selected.
	assert.Contains(t, rec.Body.String(), `value="10" selected`)
}

func TestAudit_PaginatesToolEntries(t *testing.T) {
	// Found at: issue #1598 — /ui/audit showed only the first limit rows.
	rows := make([]*persistence.ToolAuditEntry, 11)
	for i := range rows {
		rows[i] = &persistence.ToolAuditEntry{ID: "tool-id", ToolName: fmt.Sprintf("tool-%d", i+1), ExecutionID: "exec-1", CreatedAt: time.Now()}
	}
	srv := NewServer(WithToolAuditRepository(&fakeToolAuditRepo{rows: rows}))

	rec := httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "tool-10")
	assert.NotContains(t, body, "tool-11")
	assert.Contains(t, body, `rel="next"`)
	assert.Contains(t, body, "/ui/audit?limit=10&amp;page=2")

	rec = httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10&page=2", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body = rec.Body.String()
	assert.Contains(t, body, "tool-11")
	assert.NotContains(t, body, `title="tool-1"`)
	assert.NotContains(t, body, `rel="next"`)
	assert.Contains(t, body, `rel="prev"`)
	assert.Contains(t, body, "/ui/audit?limit=10&amp;page=1")
}

func TestAudit_PaginatesWebhookEvents(t *testing.T) {
	rows := make([]*persistence.WebhookEvent, 11)
	for i := range rows {
		rows[i] = &persistence.WebhookEvent{ID: "wh-id", Source: fmt.Sprintf("source-%d", i+1), EventID: fmt.Sprintf("event-%d", i+1), Status: "accepted", CreatedAt: time.Now()}
	}
	srv := NewServer(WithWebhookEventRepository(&fakeWebhookEventRepo{rows: rows}))

	rec := httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "event-10")
	assert.NotContains(t, body, "event-11")
	assert.Contains(t, body, `rel="next"`)
	assert.Contains(t, body, "/ui/audit?limit=10&amp;webhook_page=2")

	rec = httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10&webhook_page=2", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body = rec.Body.String()
	assert.Contains(t, body, "event-11")
	assert.NotContains(t, body, `rel="next"`)
}

// Older pages of one list leave the other where it is: with one page number for
// both, page 2 of the tool calls said there were no webhook events (#1598).
func TestAudit_EachListHasItsOwnPage(t *testing.T) {
	rows := make([]*persistence.ToolAuditEntry, 11)
	for i := range rows {
		rows[i] = &persistence.ToolAuditEntry{ID: "tool-id", ToolName: fmt.Sprintf("tool-%d", i+1), ExecutionID: "exec-1", CreatedAt: time.Now()}
	}
	events := []*persistence.WebhookEvent{{ID: "wh-id", Source: "forge", EventID: "event-1", Status: "accepted", CreatedAt: time.Now()}}
	srv := NewServer(WithToolAuditRepository(&fakeToolAuditRepo{rows: rows}), WithWebhookEventRepository(&fakeWebhookEventRepo{rows: events}))
	page := func(target string) string {
		rec := httptest.NewRecorder()
		srv.Audit(rec, httptest.NewRequest(http.MethodGet, target, nil))
		require.Equal(t, http.StatusOK, rec.Code, target)
		return rec.Body.String()
	}

	body := page("/audit?limit=10&page=2")
	assert.Contains(t, body, "tool-11")
	assert.Contains(t, body, "event-1")

	// Past the end the page says so, and leads back.
	body = page("/audit?limit=10&page=2&webhook_page=2")
	assert.Contains(t, body, "No webhook events on this page.")
	assert.NotContains(t, body, "No webhook events found.")
	assert.Contains(t, body, "/ui/audit?limit=10&amp;page=2&amp;webhook_page=1")

	// One pager for the cards of a phone and the table: it follows both.
	assert.Equal(t, 1, strings.Count(body, `aria-label="Tool audit log"`))
	assert.Regexp(t, `(?s)</table>\s*</div>\s*</div>\s*<nav aria-label="Tool audit log"`, body)
}

func TestAudit_FullPageKeepsNextUntilShortPage(t *testing.T) {
	// Unknown-total fallback: Next is offered while a page comes back
	// full, so exactly 2*limit rows still show Next on page 2 and only
	// the empty page 3 drops it.
	rows := make([]*persistence.ToolAuditEntry, 20)
	for i := range rows {
		rows[i] = &persistence.ToolAuditEntry{ID: "tool-id", ToolName: fmt.Sprintf("tool-%d", i+1), ExecutionID: "exec-1", CreatedAt: time.Now()}
	}
	srv := NewServer(WithToolAuditRepository(&fakeToolAuditRepo{rows: rows}))

	for _, target := range []string{"/audit?limit=10", "/audit?limit=10&page=2"} {
		rec := httptest.NewRecorder()
		srv.Audit(rec, httptest.NewRequest(http.MethodGet, target, nil))
		require.Equal(t, http.StatusOK, rec.Code, target)
		assert.Contains(t, rec.Body.String(), `rel="next"`, target)
	}
	rec := httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10&page=3", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), `rel="next"`)
}

func TestAudit_PaginationPreservesQueryParams(t *testing.T) {
	rows := make([]*persistence.ToolAuditEntry, 11)
	for i := range rows {
		rows[i] = &persistence.ToolAuditEntry{ID: "tool-id", ToolName: fmt.Sprintf("tool-%d", i+1), ExecutionID: "exec-1", CreatedAt: time.Now()}
	}
	srv := NewServer(WithToolAuditRepository(&fakeToolAuditRepo{rows: rows}))
	rec := httptest.NewRecorder()
	srv.Audit(rec, httptest.NewRequest(http.MethodGet, "/audit?limit=10&foo=bar", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "/ui/audit?foo=bar&amp;limit=10&amp;page=2")
}

func TestAudit_ListErrorsStillRender(t *testing.T) {
	repo := &fakeToolAuditRepo{listErr: errors.New("db down")}
	whrepo := &fakeWebhookEventRepo{listErr: errors.New("db down too")}
	srv := NewServer(WithToolAuditRepository(repo), WithWebhookEventRepository(whrepo))
	req := httptest.NewRequest(http.MethodGet, "/audit", nil)
	rec := httptest.NewRecorder()
	srv.Audit(rec, req)
	// Errors don't leak into the body, page still renders.
	require.Equal(t, http.StatusOK, rec.Code)
}
