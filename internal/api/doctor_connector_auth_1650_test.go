package api

import "testing"

func Test1650ConnectorAuthMissingGrantsTable(t *testing.T) {
	db := openSQLiteTestDB(t)
	got := NewDoctorHandlers(db).checkConnectorAuth(testCtx())
	if got.Status == "OK" {
		t.Fatalf("no mcp_oauth_tokens -> not OK, got %+v", got)
	}
}

func Test1650ConnectorAuthMissingAuditTable(t *testing.T) {
	db := openSQLiteTestDB(t)
	mustExec(t, db, `CREATE TABLE mcp_oauth_tokens
		(project_id TEXT, server_name TEXT, needs_reconnect BOOLEAN, expires_at TEXT, refresh_token TEXT)`)
	got := NewDoctorHandlers(db).checkConnectorAuth(testCtx())
	if got.Status == "OK" {
		t.Fatalf("no tool_audit_log -> not OK, got %+v", got)
	}
}
