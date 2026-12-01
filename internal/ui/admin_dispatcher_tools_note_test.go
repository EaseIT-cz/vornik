package ui

// The dispatcher-tools page shows a row's note (chat memory-write design,
// Amendment 2026-11-28: which channels remember may write from).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminDispatcherTools_ShowsTheRowNote(t *testing.T) {
	rows := []AdminDispatcherToolRow{{Name: "remember", Available: true, BackingService: "MemoryWrite", Note: "granted on: email (assistant)"}}
	srv := NewServer(WithDispatcherToolInventory(&stubDispatcherToolInventory{rows: rows}))
	rec := httptest.NewRecorder()
	srv.AdminIntegrationsDispatcherTools(rec, httptest.NewRequest(http.MethodGet, "/ui/admin/integrations/dispatcher-tools", nil))
	if !strings.Contains(rec.Body.String(), "granted on: email (assistant)") {
		t.Error("the remember row's note is not on the page")
	}
}
