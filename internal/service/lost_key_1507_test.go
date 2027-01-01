package service

// GitHub #1507 (2026-12-26): with the installation's key lost, a stored MCP
// sign-in could not be removed (Disconnect opened it first), so it could not be
// made again either; the assistant was told that it is "missing", and the
// doctor said OK. Found at: review, observed at integration. Test at:
// integration, the real connector, sealed rows and phone flow.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secretstore"
)

func TestLostKey_ASignInCanBeRemovedAndMadeAgain_1507(t *testing.T) {
	for name, lose := range map[string]func(string) error{
		"the key is gone":        os.Remove,
		"the key is another one": func(p string) error { return os.WriteFile(p, bytes.Repeat([]byte{7}, 32), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := oauthWriteFixture(t)
			ctx := context.Background()
			signInFromPhone(t, f, "before-loss")
			key, err := secretstore.LoadKey(f.c.storeKeyPath())
			if err != nil {
				t.Fatal(err)
			}
			if total, opened, err := f.c.signInsOpened(ctx, key); err != nil || total != 1 || opened != 1 {
				t.Fatalf("with the key: %d of %d open, %v", opened, total, err)
			}
			if err := lose(f.c.storeKeyPath()); err != nil {
				t.Fatal(err)
			}

			// The daemon starts again.
			f.c.secretStore, f.c.secretStoreErr, f.c.secretStoreLoaded = nil, nil, false
			key, _ = secretstore.LoadKey(f.c.storeKeyPath())
			if total, opened, err := f.c.signInsOpened(ctx, key); err != nil || total != 1 || opened != 0 {
				t.Errorf("without the key: %d of %d open, %v; want 0 of 1", opened, total, err)
			}
			if got := jiraSignInStatus(t, f); got != "unreadable" {
				t.Errorf("the assistant is told %q, want unreadable", got)
			}
			if err := f.c.mcpConnector().Disconnect(ctx, "hermes--work", "jira", "operator"); err != nil {
				t.Fatalf("a sign-in that cannot be opened cannot be removed: %v", err)
			}
			if _, err := f.c.repos.MCPOAuthTokens.Get(ctx, "hermes--work", "jira", ""); !errors.Is(err, persistence.ErrNotFound) {
				t.Fatalf("Disconnect kept the row: %v", err)
			}
			if got := jiraSignInStatus(t, f); got != "missing" {
				t.Errorf("after the removal the assistant is told %q, want missing", got)
			}
			signInFromPhone(t, f, "after-loss")
			if got := jiraSignInStatus(t, f); got != "set" {
				t.Errorf("after a new sign-in the assistant is told %q, want set", got)
			}
		})
	}
}

func jiraSignInStatus(t *testing.T, f *agentAdminFixture) string {
	t.Helper()
	for _, c := range projectView(setupOf(t, f), "hermes--work").Credentials {
		if c.Name == agentadmin.OAuthCredentialName("jira") {
			return c.Status
		}
	}
	return "no such slot"
}
