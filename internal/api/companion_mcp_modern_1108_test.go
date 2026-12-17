package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1108 item 5 (2026.12.3 audit, review 915a): a legacy tool error's
// data was dropped on the 2026-07-28 path, because the error was re-written
// with code and message only. No legacy tool error carries data today, so
// the test feeds the decorator a legacy answer that does.
func TestModernFromLegacy_KeepsErrorData_1108Item5(t *testing.T) {
	buf := &bufferedResponse{header: http.Header{}}
	_, _ = buf.body.WriteString(`{"jsonrpc":"2.0","id":7,"error":{"code":-32602,"message":"bad args","data":{"field":"query"}}}`)

	rec := httptest.NewRecorder()
	decorateLegacyAnswer(rec, jsonRPCRequest{ID: json.RawMessage(`7`), Method: "tools/call"}, buf)

	require.Equal(t, http.StatusOK, rec.Code)
	var out modernResp
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	require.NotNil(t, out.Error)
	require.Equal(t, -32602, out.Error.Code)
	require.Equal(t, "bad args", out.Error.Message)
	require.Equal(t, map[string]any{"field": "query"}, out.Error.Data)
}
