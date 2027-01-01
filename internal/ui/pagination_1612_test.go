package ui

import (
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

func applyFilterOffset[T any](rows []T, offset, pageSize int) []T {
	if offset < 0 {
		offset = 0
	}
	if offset > len(rows) {
		return []T{}
	}
	rows = rows[offset:]
	if pageSize > 0 && len(rows) > pageSize {
		rows = rows[:pageSize]
	}
	return rows
}

func chatRows1612(n int) []*persistence.ChatAuditEntry {
	rows := make([]*persistence.ChatAuditEntry, 0, n)
	for i := 1; i <= n; i++ {
		rows = append(rows, &persistence.ChatAuditEntry{
			ID:          fmt.Sprintf("chat-%02d", i),
			Timestamp:   time.Now().UTC(),
			UserMessage: fmt.Sprintf("msg-%02d", i),
			Response:    fmt.Sprintf("resp-%02d", i),
		})
	}
	return rows
}

func TestChatAuditPage2ShowsOldestOnly_1612(t *testing.T) {
	srv := NewServer(WithAdminChatAuditRepository(&fakeChatAudit{rows: chatRows1612(21)}))
	req := httptest.NewRequest(http.MethodGet, "/admin/chat-audit?limit=20&page=2", nil)
	rec := httptest.NewRecorder()
	srv.AdminChatAudit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "msg-21")
	for i := 1; i <= 20; i++ {
		assert.NotContains(t, body, fmt.Sprintf("msg-%02d", i))
	}
	assert.Contains(t, body, "page=1")
}

func TestChatAuditDetailLinkKeepsPageLimitSince_1612(t *testing.T) {
	rows := chatRows1612(21)
	for _, r := range rows {
		r.ChatID, r.ProjectID = "c1", "p1"
	}
	srv := NewServer(WithAdminChatAuditRepository(&fakeChatAudit{rows: rows}))
	req := httptest.NewRequest(http.MethodGet, "/admin/chat-audit?limit=20&page=2&since=2026-01-01&chat=c1&project=p1&id=chat-21", nil)
	rec := httptest.NewRecorder()
	srv.AdminChatAudit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "msg-21")
	assert.Contains(t, body, "Turn detail")
	assert.Contains(t, body, `href="/ui/admin/chat-audit?chat=c1&amp;id=chat-21&amp;limit=20&amp;page=2&amp;project=p1&amp;since=2026-01-01"`)
	// The close link stays on the page, without the row.
	assert.Contains(t, body, `href="/ui/admin/chat-audit?chat=c1&amp;limit=20&amp;page=2&amp;project=p1&amp;since=2026-01-01"`)
	// Pager prev link must not carry id.
	assert.Contains(t, body, "page=1")
	assert.NotContains(t, body, "page=1&amp;id=")
	assert.NotContains(t, body, "id=chat-21&amp;page=1")
}

func TestMemoryRetrievalPage2ShowsOldestOnly_1612(t *testing.T) {
	rows := make([]*persistence.MemoryRetrievalAudit, 0, 21)
	for i := 1; i <= 21; i++ {
		rows = append(rows, &persistence.MemoryRetrievalAudit{ID: fmt.Sprintf("r-%02d", i), ProjectID: "p1", Query: fmt.Sprintf("q-%02d", i)})
	}
	srv := NewServer(WithMemoryRetrievalAuditRepository(&fakeRetrievalAudit{rows: rows}))
	req := httptest.NewRequest(http.MethodGet, "/admin/memory-audit?limit=20&page=2", nil)
	rec := httptest.NewRecorder()
	srv.AdminMemoryAudit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "q-21")
	for i := 1; i <= 20; i++ {
		assert.NotContains(t, body, fmt.Sprintf("q-%02d", i))
	}
	assert.Contains(t, body, "tab=retrieval")
}

