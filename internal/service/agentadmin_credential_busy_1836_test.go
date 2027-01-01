package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1836: the phone answered "Not stored" to a valid value while Vornik was
// still finishing the change that was approved just before it.
func TestCredential1836_WaitsForTheChangeBeforeIt(t *testing.T) {
	f, _ := staticTransitionFixture(t)
	ctx := context.Background()
	slot := approvalPayload{Slot: &agentadmin.CredentialSlot{Namespace: "hermes", Name: "MAIL_TOKEN"}}
	stored := func() string {
		t.Helper()
		st, err := f.c.secretStoreForWrite()
		if err != nil {
			t.Fatal(err)
		}
		v, err := st.Get(ctx, "hermes", "MAIL_TOKEN")
		if err != nil {
			t.Fatal(err)
		}
		return string(v)
	}
	before := stored()
	hold := func() persistence.AccountTransitionTicket {
		t.Helper()
		ticket, err := f.c.beginAccountTransition(ctx, persistence.AccountNamespaceScope("hermes"), "config")
		if err != nil {
			t.Fatal(err)
		}
		return ticket
	}

	// One that does not end: the value is given up, and its holder keeps the scope.
	ticket := hold()
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := f.svc.storeCredential(short, slot, f.device.ID, []byte("typed")); !errors.Is(err, persistence.ErrAccountTransition) {
		t.Fatalf("err = %v, want busy", err)
	}
	if got := stored(); got != before {
		t.Fatal("a value was stored although another change held the scope")
	}
	if got := errorKind(persistence.ErrAccountTransition); got != "another change was not finished" {
		t.Errorf("the log says %q", got)
	}

	// One that ends while the value waits.
	ended := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		ended <- f.c.repos.AccountTransitions.Abort(ctx, ticket)
	}()
	if _, err := f.svc.storeCredential(ctx, slot, f.device.ID, []byte("typed")); err != nil {
		t.Fatalf("the value was not stored: %v", err)
	}
	if err := <-ended; err != nil {
		t.Fatalf("the change before it lost the scope: %v", err)
	}
	if got := stored(); got != "typed" {
		t.Fatal("the typed value is not the stored one")
	}
}

// A completed sign-in is lost the same way: its code works once.
func TestCredential1836_ASignInWaitsToo(t *testing.T) {
	f, _ := staticTransitionFixture(t)
	ctx := context.Background()
	ticket, err := f.c.beginAccountTransition(ctx, persistence.AccountDaemonScope, "config")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		ended <- f.c.repos.AccountTransitions.Abort(ctx, ticket)
	}()
	tok := &persistence.MCPOAuthToken{ServerName: "daemon-mail", AccessToken: "signed-in"}
	if handled, err := f.c.publishOAuthAccount(ctx, tok, "", false); !handled || err != nil {
		t.Fatalf("the sign-in was not stored: %v, %v", handled, err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.repos.MCPOAuthTokens.Get(ctx, "", "daemon-mail", ""); err != nil {
		t.Fatal(err)
	}
}
