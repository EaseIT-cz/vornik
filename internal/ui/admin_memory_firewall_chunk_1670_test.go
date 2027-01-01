package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1670: AdminMemoryFirewallChunk page + unknown chunk.
func TestAdminMemoryFirewallChunk1670(t *testing.T) {
	ed := &stubFirewallEditor1670{
		rows: map[string]FirewallChunkRow{
			"chunk-1": {
				ChunkID:         "chunk-1",
				TenantID:        "tenant-1",
				SensitivityTier: "confidential",
				PolicyDigest:    "sha256:digest",
				ContentClass:    "secret",
			},
		},
	}
	s := NewServer(WithMemoryFirewallEditor(ed))

	t.Run("page renders for known chunk", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s.AdminMemoryFirewallChunk(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/ui/admin/memory/firewall/chunks/chunk-1", nil)), "chunk-1")
		if rec.Code != http.StatusOK {
			t.Fatalf("status: want 200, got %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "chunk-1") || !strings.Contains(body, "sha256:digest") {
			t.Errorf("page missing chunk id or digest, body=%q", body)
		}
	})
	t.Run("unknown chunk shows not-found notice", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s.AdminMemoryFirewallChunk(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/ui/admin/memory/firewall/chunks/nope", nil)), "nope")
		if rec.Code != http.StatusOK {
			t.Fatalf("status: want 200 (handler renders not-found notice), got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "not found.") {
			t.Errorf("expected not-found notice, body length=%d", rec.Body.Len())
		}
	})
}

type stubFirewallEditor1670 struct {
	rows map[string]FirewallChunkRow
}

func (e *stubFirewallEditor1670) LoadChunkPolicies(_ context.Context, chunkIDs []string) (map[string]FirewallChunkRow, error) {
	out := make(map[string]FirewallChunkRow, len(chunkIDs))
	for _, id := range chunkIDs {
		if row, ok := e.rows[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}
