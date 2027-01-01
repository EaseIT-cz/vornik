package api

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func Test1650TokensSealedMissingTables(t *testing.T) {
	db := openSQLiteTestDB(t) // mcp_oauth_tokens, task_credentials absent
	got := NewDoctorHandlers(db).checkMCPOAuthTokensSealed(context.Background())
	if got.Status == "OK" {
		t.Fatalf("missing tables -> not OK, got %+v", got)
	}
}

func Test1650TokensSealedSecondQueryFails(t *testing.T) {
	db := openSQLiteTestDB(t)
	mustExec(t, db, `CREATE TABLE mcp_oauth_tokens
		(project_id TEXT, server_name TEXT, access_token TEXT, refresh_token TEXT,
		 encrypted_access_token TEXT, encrypted_refresh_token TEXT)`)
	mustExec(t, db, `INSERT INTO mcp_oauth_tokens VALUES ('p','s','','','enc','enc')`)
	got := NewDoctorHandlers(db).checkMCPOAuthTokensSealed(context.Background())
	if got.Status == "OK" {
		t.Fatalf("task_credentials missing -> not OK, got %+v", got)
	}
}

func Test1650TokensSealedFirstQueryFails(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close() // subsequent queries fail with a non-missing-relation error
	got := NewDoctorHandlers(db).checkMCPOAuthTokensSealed(context.Background())
	if got.Status == "OK" {
		t.Fatalf("first query error -> not OK, got %+v", got)
	}
	if got.Status != "WARNING" {
		t.Fatalf("non-missing first-query error -> WARNING, got %q", got.Status)
	}
}

// An unsealed grant is an ERROR also when the second table cannot be read.
func Test1650TokensSealedUnsealedGrantIsToldWithoutTheSecondTable(t *testing.T) {
	db := openSQLiteTestDB(t)
	mustExec(t, db, `CREATE TABLE mcp_oauth_tokens (project_id TEXT, server_name TEXT, access_token TEXT, refresh_token TEXT)`)
	mustExec(t, db, `INSERT INTO mcp_oauth_tokens VALUES ('p','s','plain','')`)
	got := NewDoctorHandlers(db).checkMCPOAuthTokensSealed(context.Background())
	if got.Status != "ERROR" {
		t.Fatalf("got %+v, want ERROR", got)
	}
	// GitHub #1685: and it says that the credentials were not looked at.
	if !strings.Contains(got.Message, "task credentials were not checked") {
		t.Fatalf("message %q does not say that the task credentials were not checked", got.Message)
	}
}
