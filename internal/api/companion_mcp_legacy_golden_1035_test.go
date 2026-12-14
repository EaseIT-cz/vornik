package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
)

// LLD 25 F9.4 (GitHub #1035): the legacy (2025-11-25 and earlier) answers
// of the companion MCP endpoint, pinned byte for byte BEFORE the 2026-07-28
// path was added, so the dual-era change cannot alter them. Equality of
// decoded JSON would miss a header or a key order; this compares the
// status line, every header and the raw body. tools/list is pinned by its
// envelope (status, headers, exact keys) rather than its tool palette,
// which changes whenever a tool's description does.
//
// Regenerate (only for a deliberate legacy change, reviewed as one):
//   VORNIK_UPDATE_GOLDEN=1 go test ./internal/api -run TestCompanionMCPLegacyGolden

const legacyGoldenPath = "testdata/companion_mcp_legacy_golden_1035.txt"

func legacyGoldenCapture(t *testing.T) string {
	t.Helper()
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)
	var out strings.Builder
	record := func(name string, req *http.Request, bodyFilter func([]byte) []byte) {
		rec := httptest.NewRecorder()
		srv.CompanionMCPHandler(rec, req)
		fmt.Fprintf(&out, "=== %s\nstatus %d\n", name, rec.Code)
		var hs []string
		for k, v := range rec.Header() {
			hs = append(hs, k+": "+strings.Join(v, ", "))
		}
		sort.Strings(hs)
		for _, h := range hs {
			fmt.Fprintf(&out, "%s\n", h)
		}
		b := rec.Body.Bytes()
		if bodyFilter != nil {
			b = bodyFilter(b)
		}
		fmt.Fprintf(&out, "body %s\n", bytes.TrimRight(b, "\n"))
	}
	initParams := map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "golden", "version": "1"}}
	record("initialize (no key)", mcpRequest(t, "initialize", initParams), nil)
	modernInit := map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "golden", "version": "1"},
		"_meta":      map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}}}
	record("initialize carrying modern _meta (stays legacy)", mcpRequest(t, "initialize", modernInit), nil)
	record("notifications/initialized", mcpRequest(t, "notifications/initialized", nil), nil)
	record("tools/list (envelope)", withCompanionBearer(mcpRequest(t, "tools/list", nil), raw), func(b []byte) []byte {
		var env map[string]any
		if err := json.Unmarshal(b, &env); err != nil {
			return []byte("unparseable: " + err.Error())
		}
		result, _ := env["result"].(map[string]any)
		return []byte(fmt.Sprintf("top-level %v result %v", sortedKeys(env), sortedKeys(result)))
	})
	record("unknown method", withCompanionBearer(mcpRequest(t, "no/such/method", nil), raw), nil)
	record("parse error", httptest.NewRequest(http.MethodPost, "/api/v1/mcp/companion", strings.NewReader("{not json")), nil)
	return out.String()
}

func TestCompanionMCPLegacyGolden_1035(t *testing.T) {
	got := legacyGoldenCapture(t)
	if os.Getenv("VORNIK_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(legacyGoldenPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(legacyGoldenPath)
	if err != nil {
		t.Fatalf("read %s: %v", legacyGoldenPath, err)
	}
	if got != string(want) {
		t.Fatalf("the legacy companion MCP answers changed (LLD 25 F9.4 promises they do not).\n--- want\n%s\n--- got\n%s", want, got)
	}
}