func TestMemoryIngestPage2ShowsOldestOnly_1612(t *testing.T) {
	rows := make([]*persistence.MemoryIngestAudit, 0, 21)
	for i := 1; i <= 21; i++ {
		rows = append(rows, &persistence.MemoryIngestAudit{ID: fmt.Sprintf("m-%02d", i), ProjectID: "p1", SourceName: fmt.Sprintf("src-%02d", i)})
	}
	srv := NewServer(WithMemoryIngestAuditRepository(&fakeIngestAudit{rows: rows}))
	req := httptest.NewRequest(http.MethodGet, "/admin/memory-audit?tab=ingest&limit=20&page=2", nil)
	rec := httptest.NewRecorder()
	srv.AdminMemoryAudit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "src-21")
	for i := 1; i <= 20; i++ {
		assert.NotContains(t, body, fmt.Sprintf("src-%02d", i))
	}
	assert.Contains(t, body, "tab=ingest")
}

func TestMemoryAuditTabSwitchResetsToPage1_1612(t *testing.T) {
	rows := make([]*persistence.MemoryIngestAudit, 0, 1)
	rows = append(rows, &persistence.MemoryIngestAudit{ID: "m-01", ProjectID: "p1", SourceName: "src-01"})
	srv := NewServer(WithMemoryIngestAuditRepository(&fakeIngestAudit{rows: rows}))
	req := httptest.NewRequest(http.MethodGet, "/admin/memory-audit?tab=ingest&limit=20&page=2", nil)
	rec := httptest.NewRecorder()
	srv.AdminMemoryAudit(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	// Pager on page 2 must link back to page 1 with the ingest tab.
	assert.Contains(t, body, "page=1")
	assert.Contains(t, body, "tab=ingest")
	// Tab link to retrieval must not carry page=2 (switching tabs resets).
	idx := strings.Index(body, `href="/ui/admin/memory-audit?tab=retrieval"`)
	require.GreaterOrEqual(t, idx, 0, "tab link to retrieval missing")
}

func TestInstinctsPage2ShowsOldestOnly_1612(t *testing.T) {
	rows := make([]*persistence.Instinct, 0, 21)
	for i := 1; i <= 21; i++ {
		rows = append(rows, &persistence.Instinct{ID: fmt.Sprintf("ins-%02d", i), Domain: "quality", Action: fmt.Sprintf("act-%02d", i), Status: persistence.InstinctStatusActive, Confidence: 0.5, LastSeenAt: time.Now().UTC()})
	}
	srv := NewServer(WithInstinctPlaybooks(&stubInstinctRepo{rows: rows}, true))
	req := httptest.NewRequest(http.MethodGet, "/admin/instincts?limit=20&page=2", nil)
	rec := httptest.NewRecorder()
	srv.AdminInstincts(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "act-21")
	for i := 1; i <= 20; i++ {
		assert.NotContains(t, body, fmt.Sprintf("act-%02d", i))
	}
	assert.Contains(t, body, "page=1")
}

func TestInstinctsPagerDropsRetired_1612(t *testing.T) {
	rows := make([]*persistence.Instinct, 0, 21)
	for i := 1; i <= 21; i++ {
		rows = append(rows, &persistence.Instinct{ID: fmt.Sprintf("ins-%02d", i), Domain: "quality", Action: fmt.Sprintf("act-%02d", i), Status: persistence.InstinctStatusActive, Confidence: 0.5, LastSeenAt: time.Now().UTC()})
	}
	srv := NewServer(WithInstinctPlaybooks(&stubInstinctRepo{rows: rows}, true))
	req := httptest.NewRequest(http.MethodGet, "/admin/instincts?retired=ins-01&limit=20", nil)
	rec := httptest.NewRecorder()
	srv.AdminInstincts(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "<code class=\"font-mono\">ins-01</code> retired.")
	// With 21 rows at limit=20 the pager must render and link to page 2.
	require.Contains(t, body, "page=2", "pager must link to page 2 when more than limit rows exist")
	// ... and neither the pager nor any other link may carry retired.
	assert.Equal(t, 0, strings.Count(body, "retired="), "retired must not propagate into any link")
}
